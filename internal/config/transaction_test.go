package config

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"nekocode/internal/filelock"
	"nekocode/internal/fs"
	"nekocode/internal/testutil"
)

func TestMCPSaveRejectsAliasOfUnchangedMainFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := Default.Clone()
	if err := Save(cfg); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(Path())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(Path(), MCPPath()); err != nil {
		t.Fatal(err)
	}
	cfg.MCPServers = map[string]MCPServerConfig{"docs": {Command: "docs"}}
	if err := Save(cfg); err == nil {
		t.Fatal("saved MCP definitions over main settings")
	}
	after, err := os.ReadFile(Path())
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("main settings changed, read error %v", err)
	}
}

func TestMCPSaveRejectsMainFileUnderAnotherName(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := Default.Clone()
	if err := Save(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(Path(), MCPPath()); err != nil {
		t.Skip(err)
	}
	cfg.MCPServers = map[string]MCPServerConfig{"docs": {Command: "docs"}}
	if err := Save(cfg); err == nil {
		t.Fatal("accepted an MCP target with the main file's identity")
	}
	host, err := LoadForRole(false)
	if err != nil {
		t.Fatal(err)
	}
	next := host.Clone()
	next.AutoCompactPercent = 69
	if _, err := SaveChanges(t.Context(), *host, next); err == nil {
		t.Fatal("accepted a main-only save over the MCP file's identity")
	}
	before, err := os.Stat(Path())
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(MCPPath())
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("failed save replaced an alias: %v", err)
	}
}

func TestProjectMCPReadsFirstUserManifestThroughDanglingLink(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	projectPath := filepath.Join(t.TempDir(), ".mcp.json")
	if err := os.Symlink(MCPPath(), projectPath); err != nil {
		t.Skip(err)
	}
	release, err := lockSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(release)
	t.Cleanup(release)
	done := make(chan MCPFiles, 1)
	go func() { done <- ReadMCPFiles(t.Context(), projectPath, true) }()
	select {
	case <-done:
		t.Fatal("reader passed the first settings writer")
	case <-time.After(40 * time.Millisecond):
	}
	const manifest = `{"mcpServers":{"docs":{"command":"docs"}}}`
	writeSettingsFixture(t, MCPPath(), manifest)
	release()
	files := <-done
	if files.ProjectErr != nil || files.UserErr != nil || string(files.Project) != manifest || files.User["docs"].Command != "docs" {
		t.Fatalf("inconsistent sources after first publication: %+v", files)
	}
}

func TestMCPOnlySaveDoesNotCreateDanglingMainParents(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	writeSettingsFixture(t, MCPPath(), `{"mcpServers":{"docs":{"command":"docs"}}}`)
	parent := filepath.Join(t.TempDir(), "missing")
	if err := os.Symlink(filepath.Join(parent, "main.json"), Path()); err != nil {
		t.Skip(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := UpdateMCPEnabled(t.Context(), "docs", cfg.MCPServers["docs"], false, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(parent); !os.IsNotExist(err) {
		t.Fatalf("MCP edit created an unrelated main settings directory: %v", err)
	}
}

func TestConfigReadsDoNotCreateLocks(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	writeSettingsFixture(t, Path(), `{"auto_compact_percent":70}`)
	writeSettingsFixture(t, MCPPath(), `{"mcpServers":{"docs":{"command":"docs"}}}`)
	dir := filepath.Dir(Path())
	if err := os.Chmod(dir, 0555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	cfg, err := Load()
	if err != nil || cfg.AutoCompactPercent != 70 || cfg.MCPServers["docs"].Command != "docs" {
		t.Fatalf("read settings: %v, %v", cfg, err)
	}
	if _, err := LoadForRole(false); err != nil {
		t.Fatal(err)
	}
	if err := ReadMCPFiles(t.Context(), "", true).UserErr; err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(configLockPath())); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("configuration reads created the locks directory: %v", err)
	}
}

func TestConfigReadSharesExistingReadOnlyLock(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	writeSettingsFixture(t, Path(), `{"auto_compact_percent":70}`)
	writeSettingsFixture(t, configLockPath(), "")
	if err := os.Chmod(configLockPath(), 0400); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(configLockPath(), 0600) })
	reader, err := os.Open(configLockPath())
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, reader.Close)
	if err := filelock.LockShared(t.Context(), reader); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := Load()
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		testutil.Cleanup(t, reader.Close)
		t.Logf("worker returned after timeout: %v", <-done)
		t.Fatal("settings read waited for another reader")
	}
}

func TestSettingsReadRetriesWhenFirstWriterAppears(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	reads := 0
	value, err := readSettings(t.Context(), func() (int, error) {
		reads++
		if reads == 1 {
			unlock, err := lockSettings(t.Context())
			if err != nil {
				return 0, err
			}
			unlock()
			return 0, errors.New("inconsistent first read")
		}
		return 42, nil
	})
	if err != nil || reads != 2 || value != 42 {
		t.Fatalf("reads=%d, value=%d, err=%v", reads, value, err)
	}
}

func TestLoadWaitsForBothPartsOfSettingsSave(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old := Default.Clone()
	old.AutoCompactPercent = 60
	old.MCPServers = map[string]MCPServerConfig{"old": {Command: "old"}}
	if err := Save(old); err != nil {
		t.Fatal(err)
	}
	release, err := filelock.Acquire(filepath.Join(fs.NekocodeDataDir("locks"), "config.lock"))
	if err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(release)
	t.Cleanup(release)
	writeSettingsFixture(t, MCPPath(), `{"mcpServers":{"new":{"command":"new"}}}`)
	done := make(chan error, 1)
	go func() {
		cfg, err := Load()
		if err == nil && (cfg.AutoCompactPercent != 70 || cfg.MCPServers["new"].Command != "new") {
			err = fmt.Errorf("mixed config with auto_compact_percent %d", cfg.AutoCompactPercent)
		}
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("reader passed an active writer: %v", err)
	case <-time.After(40 * time.Millisecond):
	}
	writeSettingsFixture(t, Path(), `{"auto_compact_percent":70}`)
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestInterruptedSettingsSaveRecoversOnNextAccess(t *testing.T) {
	const oldMain = `{"auto_compact_percent":60}`
	const newMain = `{"auto_compact_percent":70}`
	const oldMCP = `{"mcpServers":{"old":{"command":"old"}}}`
	const newMCP = `{"mcpServers":{"new":{"command":"new"}}}`
	for _, tc := range []struct{ name, before, onDisk, main, want string }{
		{"before_mcp_rename", oldMCP, oldMCP, oldMain, oldMCP},
		{"between_renames", oldMCP, newMCP, oldMain, oldMCP},
		{"new_mcp_file", "", newMCP, oldMain, ""},
		{"new_main_file", oldMCP, newMCP, "", oldMCP},
		{"both_committed", oldMCP, newMCP, newMain, newMCP},
		{"external_edit", oldMCP, `{"mcpServers":{}}`, oldMain, `{"mcpServers":{}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			if tc.main != "" {
				writeSettingsFixture(t, Path(), tc.main)
			}
			writeSettingsFixture(t, MCPPath(), tc.onDisk)
			if err := os.MkdirAll(filepath.Dir(configUndoPath()), 0700); err != nil {
				t.Fatal(err)
			}
			main, err := configTarget(Path(), false)
			if err != nil {
				t.Fatal(err)
			}
			mcp, err := configTarget(MCPPath(), true)
			if err != nil {
				t.Fatal(err)
			}
			u := configUndo{MainPath: main, MCPPath: mcp, OldMainHash: configHash([]byte(oldMain)), NewMCPHash: configHash([]byte(newMCP))}
			if tc.main == "" {
				u.OldMainHash = configHash(nil)
			}
			if tc.before != "" {
				u.OldMCP = []byte(tc.before)
			}
			if err := u.persist(); err != nil {
				t.Fatal(err)
			}
			if err := ReadMCPFiles(t.Context(), "", true).UserErr; err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(MCPPath())
			if tc.want == "" && !errors.Is(err, os.ErrNotExist) || tc.want != "" && (err != nil || string(got) != tc.want) {
				t.Fatalf("recovered MCP = %q (%v)", got, err)
			}
			if _, err := os.Stat(configUndoPath()); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("transaction remains: %v", err)
			}
			if _, err := Load(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSettingsRecoveryRespectsWriterCancellation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	release, err := lockSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()
	if err := UpdateMCPEnabled(ctx, "x", MCPServerConfig{}, true, ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting for combined save: %v", err)
	}
}

func TestMainConfigRequiresRegularFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(Path(), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadForRole(false); !errors.Is(err, fs.ErrNotRegular) {
		t.Errorf("load error = %v", err)
	}
	if err := Save(Default.Clone()); !errors.Is(err, fs.ErrNotRegular) {
		t.Errorf("save error = %v", err)
	}
}

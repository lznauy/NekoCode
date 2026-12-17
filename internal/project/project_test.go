package project

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nekocode/internal/config"
	"nekocode/internal/filelock"
	"nekocode/internal/secrets"
)

func writeProjectFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestProjectRefreshProtectsMCPSecrets(t *testing.T) {
	p, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeProjectFile(t, p.MCPPath(), `{"mcpServers":{
		"docs":{"url":"https://example.org/mcp","headers":{"Authorization":"Bearer project-test-auth-value"},"oauth_client_secret":"project-test-client-value"},
		"search":{"command":"search","env":{"SEARCH_API_KEY":"project-test-key-value"}}
	}}`)
	if errs := p.Refresh(); len(errs) != 0 {
		t.Fatal(errs)
	}
	for _, value := range []string{"project-test-auth-value", "project-test-client-value", "project-test-key-value"} {
		if secrets.Redact(value) != secrets.Replacement {
			t.Fatal("a loaded project credential is visible to the tool output filter")
		}
	}
}

func TestOptionalProjectFilesAndNoParentDiscovery(t *testing.T) {
	root := t.TempDir()
	writeProjectFile(t, filepath.Join(root, "NEKOCODE.md"), "parent rules")
	child := filepath.Join(root, "child")
	if err := os.Mkdir(child, 0o755); err != nil {
		t.Fatal(err)
	}
	p, err := New(child)
	if err != nil {
		t.Fatal(err)
	}
	if errors := p.Refresh(); len(errors) != 0 || p.Instructions != "" || len(p.Servers) != 0 {
		t.Fatalf("unexpected inherited config: %+v, %v", p, errors)
	}
	if _, err := os.Stat(filepath.Join(child, ".nekocode")); !os.IsNotExist(err) {
		t.Fatalf("read created directory: %v", err)
	}
	writeProjectFile(t, p.InstructionsPath(), "\ufeffchild rules\n")
	if errors := p.Refresh(); len(errors) != 0 || p.Instructions != "child rules" {
		t.Fatalf("standalone rules: %+v %v", p, errors)
	}
}

func TestProjectMCPPathsAndDefaults(t *testing.T) {
	p, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeProjectFile(t, p.MCPPath(), `{"mcpServers":{
		"local":{"command":"./server","cwd":"tools","args":["./literal"," space "],"env":{"VALUE":" untouched "}},
		"path":{"command":" node "},"off":{"enabled":false}
	}}`)
	if errors := p.Refresh(); len(errors) != 0 {
		t.Fatal(errors)
	}
	local := p.Servers["local"]
	if !local.Enabled || local.CWD != filepath.Join(p.Root, "tools") || local.Command != filepath.Join(p.Root, "tools", "server") {
		t.Fatalf("bad local: %+v", local)
	}
	if local.Args[0] != "./literal" || local.Args[1] != " space " || local.Env["VALUE"] != " untouched " {
		t.Fatalf("rewritten values: %+v", local)
	}
	if p.Servers["path"].CWD != p.Root || p.Servers["path"].Command != "node" || p.Servers["off"].Enabled {
		t.Fatalf("bad defaults: %+v", p.Servers)
	}
}

func TestMCPMenuToggleLeavesOtherDiskEditsForReload(t *testing.T) {
	p, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeProjectFile(t, p.MCPPath(), `{"mcpServers":{"a":{"command":"a"},"b":{"command":"original"}}}`)
	if errs := p.Refresh(); len(errs) != 0 {
		t.Fatal(errs)
	}
	rotated := rand.Text()
	writeProjectFile(t, p.MCPPath(), fmt.Sprintf(`{"mcpServers":{"a":{"command":"a"},"b":{"command":"edited","env":{"API_KEY":%q}},"new":{"command":"new"}}}`, rotated))
	if err := p.UpdateMCPEnabled(t.Context(), "a", false, ""); err != nil {
		t.Fatal(err)
	}
	if len(p.Servers) != 2 || p.Servers["a"].Enabled || p.Servers["b"].Command != "original" {
		t.Fatalf("unexpected live definitions after toggling a: %+v", p.Servers)
	}
	if secrets.Redact(rotated) != secrets.Replacement {
		t.Fatal("republished project MCP credential was not filtered")
	}
	if errs := p.Refresh(); len(errs) != 0 || p.Servers["a"].Enabled || p.Servers["b"].Command != "edited" || !p.Servers["new"].Enabled {
		t.Fatalf("reload lost a concurrent edit: %+v, %v", p.Servers, errs)
	}
}

func TestMCPMenuToggleHonorsCompactSizeLimit(t *testing.T) {
	p, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	document := `{"mcpServers":{"a":{"command":"a","enabled":false,"args":[` + strings.Repeat(`"x",`, 96000) + `"last"]}}}`
	writeProjectFile(t, p.MCPPath(), document)
	if errs := p.Refresh(); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err := p.UpdateMCPEnabled(t.Context(), "a", true, ""); err != nil {
		t.Fatal(err)
	}
	if errs := p.Refresh(); len(errs) != 0 || !p.Servers["a"].Enabled {
		t.Fatalf("enabled compact file could not be reloaded: %v", errs)
	}
	args := p.Servers["a"].Args
	if len(args) != 96001 || args[len(args)-1] != "last" {
		t.Fatal("compact write changed launch arguments")
	}

	// Disabling writes one extra byte. An already full document must remain intact.
	start, end := `{"mcpServers":{"a":{"command":"a","enabled":true,"args":["`, `"]}}}`
	document = start + strings.Repeat("x", maxMCPBytes-len(start)-len(end)) + end
	writeProjectFile(t, p.MCPPath(), document)
	if errs := p.Refresh(); len(errs) != 0 {
		t.Fatal(errs)
	}
	if err := p.UpdateMCPEnabled(t.Context(), "a", false, ""); err == nil {
		t.Fatal("accepted oversized compact configuration")
	}
	data, err := os.ReadFile(p.MCPPath())
	if err != nil || string(data) != document || !p.Servers["a"].Enabled {
		t.Fatalf("oversized toggle changed state: %v", err)
	}
}

func TestRefreshRetainsInvalidFileAndRemovesDeletedFile(t *testing.T) {
	p, _ := New(t.TempDir())
	writeProjectFile(t, p.InstructionsPath(), "old rules")
	writeProjectFile(t, p.MCPPath(), `{"mcpServers":{"one":{"command":"node"}}}`)
	if errors := p.Refresh(); len(errors) != 0 {
		t.Fatal(errors)
	}
	for _, bad := range []string{
		`{`, `null`, `{}`, `{"mcp_servers":{}}`, `{"mcpServers":{"one":{}}}`, `{"mcpServers":{" bad ":{"command":"node"}}}`,
		`{"mcpServers":{"one":{"command":"node\u0000"}}}`,
		`{"mcpServers":{"one":{"command":"node","args":["\u0000"]}}}`,
		`{"mcpServers":{"one":{"command":"node","cwd":"\u0000"}}}`,
		`{"mcpServers":{"one":{"command":"node","env":{"KEY":"\u0000"}}}}`,
	} {
		writeProjectFile(t, p.MCPPath(), bad)
		writeProjectFile(t, p.InstructionsPath(), "new rules")
		if errors := p.Refresh(); len(errors) != 1 || p.Servers["one"].Command != "node" || p.Instructions != "new rules" {
			t.Fatalf("refresh %q: %+v %v", bad, p, errors)
		}
		if !strings.Contains(p.Diagnostics[0], p.MCPPath()) {
			t.Fatal("missing source path")
		}
	}
	writeProjectFile(t, p.InstructionsPath(), strings.Repeat("x", MaxInstructionsBytes+1))
	if errors := p.Refresh(); len(errors) != 2 || p.Instructions != "new rules" {
		t.Fatalf("oversized rules replaced last good: %v", errors)
	}
	for _, path := range []string{p.InstructionsPath(), p.MCPPath()} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if errors := p.Refresh(); len(errors) != 0 || p.Instructions != "" || len(p.Servers) != 0 || len(p.Diagnostics) != 0 {
		t.Fatalf("deleted files still active: %+v %v", p, errors)
	}
}

func TestRemoteMCPProjectDefinition(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".nekocode"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".nekocode", ".mcp.json"), []byte(`{"mcpServers":{"docs":{"url":"https://example.com/mcp","oauth_client_id":"public","oauth_callback_port":18765}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	project, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	if errs := project.Refresh(); len(errs) != 0 {
		t.Fatal(errs)
	}
	server := project.Servers["docs"]
	if server.Command != "" || server.URL != "https://example.com/mcp" || server.OAuthClientID != "public" || server.OAuthCallbackPort != 18765 || !server.Enabled {
		t.Fatalf("lost remote config: %+v", server)
	}
}

func TestRemoteMCPProjectNormalizesAndValidatesOAuthMetadataURL(t *testing.T) {
	root := t.TempDir()
	p, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	writeProjectFile(t, p.MCPPath(), `{"mcpServers":{"docs":{"url":" http://mcp.lan/mcp ","allow_insecure_http":true,"oauth_client_id":" public ","oauth_client_metadata_url":" https://example.com/client.json "}}}`)
	if errs := p.Refresh(); len(errs) != 0 {
		t.Fatal(errs)
	}
	server := p.Servers["docs"]
	if !server.AllowInsecureHTTP || server.URL != "http://mcp.lan/mcp" || server.OAuthClientID != "public" || server.OAuthClientMetadataURL != "https://example.com/client.json" {
		t.Fatalf("remote fields were not normalized: %+v", server)
	}
	writeProjectFile(t, p.MCPPath(), `{"mcpServers":{"docs":{"url":"http://mcp.lan/mcp","allow_insecure_http":true,"oauth_client_metadata_url":"http://metadata.example.com/client.json"}}}`)
	if errs := p.Refresh(); len(errs) != 1 || !strings.Contains(errs[0].Error(), "OAuth metadata URL") {
		t.Fatalf("insecure metadata URL accepted: %v", errs)
	}
}

func TestProjectMCPRejectsNoncanonicalFields(t *testing.T) {
	p, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{`{"MCPServers":{"docs":{"command":"docs"}}}`, `{"mcpServers":{"docs":{"command":"docs","Enabled":false}}}`} {
		writeProjectFile(t, p.MCPPath(), data)
		if diagnostics := p.Refresh(); len(diagnostics) == 0 {
			t.Fatal("accepted noncanonical MCP config")
		}
		if err := p.UpdateMCPEnabled(t.Context(), "docs", true, ""); err == nil {
			t.Fatal("updated incompatible config")
		}
	}
}

func TestUserSettingsAndProjectSwitchShareTargetLock(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	target := filepath.Join(t.TempDir(), "shared.json")
	writeProjectFile(t, target, `{"mcpServers":{"a":{"command":"a","enabled":false},"b":{"command":"b","enabled":false}}}`)
	p, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{config.MCPPath(), p.MCPPath()} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Skip(err)
		}
	}
	if diagnostics := p.Refresh(); len(diagnostics) > 0 {
		t.Fatal(diagnostics)
	}
	base, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	update := base.Clone()
	b := update.MCPServers["b"]
	b.Enabled = true
	update.MCPServers["b"] = b

	release, err := filelock.Acquire(target + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for _, write := range []func(context.Context) error{
		func(ctx context.Context) error { return p.UpdateMCPEnabled(ctx, "a", true, "") },
		func(ctx context.Context) error {
			return config.UpdateMCPEnabled(ctx, "b", base.MCPServers["b"], true, "")
		},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
		err := write(ctx)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("writer escaped target lock: %v", err)
		}
	}
	done := make(chan error, 1)
	go func() { _, err := config.SaveChanges(t.Context(), *base, update); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("settings write did not wait for the shared target: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	// Publish the project side's change under its writer lock before settings merge.
	writeProjectFile(t, target, `{"mcpServers":{"a":{"command":"a","enabled":true},"b":{"command":"b","enabled":false}}}`)
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	disk, err := config.Load()
	if err != nil || !disk.MCPServers["a"].Enabled || !disk.MCPServers["b"].Enabled {
		t.Fatalf("missing merged edits: %v, %v", disk, err)
	}
}

func TestProjectMCPRecoversInterruptedUserSave(t *testing.T) {
	const oldMCP = `{"mcpServers":{"docs":{"command":"old"},"other":{"command":"other"}}}`
	const newMCP = `{"mcpServers":{"docs":{"command":"new"},"other":{"command":"other"}}}`
	for _, action := range []string{"project_read", "both_sources", "project_toggle"} {
		t.Run(action, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			p, err := New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			writeProjectFile(t, config.MCPPath(), oldMCP)
			if err := os.MkdirAll(filepath.Dir(p.MCPPath()), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(config.MCPPath(), p.MCPPath()); err != nil {
				t.Skip(err)
			}
			if diagnostics := p.Refresh(); len(diagnostics) > 0 {
				t.Fatal(diagnostics)
			}
			// The combined save published its new MCP but exited before creating config.json.
			undo, err := json.Marshal(map[string]any{
				"main_path": config.Path(), "mcp_path": config.MCPPath(),
				"old_main_hash": "missing", "new_mcp_hash": fmt.Sprintf("%x", sha256.Sum256([]byte(newMCP))),
				"old_mcp": []byte(oldMCP),
			})
			if err != nil {
				t.Fatal(err)
			}
			locks := filepath.Join(filepath.Dir(config.Path()), "locks")
			writeProjectFile(t, filepath.Join(locks, "config.lock"), "")
			pending := filepath.Join(locks, "config.pending.json")
			writeProjectFile(t, pending, string(undo))
			writeProjectFile(t, config.MCPPath(), newMCP)
			switch action {
			case "project_read":
				if diagnostics := p.Refresh(); len(diagnostics) > 0 {
					t.Fatal(diagnostics)
				}
			case "both_sources":
				files := config.ReadMCPFiles(t.Context(), p.MCPPath(), true)
				if files.UserErr != nil || files.User["docs"].Command != "old" {
					t.Fatalf("user MCP from interrupted save: %+v, %v", files.User, files.UserErr)
				}
				if diagnostics := p.RefreshWithMCP(files); len(diagnostics) > 0 {
					t.Fatal(diagnostics)
				}
			case "project_toggle":
				if err := p.UpdateMCPEnabled(t.Context(), "other", false, config.MCPPath()); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := os.Stat(pending); !os.IsNotExist(err) {
				t.Fatalf("project operation left user recovery pending: %v", err)
			}
			loaded := config.ReadMCPFiles(t.Context(), "", true)
			disk, err := loaded.User, loaded.UserErr
			if err != nil || disk["docs"].Command != "old" || p.Servers["docs"].Command != "old" {
				t.Fatalf("uncommitted definition: project=%+v user=%+v err=%v", p.Servers, disk, err)
			}
			if disk["other"].Enabled != (action != "project_toggle") {
				t.Fatal("lost the project toggle")
			}
		})
	}
}

func TestProjectMCPToggleWaitsForUserTransaction(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeProjectFile(t, config.MCPPath(), `{"mcpServers":{"docs":{"command":"docs"}}}`)
	if err := os.MkdirAll(filepath.Dir(p.MCPPath()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(config.MCPPath(), p.MCPPath()); err != nil {
		t.Skip(err)
	}
	if diagnostics := p.Refresh(); len(diagnostics) > 0 {
		t.Fatal(diagnostics)
	}
	release, err := filelock.Acquire(filepath.Join(filepath.Dir(config.Path()), "locks", "config.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Millisecond)
	defer cancel()
	if err := p.UpdateMCPEnabled(ctx, "docs", false, ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("toggle passed active user transaction: %v", err)
	}
}

func TestToggleProjectServerWithLongManifestFilename(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, length := range []int{250, 255} {
		t.Run(fmt.Sprint(length), func(t *testing.T) {
			p, err := New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(p.Root, strings.Repeat("m", length-len(".json"))+".json")
			writeProjectFile(t, target, `{"mcpServers":{"docs":{"command":"example"}}}`)
			if err := os.MkdirAll(filepath.Dir(p.MCPPath()), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, p.MCPPath()); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			if errs := p.Refresh(); len(errs) != 0 {
				t.Fatal(errs)
			}
			if err := p.UpdateMCPEnabled(t.Context(), "docs", false, target); err != nil {
				t.Fatal(err)
			}
			if errs := p.Refresh(); len(errs) != 0 || p.Servers["docs"].Enabled {
				t.Fatalf("reload after disabling server: %v, %v", p.Servers, errs)
			}
		})
	}
}

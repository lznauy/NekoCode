package config

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"nekocode/internal/testutil"
)

func TestSaveDoesNotMutateInput(t *testing.T) {
	for _, valid := range []bool{true, false} {
		name := "success"
		if !valid {
			name = "validation_failure"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			cfg := Config{Providers: []ProviderConfig{{Name: " openai ", Models: []ModelDefinition{{Name: " default ", Model: " model "}}}}}
			if !valid {
				cfg.Providers[0].Models = append(cfg.Providers[0].Models, ModelDefinition{Name: "broken"})
			}
			before := cfg.Clone()
			err := Save(cfg)
			if (err == nil) != valid {
				t.Fatalf("unexpected save result: %v", err)
			}
			if !reflect.DeepEqual(cfg, before) {
				t.Fatal("Save mutated caller-owned configuration")
			}
		})
	}
}

func TestSaveReplacesFileWithoutChangingOpenReaders(t *testing.T) {
	for _, linked := range []bool{false, true} {
		name := "regular"
		if linked {
			name = "symlink"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			cfg := Config{Active: "openai/first", Providers: []ProviderConfig{{Name: "openai", Models: []ModelDefinition{{Name: "first", Model: "first"}, {Name: "second", Model: "second"}}}}}
			if err := Save(cfg); err != nil {
				t.Fatal(err)
			}
			if linked {
				target := filepath.Join(t.TempDir(), "settings.json")
				if err := os.Rename(Path(), target); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, Path()); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(Path())
			if err != nil {
				t.Fatal(err)
			}
			reader, err := os.Open(Path())
			if err != nil {
				t.Fatal(err)
			}
			defer testutil.Cleanup(t, reader.Close)
			cfg.Active = "openai/second"
			if err := Save(cfg); err != nil {
				t.Fatal(err)
			}
			old, err := io.ReadAll(reader)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(old, before) {
				t.Error("saving changed a reader's existing configuration snapshot")
			}
			saved, err := Load()
			if err != nil || saved.Active != "openai/second" {
				t.Fatalf("new configuration was not installed: %v", err)
			}
			info, err := os.Stat(Path())
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatalf("configuration permissions are not private: %v", err)
			}
			if linked {
				info, err := os.Lstat(Path())
				if err != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Fatal("saving replaced the configuration symlink")
				}
			}
		})
	}
}

func TestSaveFollowsRelativeSymlinkToNewTarget(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(filepath.Dir(Path()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("nested/settings.json", Path()); err != nil {
		t.Fatal(err)
	}
	if err := Save(Default); err != nil {
		t.Fatal(err)
	}
	target, err := os.Readlink(Path())
	if err != nil || target != "nested/settings.json" {
		t.Fatalf("configuration link changed: %q %v", target, err)
	}
	if _, err := Load(); err != nil {
		t.Fatal(err)
	}
}

func TestSaveCleansTemporaryFileOnReplacementFailure(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(Path(), 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(Path(), "keep")
	if err := os.WriteFile(marker, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Save(Default); err == nil {
		t.Fatal("save over directory unexpectedly succeeded")
	}
	entries, err := os.ReadDir(filepath.Dir(Path()))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() != "config.json" && entry.Name() != "locks" {
			t.Fatalf("failed save left %q", entry.Name())
		}
	}
	data, err := os.ReadFile(marker)
	if err != nil || string(data) != "original" {
		t.Fatal("failed save damaged existing target")
	}
}

func TestSaveRejectsSymlinkCycle(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(filepath.Dir(Path()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("config.json", Path()); err != nil {
		t.Fatal(err)
	}
	if err := Save(Default); err == nil {
		t.Fatal("cyclic configuration link accepted")
	}
}

func TestSaveResolvesDirectoryLinksBeforeParentTraversal(t *testing.T) {
	for _, linkedHome := range []bool{false, true} {
		name := "target_directory_link"
		if linkedHome {
			name = "configuration_directory_link"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			actualDir := t.TempDir()
			actualPath := filepath.Join(actualDir, "settings.json")
			cfg := Config{Active: "openai/first", Providers: []ProviderConfig{{Name: "openai", Models: []ModelDefinition{{Name: "first", Model: "first"}, {Name: "second", Model: "second"}}}}}
			if err := Save(cfg); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(Path(), actualPath); err != nil {
				t.Fatal(err)
			}
			nested := filepath.Join(actualDir, "nested")
			if err := os.Mkdir(nested, 0700); err != nil {
				t.Fatal(err)
			}
			target := "hop/../settings.json"
			if linkedHome {
				if err := os.Rename(filepath.Dir(Path()), filepath.Join(t.TempDir(), "original")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(nested, filepath.Dir(Path())); err != nil {
					t.Fatal(err)
				}
				target = "../settings.json"
			} else {
				if err := os.Symlink(nested, filepath.Join(filepath.Dir(Path()), "hop")); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(target, Path()); err != nil {
				t.Fatal(err)
			}
			cfg.Active = "openai/second"
			if err := Save(cfg); err != nil {
				t.Fatal(err)
			}
			got, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			if got.Active != "openai/second" {
				t.Fatalf("saved configuration differs from linked target: active=%q", got.Active)
			}
		})
	}
}

func TestMainSettingsConcurrentChanges(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	base, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	left, right := base.Clone(), base.Clone()
	left.AutoCompactPercent = 72
	right.MaxConcurrentSubagents = 3
	if _, err := SaveChanges(t.Context(), *base, left); err != nil {
		t.Fatal(err)
	}
	saved, err := SaveChanges(t.Context(), *base, right)
	if err != nil || saved.AutoCompactPercent != base.AutoCompactPercent || saved.MaxConcurrentSubagents != 3 {
		t.Fatalf("merged thresholds %d/%d: %v", saved.AutoCompactPercent, saved.MaxConcurrentSubagents, err)
	}
	right.AutoCompactPercent = 64
	if _, err := SaveChanges(t.Context(), *base, right); err == nil {
		t.Fatal("lost a concurrent edit")
	}
	cfg, err := Load()
	if err != nil || cfg.AutoCompactPercent != 72 || cfg.MaxConcurrentSubagents != 3 {
		t.Fatal("unexpected stored settings", err)
	}
}

func TestRemovingLastImageModelPersistsAcrossReload(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	before := Default.Clone()
	if err := Save(before); err != nil {
		t.Fatal(err)
	}
	draft := before.Clone()
	draft.ImageGenModels = nil
	if _, err := SaveChanges(t.Context(), before, draft); err != nil {
		t.Fatal(err)
	}
	after, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(after.ImageGenModels) != 0 {
		t.Fatalf("removed models returned: %+v", after.ImageGenModels)
	}
}

func TestSuppliedImageModelsReplaceDefaultEntries(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(filepath.Dir(Path()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(Path(), []byte(`{"image_gen_models":[{"name":"custom","provider":"jimeng"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if model := cfg.ImageGenModels[0]; model.BaseURL != "" || model.Model != "" {
		t.Fatalf("inherited default fields: %+v", model)
	}
}

func TestDeletedMainSettingsMergeAgainstDefaults(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old := Default.Clone()
	old.MaxConcurrentSubagents = 3
	if err := Save(old); err != nil {
		t.Fatal(err)
	}
	base, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(Path()); err != nil {
		t.Fatal(err)
	}
	conflict := base.Clone()
	conflict.MaxConcurrentSubagents = 4
	if _, err := SaveChanges(t.Context(), *base, conflict); err == nil {
		t.Fatal("stale editor overwrote a reset of the same field")
	}
	if _, err := os.Stat(Path()); !os.IsNotExist(err) {
		t.Fatalf("conflicting save recreated the main file: %v", err)
	}
	edit := base.Clone()
	edit.AutoCompactPercent = 71
	if _, err := SaveChanges(t.Context(), *base, edit); err != nil {
		t.Fatal(err)
	}
	reopened, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if reopened.AutoCompactPercent != 71 || reopened.MaxConcurrentSubagents != Default.MaxConcurrentSubagents {
		t.Fatalf("unexpected settings after reset: percent=%d concurrent=%d", reopened.AutoCompactPercent, reopened.MaxConcurrentSubagents)
	}
}

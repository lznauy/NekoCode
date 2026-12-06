package standard

import (
	"os"
	"path/filepath"
	"testing"

	"nekocode/bot/config"
)

func TestNewBuildsStandardRuntime(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	runtime, err := New()
	if err != nil {
		t.Fatal(err)
	}
	if id, _ := runtime.CurrentAssistantRole(); id != "builtin/default" {
		t.Errorf("live assistant role = %q, want builtin/default", id)
	}
	if err := runtime.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestMainRoleImageAttachmentsRequireUsableImageTool(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	nativeVision := false
	cfg := config.Config{
		Active: "local/text",
		Providers: []config.ProviderConfig{{
			Name: "local", BaseURL: "http://127.0.0.1/v1", Protocol: "openai",
			Models: []config.ModelDefinition{{Name: "text", Model: "text", Vision: &nativeVision}},
		}},
		ImageUnderstandModels: []config.ImageUnderstandConfig{{Name: "vision", Model: "vision", Provider: "openai", Protocol: "openai", BaseURL: "http://127.0.0.1/v1"}},
	}
	for _, tc := range []struct {
		tools        string
		native, want bool
	}{
		{"[]", false, false},
		{"[builtin/image_understand]", false, true},
		{"[]", true, true},
	} {
		nativeVision = tc.native
		if err := config.Save(cfg); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "review.role.yaml")
		if err := os.WriteFile(path, []byte("schema_version: 2\nid: review\ninstructions: Review only.\ntools: "+tc.tools+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		rt, err := NewWithRole(path)
		if err != nil {
			t.Fatal(err)
		}
		got := rt.ImageAttachmentsEnabled()
		if err := rt.Close(); err != nil {
			t.Fatal(err)
		}
		if got != tc.want {
			t.Errorf("tools %s, native vision %t: image attachments = %t, want %t", tc.tools, tc.native, got, tc.want)
		}
	}
}

func TestSettingsFormMergesAgainstItsOpeningSnapshot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	cfg := config.Config{Active: "local/one", Providers: []config.ProviderConfig{{
		Name: "local", Protocol: "openai", BaseURL: "http://localhost/v1",
		Models: []config.ModelDefinition{{Model: "one"}, {Model: "two"}, {Model: "three"}},
	}}}
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	rt, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	base := rt.ConfigView()
	if _, err := rt.SwitchModel("local/two"); err != nil {
		t.Fatal(err)
	}
	draft := base
	draft.AutoCompactPercent = 65
	saved, err := rt.ApplyConfigChanges(base, draft)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Active != "local/two" || saved.AutoCompactPercent != 65 {
		t.Fatalf("saved active=%q percent=%d", saved.Active, saved.AutoCompactPercent)
	}
	draft.Active = "local/three"
	if _, err := rt.ApplyConfigChanges(base, draft); err == nil {
		t.Fatal("overlapping model change accepted")
	}
	disk, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if disk.Active != saved.Active || disk.AutoCompactPercent != 65 {
		t.Fatalf("on disk active=%q percent=%d", disk.Active, disk.AutoCompactPercent)
	}
}

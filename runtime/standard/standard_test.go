package standard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"nekocode/extension/mcp"
	"nekocode/internal/config"
	"nekocode/internal/testutil"
	controlruntime "nekocode/runtime"
)

// Exercise lookup and admission only, without running a model or opening a menu.
func BenchmarkCommandRouting(b *testing.B) {
	b.Setenv("HOME", b.TempDir())
	b.Chdir(b.TempDir())
	rt, err := New()
	if err != nil {
		b.Fatal(err)
	}
	defer testutil.Cleanup(b, rt.Close)
	sessionID := rt.CurrentSessionID()
	text := strings.Repeat("read file ", 4096)
	for _, tc := range []struct {
		name, input string
		registered  bool
	}{
		{"setting", "/effort high", true},
		{"plan", "/plan " + text, true},
		{"text", "/unknown " + text, false},
	} {
		b.Run("lookup/"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if rt.IsSlashCommand(tc.input) != tc.registered {
					b.Fatal("unexpected classification")
				}
			}
		})
		b.Run("menu/"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, ok := rt.CommandMenuIfCurrent(b.Context(), sessionID, tc.input); ok {
					b.Fatal("unexpected menu")
				}
			}
		})
		want := controlruntime.LocalCommandNotCommand
		if tc.registered {
			want = controlruntime.LocalCommandRequiresIdle
		}
		b.Run("local/"+tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_, status, err := rt.ExecuteInteractiveCommandIfCurrent(b.Context(), sessionID, tc.input)
				if err != nil {
					b.Fatal(err)
				}
				if status != want {
					b.Fatalf("local command status %v, want %v", status, want)
				}
			}
		})
	}
}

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

func TestRuntimeShutdownInterruptsSettingsWaitBeforeDrainingHost(t *testing.T) {
	for _, action := range []string{"refresh", "switch", "save", "new"} {
		t.Run(action, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Chdir(t.TempDir())
			testutil.Check(t, config.Save(config.Config{Active: "local/one", Providers: []config.ProviderConfig{{
				Name: "local", Protocol: "openai", BaseURL: "http://localhost/v1",
				Models: []config.ModelDefinition{{Model: "one"}, {Model: "two"}},
			}}}))
			rt, err := New()
			testutil.Check(t, err)
			defer testutil.Cleanup(t, rt.Close)
			unlock, err := config.LockProjectMCP(t.Context(), config.MCPPath())
			testutil.Check(t, err)
			defer unlock()
			done := make(chan error, 1)
			go func() {
				var err error
				switch action {
				case "refresh":
					_, err = rt.RefreshSkillManagement()
				case "switch":
					_, err = rt.SwitchModel("local/two")
				case "save":
					draft := rt.ConfigView()
					draft.AutoCompactPercent = 65
					_, err = rt.ApplyConfig(draft)
				case "new":
					_, err = rt.NewSession()
				}
				done <- err
			}()
			deadline := time.Now().Add(3 * time.Second)
			for rt.Status().State != controlruntime.RuntimeBusy {
				select {
				case err := <-done:
					t.Fatalf("unexpected early return: %v", err)
				default:
				}
				if time.Now().After(deadline) {
					t.Fatal("operation was not admitted")
				}
				time.Sleep(time.Millisecond)
			}
			closed := make(chan error, 1)
			go func() { closed <- rt.Close() }()
			select {
			case err := <-closed:
				testutil.Check(t, err)
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Fatalf("interrupted operation reported %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("runtime shutdown waited for an external settings lock")
			}
		})
	}
}

func TestConfigDraftAndProfileAreDetachedFromBot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	vision := false
	cfg := config.Config{Active: "local/one", Providers: []config.ProviderConfig{{
		Name: "local", Protocol: "openai", BaseURL: "http://localhost/v1",
		Models: []config.ModelDefinition{{Name: "one", Model: "text", ContextWindow: 32000, Vision: &vision}},
	}}, Permissions: &config.PermissionsConfig{Allow: []string{"read"}}}
	testutil.Check(t, config.Save(cfg))
	rt, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, rt.Close)
	draft := rt.ConfigView()
	*draft.Providers[0].Models[0].Vision = true
	draft.Permissions.Allow[0] = "changed"
	draft.Models[0].ContextWindow = 1
	if *draft.Models[0].Vision {
		t.Fatal("derived model shares editable vision setting")
	}
	preview := rt.ResolveModelProfile(controlruntime.ModelSpec{Provider: "different", Model: "custom", BaseURL: "http://localhost/v1"})
	if preview.ContextWindow != config.DefaultContextWindow || preview.ContextWindowSource != "default" {
		t.Fatalf("preview inherited active override: %+v", preview)
	}
	after := rt.ConfigView()
	if *after.Providers[0].Models[0].Vision || after.Permissions.Allow[0] != "read" || after.Models[0].ContextWindow != 32000 || rt.VisionEnabled() {
		t.Fatal("draft or model preview changed active settings")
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
	defer testutil.Cleanup(t, rt.Close)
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

func TestSessionSettingsCommitModelAndEffortTogether(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	cfg := config.Config{
		Active: "local/one",
		Providers: []config.ProviderConfig{{Name: "local", Protocol: "openai", BaseURL: "http://127.0.0.1/v1",
			Models: []config.ModelDefinition{
				{Name: "one", Model: "deepseek-v4-flash"},
				{Name: "two", Model: "deepseek-v4-flash"},
			}}},
	}
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	rt, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, rt.Close)
	check := func(name, effort, permission string) {
		t.Helper()
		_, active := rt.ModelOptions()
		if active != name || rt.CurrentModel().ReasoningEffort != effort || rt.PermissionMode() != permission {
			t.Fatalf("active=%s effort=%q permission=%s", active, rt.CurrentModel().ReasoningEffort, rt.PermissionMode())
		}
	}
	for _, bad := range []controlruntime.SessionSettings{
		{Model: "local/two", ReasoningEffort: "invalid", FullAccess: true},
		{Model: "missing", ReasoningEffort: "high", FullAccess: true},
	} {
		if err := rt.ApplySessionSettings(bad); err == nil {
			t.Fatalf("invalid settings accepted: %+v", bad)
		}
		check("local/one", "", "manual")
	}
	if err := rt.ApplySessionSettings(controlruntime.SessionSettings{Model: "local/two", ReasoningEffort: "high", FullAccess: true}); err != nil {
		t.Fatal(err)
	}
	check("local/two", "high", "full")
	if _, err := rt.SelectSessionModel("local/one", nil); err != nil {
		t.Fatal(err)
	}
	check("local/one", "", "full")
	if _, err := rt.SelectSessionModel("local/two", nil); err != nil {
		t.Fatal(err)
	}
	check("local/two", "high", "full")
	if _, err := rt.SelectSessionModel("", new("")); err != nil {
		t.Fatal(err)
	}
	check("local/two", "", "full")
	if err := rt.ApplySessionSettings(controlruntime.SessionSettings{}); err != nil {
		t.Fatal(err)
	}
	check("local/two", "", "manual")
	disk, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if rt.ConfigView().Active != cfg.Active || disk.Active != cfg.Active || disk.Providers[0].Models[1].ReasoningEffort != "" {
		t.Fatal("session-only settings changed the global configuration")
	}
}

func TestSessionMCPConfigPreservesOAuthSettings(t *testing.T) {
	input := controlruntime.MCPServerConfig{URL: "https://example.com/mcp", AllowInsecureHTTP: true, Headers: map[string]string{"X-Tenant": "tenant"}, OAuthClientID: "client", OAuthClientSecret: "secret", OAuthClientMetadataURL: "https://example.com/client", OAuthCallbackPort: 12345}
	configs, err := sessionMCPConfigs([]controlruntime.MCPServerSpec{{Name: "docs", Config: input}})
	testutil.Check(t, err)
	got := configs["docs"]
	want := mcp.ServerConfig{URL: input.URL, AllowInsecureHTTP: input.AllowInsecureHTTP, Headers: input.Headers, OAuthClientID: input.OAuthClientID, OAuthClientSecret: input.OAuthClientSecret, OAuthClientMetadataURL: input.OAuthClientMetadataURL, OAuthCallbackPort: input.OAuthCallbackPort}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("session MCP configuration lost connection settings")
	}
	got.Headers["X-Tenant"] = "changed"
	if input.Headers["X-Tenant"] != "tenant" {
		t.Fatal("session transport shares headers with its caller")
	}
}

func TestSessionMCPRejectsAmbiguousDefinitionsBeforeStartup(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	rt, err := New()
	testutil.Check(t, err)
	defer testutil.Cleanup(t, rt.Close)
	missing := filepath.Join(t.TempDir(), "never-start")
	spec := controlruntime.MCPServerSpec{Name: "docs", Config: controlruntime.MCPServerConfig{Command: missing}}
	for name, input := range map[string][]controlruntime.MCPServerSpec{
		"duplicate":           {spec, spec},
		"invalid name":        {{Name: " docs ", Config: spec.Config}},
		"missing endpoint":    {{Name: "docs"}},
		"ambiguous transport": {{Name: "docs", Config: controlruntime.MCPServerConfig{Command: missing, URL: "https://example.com"}}},
		"invalid callback":    {{Name: "docs", Config: controlruntime.MCPServerConfig{Command: missing, OAuthCallbackPort: 65536}}},
		"invalid env":         {spec, {Name: "late", Config: controlruntime.MCPServerConfig{Command: missing, Env: map[string]string{"bad=key": "secret"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			err := rt.ReplaceMCPServers(t.Context(), "editor", input)
			var invalid *controlruntime.ProtocolError
			if !errors.As(err, &invalid) || invalid.Code != controlruntime.ErrorInvalidInput || strings.Contains(err.Error(), "secret") {
				t.Errorf("bad input reached discovery or lost typed error: %v", err)
			}
		})
	}
}

package qqbot

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	rt "nekocode/runtime"
)

func TestResetLegacySectionPreservesOtherConnector(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path := configPath()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"qqbot":{"app_id":"old","app_secret":"old-secret"},"other":{"custom":"keep"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	c := New(nil)
	for _, args := range [][]string{nil, {"status"}} {
		if _, err := c.HandleCommand(t.Context(), args); err == nil || !strings.Contains(err.Error(), "/im connect qqbot reset") {
			t.Fatalf("args %v should explain how to reset the legacy configuration, got %v", args, err)
		}
	}
	runCtx, _ := c.base.Start(t.Context())
	c.rememberChat(runCtx, inboundMessage{chatID: "old-chat"})
	if _, err := c.HandleCommand(t.Context(), []string{"reset"}); err != nil {
		t.Fatal(err)
	}
	c.handleMessage(runCtx, nil, inboundMessage{chatID: "late-chat"})
	cfg, err := loadConfig()
	if err != nil || cfg.configured() || len(c.knownChats()) != 0 {
		t.Fatalf("reset did not clear QQ state: %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]map[string]any
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	if file["other"]["custom"] != "keep" || file["qqbot"]["_revision"] == nil || strings.Contains(string(b), "old-secret") {
		t.Fatal("reset changed the wrong configuration")
	}
}

// Keep credential changes offline by failing the outbound subscription before
// Start would connect to the gateway.
type noSubscriptionRuntime struct{ rt.ConnectorRuntime }

func (noSubscriptionRuntime) Events(context.Context, rt.EventFilter) (<-chan rt.Event, error) {
	return nil, nil
}
func (noSubscriptionRuntime) ReportConnectorStatus(rt.ConnectorStatusPayload) {}

func TestCredentialsKeepOnlySameApplicationsRoutes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	c := New(noSubscriptionRuntime{})
	add := func(app, secret string) {
		t.Helper()
		if _, err := c.HandleCommand(t.Context(), []string{"add", app, secret}); err == nil {
			t.Fatal("missing subscription accepted")
		}
	}
	add("a", "first")
	old, _ := c.base.Start(t.Context())
	c.rememberChat(old, inboundMessage{chatKind: "c2c", chatID: "owner"})
	c.questions.Add(rt.QuestionView{ID: "q_1"})
	add("a", "rotated")
	if len(c.knownChats()) != 1 || c.questions.LastID() != "q_1" {
		t.Fatal("same bot lost chat and question during secret rotation")
	}
	add("b", "second")
	if c.rememberChat(old, inboundMessage{chatID: "late"}) || len(c.knownChats()) != 0 || c.questions.LastID() != "" {
		t.Fatal("new bot inherited the prior bot's state")
	}
}

func TestSandboxSwitchDropsPriorChats(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	c := New(nil)
	if err := saveConfig(Config{AppID: "app", AppSecret: "test", Sandbox: true}); err != nil {
		t.Fatal(err)
	}
	ctx, _ := c.base.Start(t.Context())
	c.rememberChat(ctx, inboundMessage{chatKind: "group", chatID: "test-chat", msgID: "test-msg"})
	if err := c.Stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.HandleCommand(t.Context(), []string{"sandbox", "off"}); err != nil {
		t.Fatal(err)
	}
	if n := len(c.knownChats()); n != 0 {
		t.Fatalf("production broadcasts would reuse %d sandbox chat envelopes, first msg_id=%s", n, c.knownChats()[0].msgID)
	}
}

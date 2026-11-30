package qqbot

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
		if _, err := c.HandleCommand(t.Context(), args); err == nil || !strings.Contains(err.Error(), "/connect qqbot reset") {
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

package telegram

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProfileAllowsOnlyOwner(t *testing.T) {
	profile := BotProfile{Owner: &Device{UserID: 2, ChatID: 20}}
	if !profile.isAllowed(2) {
		t.Fatal("owner should be allowed")
	}
	if profile.isAllowed(3) {
		t.Fatal("unknown user should not be allowed")
	}
}

func TestCommandMenuListsConfiguredProfileNamesWithoutTokens(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := saveConfig(Config{
		ActiveProfile: "personal",
		Profiles: []BotProfile{
			{Name: "work", BotToken: "work-secret"},
			{Name: "personal", BotToken: "personal-secret"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	conn := New(nil)
	for _, action := range []string{"use", "pair", "unpair", "remove"} {
		menu, ok := conn.CommandMenu(context.Background(), []string{action})
		if !ok || len(menu.Items) != 2 {
			t.Fatalf("%s menu = %+v, ok=%v", action, menu, ok)
		}
		for i, name := range []string{"personal", "work"} {
			item := menu.Items[i]
			if item.Value != "/im connect telegram "+action+" "+name || !item.Submit {
				t.Errorf("%s item %d = %+v", action, i, item)
			}
			if strings.Contains(item.Value, "secret") {
				t.Fatalf("menu leaked a token: %+v", item)
			}
		}
	}
}

func TestHandleCommandTypoDoesNotRunDefaultConnect(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := saveConfig(Config{
		ActiveProfile: "default",
		Profiles: []BotProfile{{
			Name: "default", BotToken: "123:secret",
			Owner: &Device{UserID: 1, ChatID: 1},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	conn := New(nil)
	got, err := conn.HandleCommand(context.Background(), []string{"conect"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "Unknown Telegram command") || !strings.Contains(got, "Usage:") {
		t.Fatalf("typo response = %q, want unknown command and usage", got)
	}
	if conn.base.IsRunning() {
		t.Fatal("typo started the default connection")
	}
}

func TestHandleCommandExplicitConnectMatchesEmptyArgs(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	conn := New(nil)
	empty, err := conn.HandleCommand(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	explicit, err := conn.HandleCommand(context.Background(), []string{"connect"})
	if err != nil {
		t.Fatal(err)
	}
	if explicit != empty {
		t.Fatalf("explicit connect = %q, empty args = %q", explicit, empty)
	}
}

func TestLoadConfigRejectsLegacySingleBot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".nekocode")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacy := `{
  "telegram": {
    "_revision": "test",
    "bot_token": "123:secret",
    "bot_username": "old_bot",
    "devices": [{"user_id": 9, "username": "alice", "chat_id": 90}],
    "update_offset": 42
  }
}`
	if err := os.WriteFile(filepath.Join(dir, "connect.json"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("expected incompatible single-bot configuration error, got %v", err)
	}
}

func TestCredentialsKeepOnlyTheSameBotsPollingState(t *testing.T) {
	p := BotProfile{Name: "work", BotToken: "100:old", UpdateOffset: 125}
	p.setOwner(42, "owner", 42)
	p.Start("pair", time.Now(), pairingTTL)
	p.setCredentials("100:rotated", User{ID: 100, Username: "renamed"})
	if p.UpdateOffset != 125 || p.Owner == nil || p.Nonce != "pair" {
		t.Fatal("rotation for the same bot lost its state")
	}
	p.setCredentials("200:new", User{ID: 200, Username: "replacement"})
	if p.Name != "work" || p.UpdateOffset != 0 || p.Owner != nil || p.Nonce != "" || p.BotToken != "200:new" || p.BotUsername != "replacement" {
		t.Fatal("different bot retained stale state or lost its profile")
	}
}

func TestSaveVerifiedProfileMergesPollingChangesAndRejectsCredentialChanges(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const name = "team"
	me := User{ID: 100, Username: "team_bot"}
	profile := BotProfile{Name: name, BotToken: "100:old", UpdateOffset: 77}
	profile.setOwner(42, "owner", 42)
	if err := saveConfig(Config{Profiles: []BotProfile{profile}}); err != nil {
		t.Fatal(err)
	}
	before, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	current, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	current.Profiles[0].UpdateOffset++
	current.Profiles[0].Owner = nil
	if err := saveConfig(current); err != nil {
		t.Fatal(err)
	}
	saved, err := saveVerifiedProfile(before, name, "100:rotated", me)
	if err != nil || saved.UpdateOffset != 78 || saved.Owner != nil {
		t.Fatalf("rotation lost a concurrent change, offset=%d, paired=%v, err=%v", saved.UpdateOffset, saved.Owner != nil, err)
	}
	if _, err := saveVerifiedProfile(before, name, "100:stale", me); !errors.Is(err, errConfigChanged) {
		t.Fatalf("stale rotation returned %v", err)
	}
}

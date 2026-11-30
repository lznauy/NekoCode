package mcp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"nekocode/util/secrets"
)

func TestOAuthGrantAndRestoreProtectIssuedSecrets(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := ServerConfig{URL: "https://example.org/mcp", CWD: t.TempDir()}.WithCredentialName("project/docs")
	path, err := credentialPath("docs", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"publish", "restore"} {
		t.Run(action, func(t *testing.T) {
			record := credentialRecord{
				Generation: rand.Text(),
				Config:     oauth2.Config{Endpoint: oauth2.Endpoint{TokenURL: "https://example.org/token"}, ClientSecret: rand.Text()},
				Token:      oauth2.Token{AccessToken: rand.Text(), RefreshToken: rand.Text()},
			}
			if action == "publish" {
				if err := writeCredential(path, record); err != nil {
					t.Fatal(err)
				}
			} else {
				// Another process supplied this grant without registering its secrets here.
				data, err := json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				if err := newOAuthHandler(t.Context(), "docs", cfg).load(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			for _, value := range []string{record.Token.AccessToken, record.Token.RefreshToken, record.Config.ClientSecret} {
				if secrets.Redact(value) != secrets.Replacement {
					t.Fatal("a loaded OAuth credential is visible to the tool output filter")
				}
			}
		})
	}
}

func writeCredential(path string, record credentialRecord) error {
	if record.Generation == "" {
		record.Generation = rand.Text()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return withCredentialLock(ctx, path, func() error { return writeCredentialLocked(path, record) })
}

func TestPrivateCredentialCommitAndReplace(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	const name = "self/project:reader/handbook"
	cfg := ServerConfig{URL: "https://example.org/mcp", CWD: t.TempDir()}.WithPrivateCredentialName(name)
	path, err := credentialPath(name, cfg)
	if err != nil || filepath.Dir(path) != filepath.Join(home, ".nekocode", "credentials", "mcp") {
		t.Fatalf("private credential path: %v", err)
	}
	record := credentialRecord{
		Generation: "generation",
		Config:     oauth2.Config{Endpoint: oauth2.Endpoint{TokenURL: "https://example.org/token"}},
	}
	for _, token := range []string{"initial", "refreshed"} {
		record.Token.AccessToken = token
		if err := writeCredential(path, record); err != nil {
			t.Fatalf("publishing private credential: %v", err)
		}
		saved, err := readCredential(path)
		if err != nil || saved == nil || saved.Generation != record.Generation || saved.Token.AccessToken != token {
			t.Fatalf("reading published credential: %v", err)
		}
	}
}

func TestCredentialWithoutGenerationRequiresLogin(t *testing.T) {
	f, cfg, path := expiredCredentialFixture(t)
	record, err := readCredential(path)
	if err != nil {
		t.Fatal(err)
	}
	record.Generation = "" // credentials written before login generations existed
	if err := withCredentialLock(t.Context(), path, func() error { return writeCredentialLocked(path, *record) }); err != nil {
		t.Fatal(err)
	}
	h := newOAuthHandler(t.Context(), "docs", cfg)
	if err := h.load(t.Context()); err == nil || !strings.Contains(err.Error(), "login generation") {
		t.Fatalf("loaded credentials without generation: %v", err)
	}
	if f.refreshes.Load() != 0 {
		t.Fatal("refreshed an obsolete grant")
	}
}

func expiredCredentialFixture(t *testing.T) (*oauthFixture, ServerConfig, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	f := newOAuthFixture(t)
	cfg := ServerConfig{URL: f.server.URL + "/mcp"}
	path, _ := credentialPath("docs", cfg)
	record := credentialRecord{Config: oauth2.Config{ClientID: "fixture", Endpoint: oauth2.Endpoint{TokenURL: f.server.URL + "/token", AuthStyle: oauth2.AuthStyleInParams}}, Token: oauth2.Token{AccessToken: "old", RefreshToken: "refresh-1", Expiry: time.Now().Add(-time.Hour)}}
	if err := writeCredential(path, record); err != nil {
		t.Fatal(err)
	}
	return f, cfg, path
}
func TestIndependentHandlersShareRefresh(t *testing.T) {
	f, cfg, _ := expiredCredentialFixture(t)
	first := newOAuthHandler(context.Background(), "docs", cfg)
	second := newOAuthHandler(context.Background(), "docs", cfg)
	for _, h := range []*oauthHandler{first, second} {
		if err := h.load(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, h := range []*oauthHandler{first, second} {
		source, err := h.TokenSource(context.Background())
		if err != nil || source == nil {
			t.Fatalf("refresh: %v", err)
		}
	}
	if n := f.refreshes.Load(); n != 1 {
		t.Fatalf("two instances reused the same refresh token: %d refreshes", n)
	}
}
func TestLogoutInvalidatesOtherHandler(t *testing.T) {
	f, cfg, path := expiredCredentialFixture(t)
	other := newOAuthHandler(context.Background(), "docs", cfg)
	if err := other.load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := forgetCredential("docs", cfg); err != nil {
		t.Fatal(err)
	}
	source, err := other.TokenSource(context.Background())
	if err != nil || source != nil {
		t.Fatalf("logged-out instance reused credentials: source=%v err=%v", source, err)
	}
	if f.refreshes.Load() != 0 {
		t.Fatal("logout still allowed refresh")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("logout credentials resurrected")
	}
}

func TestStaleHandlerPreservesNewLogin(t *testing.T) {
	_, cfg, path := expiredCredentialFixture(t)
	old := newOAuthHandler(context.Background(), "docs", cfg)
	if err := old.load(t.Context()); err != nil {
		t.Fatal(err)
	}
	saved, err := readCredential(path)
	if err != nil {
		t.Fatal(err)
	}
	saved.Generation = "new-login"
	saved.Token = oauth2.Token{AccessToken: "new-access", Expiry: time.Now().Add(time.Hour)}
	if err := writeCredential(path, *saved); err != nil {
		t.Fatal(err)
	}
	if source, err := old.TokenSource(context.Background()); err != nil || source != nil {
		t.Fatalf("old login must be invalidated: %v %v", source, err)
	}
	got, err := readCredential(path)
	if err != nil || got == nil || got.Generation != "new-login" {
		t.Fatalf("stale handler erased new login: %+v %v", got, err)
	}
}

func TestToolBindingFollowsLoginGenerationAcrossTokenRefresh(t *testing.T) {
	_, cfg, path := expiredCredentialFixture(t)
	capture := func() (*ToolSnapshot, *oauthHandler) {
		t.Helper()
		client := newClient("docs", cfg)
		t.Cleanup(func() { _ = client.remote.Close() })
		if err := client.remote.auth.load(t.Context()); err != nil {
			t.Fatal(err)
		}
		s := &server{name: "docs", client: client}
		return &ToolSnapshot{tools: []capturedTool{{identity: ToolIdentity{Server: "docs", Tool: "read"}, server: s, definition: toolDef{Name: "read"}}}}, client.remote.auth
	}
	old, auth := capture()
	initial := old.BindingDigest()
	if source, err := auth.TokenSource(t.Context()); err != nil || source == nil {
		t.Fatalf("refresh: %v", err)
	}
	if old.BindingDigest() != initial {
		t.Fatal("routine token refresh invalidated the worker binding")
	}
	saved, err := readCredential(path)
	if err != nil || saved == nil {
		t.Fatalf("read fixture credential: %v", err)
	}
	saved.Generation = "another-login"
	if err := writeCredential(path, *saved); err != nil {
		t.Fatal(err)
	}
	newer, _ := capture()
	if old.BindingDigest() == initial || newer.BindingDigest() == initial || newer.BindingDigest() == old.BindingDigest() {
		t.Fatal("replacement login retained the old worker's private history binding")
	}
}

func TestPrivateRoleCredentialPathsAreIsolated(t *testing.T) {
	cfg := ServerConfig{URL: "https://example.org/mcp", CWD: t.TempDir()}
	paths := map[string]bool{}
	for _, c := range []ServerConfig{cfg.WithCredentialName("self/user:one/docs"), cfg.WithPrivateCredentialName("self/user:one/docs"), cfg.WithPrivateCredentialName("self/user:two/docs")} {
		p, err := credentialPath("docs", c)
		if err != nil || paths[p] {
			t.Fatal("credential path collision", err)
		}
		paths[p] = true
	}
}

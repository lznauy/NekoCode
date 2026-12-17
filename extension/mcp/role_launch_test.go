package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"nekocode/internal/filelock"
	"nekocode/protocol"
)

func TestRoleStdioApprovalPinsLaunch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	exe := filepath.Join(root, "reader.exe")
	if err := os.WriteFile(exe, []byte("fixture one"), 0700); err != nil {
		t.Fatal(err)
	}
	scope := RoleLaunch{Project: root, Manifest: filepath.Join(root, "role.yaml"), Role: "project/reader", Service: "self/docs", Entry: "main"}
	cfg := ServerConfig{CWD: root, Command: exe, Args: []string{"--read"}, Env: map[string]string{"KEY": "do-not-print"}}
	ctx := t.Context()
	if _, err := scope.Authorize(ctx, cfg, nil); err == nil {
		t.Fatal("unapproved noninteractive launch")
	}
	preview, err := scope.Approve(ctx, cfg, "")
	if err != nil || strings.Contains(preview, "do-not-print") {
		t.Fatalf("preview %q: %v", preview, err)
	}
	_, hash, ok := strings.Cut(strings.TrimSpace(preview), "Fingerprint: ")
	if !ok {
		t.Fatal("missing fingerprint")
	}
	if _, err := scope.Approve(ctx, cfg, "outdated"); err == nil {
		t.Fatal("accepted old fingerprint")
	}
	single, err := scope.Authorize(ctx, cfg, func(request protocol.ConfirmRequest) protocol.ConfirmReply {
		command, _ := request.Args["command"].(string)
		if !strings.Contains(command, exe) || !strings.Contains(request.Approval.Reason, exe) || !strings.Contains(request.Approval.Reason, scope.Role) {
			t.Fatal("approval lacks the launch details shown by the CLI and UIs")
		}
		if request.CallID == "" || request.Done != ctx.Done() || len(request.Approval.RememberRules) != 1 {
			t.Fatal("incomplete approval")
		}
		return protocol.AllowOnce()
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := single.launch.checkExecutable(ctx, single); err != nil {
		t.Fatal(err)
	}
	if _, err := single.launch.checkExecutable(ctx, single); err == nil {
		t.Fatal("one approval restarted two processes")
	}
	if _, err := scope.Approve(ctx, cfg, hash); err != nil {
		t.Fatal(err)
	}
	allowed, err := scope.Authorize(ctx, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := allowed.launch.checkExecutable(ctx, allowed); err != nil {
		t.Fatal(err)
	}
	delegated := scope
	delegated.Entry = "delegated"
	if _, err := delegated.Authorize(ctx, cfg, nil); err == nil {
		t.Fatal("main grant authorized delegated identity")
	}
	other := cfg
	other.Args = []string{"--other"}
	if _, err := scope.Authorize(ctx, other, nil); err == nil {
		t.Fatal("old grant authorized another invocation")
	}
	if err := os.WriteFile(exe, []byte("fixture two"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := allowed.launch.checkExecutable(ctx, allowed); err == nil {
		t.Fatal("binary changed after authorization")
	}
}

func TestRoleStdioApprovalResolvesRelativeCommandInConfiguredDirectory(t *testing.T) {
	processDir, serviceDir := t.TempDir(), t.TempDir()
	t.Chdir(processDir)
	for dir, contents := range map[string]string{processDir: "other file", serviceDir: "correct file"} {
		if err := os.WriteFile(filepath.Join(dir, "service.exe"), []byte(contents), 0700); err != nil {
			t.Fatal(err)
		}
	}
	scope := RoleLaunch{Project: processDir, Role: "project/role", Service: "self/service", Entry: "main"}
	def, err := scope.inspect(t.Context(), ServerConfig{CWD: serviceDir, Command: "./service.exe"})
	if err != nil {
		t.Fatal(err)
	}
	realDir, err := filepath.EvalSymlinks(serviceDir)
	if err != nil || def.executable != filepath.Join(realDir, "service.exe") {
		t.Fatalf("executable %q, expected path under %q", def.executable, realDir)
	}
}

func TestPrivateRoleOAuthCanLoginBeforeBinding(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newOAuthFixture(t)
	cfg := ServerConfig{URL: f.server.URL + "/mcp", CWD: t.TempDir()}
	name := "self/project:reader/docs"
	scoped := cfg.WithPrivateCredentialName(name)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c := newClient(name, scoped)
	_, err := c.ListTools(ctx)
	closeRemoteClient(t, c.remote)
	if !RequiresAuthorization(err) {
		t.Fatalf("initial private challenge: %v", err)
	}
	if err := LoginPrivate(ctx, name, scoped, "", "", func(url string) { _ = f.openBrowser(url) }); err != nil {
		t.Fatal(err)
	}
	manager := NewRoleManager()
	defer manager.Close()
	if err := replaceTestServer(ctx, manager, name, name, scoped, "echo"); err != nil {
		t.Fatal(err)
	}
	defaultPath, _ := credentialPath("docs", cfg)
	if _, err := os.Stat(defaultPath); !os.IsNotExist(err) {
		t.Fatal("private login modified shared credentials")
	}
}

func TestPrivateRoleOAuthFollowsTenantHeaders(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const name = "self/project:reader/docs"
	f := newOAuthFixture(t)
	original := ServerConfig{URL: f.server.URL + "/mcp", CWD: t.TempDir(), Headers: map[string]string{"X-Team": "one"}}.WithPrivateCredentialName(name)
	if err := LoginPrivate(t.Context(), name, original, "", "", func(raw string) { _ = f.openBrowser(raw) }); err != nil {
		t.Fatal(err)
	}
	changed := original
	changed.Headers = map[string]string{"X-Team": "two"}
	client := newClient(name, changed)
	t.Cleanup(func() { _ = client.Close() })
	if _, err := client.ListTools(t.Context()); !RequiresAuthorization(err) {
		t.Errorf("changed tenant did not request its own login: %v", err)
	}
	if err := LogoutPrivate(name, changed); err != nil {
		t.Fatal(err)
	}
	restored := newClient(name, original)
	t.Cleanup(func() { _ = restored.Close() })
	if _, err := restored.ListTools(t.Context()); err != nil {
		t.Fatalf("original tenant lost its login after the other tenant logged out: %v", err)
	}
}

func TestPrivateScopeUpgradeAfterAnonymousToolListAndOfflineLogout(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newOAuthFixture(t)
	f.publicListing.Store(true)
	name := "self/project:reader/docs"
	cfg := ServerConfig{URL: f.server.URL + "/mcp", CWD: t.TempDir()}.WithPrivateCredentialName(name)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c := newClient(name, cfg)
	defer closeRemoteClient(t, c.remote)
	if _, err := c.ListTools(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CallTool(ctx, "echo", nil); err == nil || !strings.Contains(err.Error(), `--scope "docs.write"`) {
		t.Fatalf("missing tool scope instructions: %v", err)
	}
	var browserURL string
	if err := LoginPrivate(ctx, name, cfg, "docs.write", f.server.URL+"/.well-known/oauth-protected-resource/mcp", func(raw string) { browserURL = raw; _ = f.openBrowser(raw) }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(browserURL, "docs.write") {
		t.Fatal("scope missing from browser grant")
	}
	authorized := newClient(name, cfg)
	defer closeRemoteClient(t, authorized.remote)
	if out, err := authorized.CallTool(ctx, "echo", nil); err != nil || out != "connected" {
		t.Fatalf("role call after login: %q, %v", out, err)
	}
	closeRemoteClient(t, authorized.remote)
	closeRemoteClient(t, c.remote)
	f.server.Close()
	if err := LogoutPrivate(name, cfg); err != nil {
		t.Fatal(err)
	}
	path, _ := credentialPath(name, cfg)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("logout retained credential: %v", err)
	}
}

func TestPrivateLoginWithoutSpecifiedScopeAfterAnonymousListing(t *testing.T) {
	for _, custom := range []bool{false, true} {
		t.Run(fmt.Sprintf("explicit-metadata-%t", custom), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			f := newOAuthFixture(t)
			f.publicListing.Store(true)
			name := "self/project:review/docs"
			cfg := ServerConfig{URL: f.server.URL + "/mcp"}.WithPrivateCredentialName(name)
			metadata := f.server.URL + "/.well-known/oauth-protected-resource/mcp"
			if custom {
				h := newOAuthHandler(t.Context(), name, cfg)
				req, err := http.NewRequest(http.MethodPost, cfg.URL, nil)
				if err != nil {
					t.Fatal(err)
				}
				headers := make(http.Header)
				headers.Set("WWW-Authenticate", fmt.Sprintf("Bearer resource_metadata=%q", metadata))
				err = h.Authorize(t.Context(), req, &http.Response{StatusCode: http.StatusUnauthorized, Header: headers, Body: http.NoBody})
				if !RequiresAuthorization(err) || !strings.Contains(err.Error(), "--resource-metadata") || strings.Contains(err.Error(), "--scope") {
					t.Fatal(err)
				}
			} else {
				metadata = ""
			}
			if err := LoginPrivate(t.Context(), name, cfg, "", metadata, func(raw string) { _ = f.openBrowser(raw) }); err != nil {
				t.Fatal(err)
			}
			path, _ := credentialPath(name, cfg)
			record, err := readCredential(path)
			if err != nil || record == nil || record.Generation == "" || f.browserOpens.Load() != 1 {
				t.Fatalf("login did not obtain a grant: %v", err)
			}
		})
	}
}

func TestCanceledRoleLoginPreservesPendingLogin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const name = "project/docs"
	f := newOAuthFixture(t)
	cfg := ServerConfig{URL: f.server.URL + "/mcp"}.WithCredentialName(name)
	path, err := credentialPath(name, cfg)
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := filelock.AcquireContext(t.Context(), path+".lock")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".login", []byte("active-window"), 0600); err != nil {
		unlock()
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- LoginRoleService(ctx, name, cfg, "", f.server.URL+"/metadata", nil) }()
	var loginErr error
	select {
	case loginErr = <-done:
		unlock()
	case <-time.After(time.Second):
		unlock()
		loginErr = <-done
		t.Error("canceled login continued waiting for another client's credential lock")
	}
	if !errors.Is(loginErr, context.DeadlineExceeded) {
		t.Errorf("canceled login: %v", loginErr)
	}
	if id, err := os.ReadFile(path + ".login"); err != nil || string(id) != "active-window" {
		t.Fatalf("canceled login replaced the other window's pending login: %v", err)
	}
}

func TestPrivateLoginSuperseded(t *testing.T) {
	const name = "self/project:reader/docs"
	for _, action := range []string{"logout", "new login"} {
		t.Run(action, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			f := newOAuthFixture(t)
			cfg := ServerConfig{URL: f.server.URL + "/mcp", CWD: t.TempDir()}.WithPrivateCredentialName(name)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			urls, done := make(chan string, 1), make(chan error, 1)
			go func() {
				done <- LoginPrivate(ctx, name, cfg, "", "", func(raw string) { urls <- raw })
			}()
			var oldURL string
			select {
			case oldURL = <-urls:
			case err := <-done:
				t.Fatalf("first login ended before opening browser: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			path, err := credentialPath(name, cfg)
			if err != nil {
				t.Fatal(err)
			}
			var generation string
			if action == "logout" {
				cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPrivateLogoutHelper$")
				cmd.Env = append(os.Environ(), "NEKOCODE_TEST_PRIVATE_LOGOUT_URL="+cfg.URL, "NEKOCODE_TEST_PRIVATE_LOGOUT_CWD="+cfg.CWD)
				if output, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("logout in second process: %s, %v", output, err)
				}
			} else {
				if err := LoginPrivate(ctx, name, cfg, "", "", func(raw string) { _ = f.openBrowser(raw) }); err != nil {
					t.Fatal(err)
				}
				current, err := readCredential(path)
				if err != nil || current == nil {
					t.Fatalf("new login did not save credential: %v", err)
				}
				generation = current.Generation
			}
			if err := f.openBrowser(oldURL); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err == nil || !strings.Contains(err.Error(), errLoginSuperseded.Error()) {
				t.Fatalf("superseded login returned %v", err)
			}
			current, err := readCredential(path)
			if err != nil || (generation == "" && current != nil) || (generation != "" && (current == nil || current.Generation != generation)) {
				t.Fatalf("old callback changed credentials after %s (read error %v)", action, err)
			}
		})
	}
}

func TestPrivateLogoutHelper(t *testing.T) {
	raw := os.Getenv("NEKOCODE_TEST_PRIVATE_LOGOUT_URL")
	if raw == "" {
		t.Skip("subprocess test helper")
	}
	const name = "self/project:reader/docs"
	cfg := ServerConfig{URL: raw, CWD: os.Getenv("NEKOCODE_TEST_PRIVATE_LOGOUT_CWD")}.WithPrivateCredentialName(name)
	if err := LogoutPrivate(name, cfg); err != nil {
		t.Fatal(err)
	}
}

func TestRoleLaunchSimpleSwitchOnResolvedProgram(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "mcp-server")
	for _, command := range []string{"mcp-server", exe} {
		if entry, once := scriptEntry(ServerConfig{Command: command, Args: []string{"--stdio"}}, exe); entry != "" || once {
			t.Fatalf("direct invocation of %q treated as a dynamic launcher", command)
		}
	}
}

func TestRoleLaunchRechecksInterpreterScript(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	exe, script := filepath.Join(root, "python3.exe"), filepath.Join(root, "service.py")
	if err := os.WriteFile(exe, []byte("interpreter fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("# version one"), 0600); err != nil {
		t.Fatal(err)
	}
	scope := RoleLaunch{Project: root, Service: "self/docs", Entry: "main"}
	cfg := ServerConfig{Command: exe, CWD: root, Args: []string{"service.py"}}
	def, err := scope.inspect(t.Context(), cfg)
	if err != nil || def.singleUse || def.entry == "" {
		t.Fatalf("no script binding: %+v %v", def, err)
	}
	if _, err := scope.Approve(t.Context(), cfg, def.fingerprint); err != nil {
		t.Fatal(err)
	}
	active, err := scope.Authorize(t.Context(), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("# version two"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := active.launch.checkExecutable(t.Context(), active); err == nil {
		t.Fatal("in-flight launch accepted replaced script")
	}
	if _, err := scope.Authorize(t.Context(), cfg, nil); err == nil {
		t.Fatal("new launch used old script approval")
	}
	if _, err := scope.Approve(t.Context(), cfg, def.fingerprint); err == nil {
		t.Fatal("CLI confirmed stale fingerprint")
	}
}

func TestRoleModuleLaunchConsumesEachApprovalOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	exe := filepath.Join(root, "python3.exe")
	if err := os.WriteFile(exe, []byte("interpreter fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	scope := RoleLaunch{Project: root, Service: "project/service", Entry: "main"}
	cfg := ServerConfig{Command: exe, CWD: root, Args: []string{"-m", "server"}}
	def, err := scope.inspect(t.Context(), cfg)
	if err != nil || !def.singleUse {
		t.Fatalf("module treated as stable: %+v %v", def, err)
	}
	if _, err := scope.Approve(t.Context(), cfg, def.fingerprint); err != nil {
		t.Fatal(err)
	}
	check := func(bound ServerConfig) {
		t.Helper()
		if _, err := bound.launch.checkExecutable(t.Context(), bound); err != nil {
			t.Fatal(err)
		}
		if _, err := bound.launch.checkExecutable(t.Context(), bound); err == nil {
			t.Fatal("single approval allowed second start")
		}
	}
	// Two concurrent clients use the same project permission store.
	claimed := make(chan ServerConfig, 2)
	for range 2 {
		go func() { bound, _ := scope.Authorize(t.Context(), cfg, nil); claimed <- bound }()
	}
	count := 0
	for range 2 {
		if bound := <-claimed; bound.launch != nil {
			count++
			check(bound)
		}
	}
	if count != 1 {
		t.Fatalf("one CLI approval admitted %d clients", count)
	}
	bound, err := scope.Authorize(t.Context(), cfg, func(req protocol.ConfirmRequest) protocol.ConfirmReply {
		if slices.ContainsFunc(req.Approval.DecisionOptions(), func(o protocol.ApprovalOption) bool { return o.Remember }) || req.Approval.CanRemember() {
			t.Fatal("offered permanent approval for module invocation")
		}
		return protocol.AllowRemembered()
	})
	if err != nil {
		t.Fatal(err)
	}
	check(bound)
	if _, err := scope.Authorize(t.Context(), cfg, nil); err == nil {
		t.Fatal("interactive approval escaped this launch")
	}
}

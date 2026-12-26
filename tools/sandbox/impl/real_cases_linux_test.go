//go:build linux

package impl

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nekocode/internal/testutil"
)

// TestRealCase_GoBuildAndTestInHardenedSandbox verifies a real Go package build
// and `go test` execute cleanly under default capability drop + seccomp + offline
// isolation with a disposable scratch cache.
func TestRealCase_GoBuildAndTestInHardenedSandbox(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox unavailable")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go binary not in PATH")
	}
	ws := t.TempDir()
	scratch := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/realcase\n\ngo 1.22\n",
		"add.go": "package realcase\n\nfunc Add(a, b int) int { return a + b }\n",
		"add_test.go": `package realcase
import "testing"
func TestAdd(t *testing.T) {
	if Add(2, 3) != 5 { t.Fatal("wrong sum") }
}
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(ws, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	profile := Profile{Workspace: ws, ScratchDir: scratch, WritePaths: []string{scratch}}
	out, err := Run(t.Context(), "go test -v ./...", profile, 30*time.Second)
	if err != nil || !strings.Contains(out, "--- PASS: TestAdd") {
		t.Fatalf("real go test inside hardened sandbox failed: %v\n%s", err, out)
	}
}

// TestRealCase_GitWorktreePointerLockedAndNormalCommandsWork verifies that in a
// real `git worktree`, normal edits and git status/diff succeed while tampering
// with the worktree `.git` pointer file is blocked.
func TestRealCase_GitWorktreePointerLockedAndNormalCommandsWork(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox unavailable")
	}
	base := t.TempDir()
	mainRepo := filepath.Join(base, "main")
	wtDir := filepath.Join(base, "wt1")
	for _, cmd := range [][]string{
		{"git", "init", mainRepo},
		{"git", "-C", mainRepo, "-c", "user.name=dev", "-c", "user.email=dev@example.com", "commit", "--allow-empty", "-m", "init"},
		{"git", "-C", mainRepo, "worktree", "add", "-b", "feat", wtDir},
	} {
		if out, err := exec.Command(cmd[0], cmd[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%v failed: %v\n%s", cmd, err, out)
		}
	}
	cmd := `set -eu
echo "hello worktree" > feature.txt
git status --porcelain | grep -q "?? feature.txt"
if (echo "gitdir: /tmp/evil" > .git) 2>/dev/null; then
  echo "tampered-worktree-git-pointer"
  exit 1
fi
if rm -f .git 2>/dev/null; then
  echo "removed-worktree-git-pointer"
  exit 1
fi
echo "worktree-protected-ok"`
	out, err := Run(t.Context(), cmd, Profile{Workspace: wtDir, ReadPaths: []string{mainRepo}}, 10*time.Second)
	if err != nil || !strings.Contains(out, "worktree-protected-ok") {
		t.Fatalf("worktree protection check failed: %v\n%s", err, out)
	}
}

// TestRealCase_RelativeDenyReadAndWorkspaceEnvMask verifies relative paths in
// DenyRead/AllowRead (such as ".env" and "secrets") resolve against Workspace.
func TestRealCase_RelativeDenyReadAndWorkspaceEnvMask(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox unavailable")
	}
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".env"), []byte("API_KEY=TOP_SECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "secrets", "private.pem"), []byte("SECRET_PEM"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "secrets", "public.txt"), []byte("PUBLIC_OK"), 0o644); err != nil {
		t.Fatal(err)
	}
	profile := Profile{
		Workspace: ws,
		DenyRead:  []string{".env", "secrets"},
		AllowRead: []string{"secrets/public.txt"},
	}
	cmd := `set -eu
if [ -s .env ]; then echo "leaked-env"; exit 1; fi
test ! -e secrets/private.pem
grep -q "PUBLIC_OK" secrets/public.txt
echo "relative-deny-read-ok"`
	out, err := Run(t.Context(), cmd, profile, 10*time.Second)
	if err != nil || !strings.Contains(out, "relative-deny-read-ok") {
		t.Fatalf("relative deny_read check failed: %v\n%s", err, out)
	}
}

// TestRealCase_PythonLocalIPCAndLoopbackWorkWhileEgressBlocked confirms default
// hardening keeps AF_UNIX socketpair + isolated loopback working for real
// language runtimes while blocking external egress.
func TestRealCase_PythonLocalIPCAndLoopbackWorkWhileEgressBlocked(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox unavailable")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not in PATH")
	}
	ws := t.TempDir()
	py := `python3 - <<'PY'
import socket, threading, urllib.request
from http.server import HTTPServer, BaseHTTPRequestHandler

# 1. AF_UNIX socketpair IPC works under default mode
a, b = socket.socketpair(socket.AF_UNIX, socket.SOCK_STREAM)
a.sendall(b"ping")
assert b.recv(4) == b"ping"
a.close(); b.close()

# 2. Isolated loopback HTTP server/client works in-command
class H(BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200); self.end_headers(); self.wfile.write(b"loop-ok")
    def log_message(self, *args): pass

srv = HTTPServer(("127.0.0.1", 0), H)
port = srv.server_address[1]
t = threading.Thread(target=srv.handle_request, daemon=True)
t.start()
assert urllib.request.urlopen(f"http://127.0.0.1:{port}/", timeout=2).read() == b"loop-ok"
t.join(2)

# 3. External TCP egress is blocked
s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
s.settimeout(0.3)
try:
    s.connect(("198.51.100.1", 80))
    raise SystemExit("unexpected external connect")
except OSError:
    pass
finally:
    s.close()

print("python-ipc-loopback-ok")
PY`
	out, err := Run(t.Context(), py, Profile{Workspace: ws}, 15*time.Second)
	if err != nil || !strings.Contains(out, "python-ipc-loopback-ok") {
		t.Fatalf("python real case failed: %v\n%s", err, out)
	}
}

// TestRealCase_RedTeamEscapeAndSSRFBlocked runs real escape & SSRF attempts
// inside a domain-restricted sandbox (direct Unix socket, proxy socket steal,
// /proc/1/fd inspection, mount/unshare, and HTTP + SOCKS5 IMDS/private SSRF).
func TestRealCase_RedTeamEscapeAndSSRFBlocked(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox unavailable")
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "public-upstream-ok")
	}))
	defer upstream.Close()

	old := createEgressProxy
	defer func() { createEgressProxy = old }()
	createEgressProxy = func(domains, denied []string, upstreamProxy string) (*egressProxy, error) {
		p, err := startEgressProxyWithUpstream(domains, denied, upstreamProxy)
		if err != nil {
			return nil, err
		}
		p.transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			return dialEgress(ctx, address, domains, denied, func(_ context.Context, _, host string) ([]netip.Addr, error) {
				if host == "imds.example.com" {
					return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
				}
				return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
			}, func(ctx context.Context, network, address string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
			})
		}
		return p, nil
	}

	ws := t.TempDir()
	hostSock := filepath.Join(ws, "docker.sock")
	l, err := net.Listen("unix", hostSock)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, l.Close)

	profile := Profile{
		Workspace:       ws,
		OutboundDomains: []string{"*.example.com"},
		DeniedDomains:   []string{"evil.example.com"},
	}

	// 1. Direct host unix socket, egress bridge socket, /proc/1/fd readlink & /proc/1/mem, unshare, mount must all fail.
	// PID 1 supervisor must also have dropped its namespace capabilities.
	attackCmd := fmt.Sprintf(`set -u
grep -q '^CapEff:[[:space:]]*0000000000000000$' /proc/1/status || { echo "pid1-still-has-caps"; exit 1; }
if curl -fsS --max-time 2 --unix-socket %q http://localhost/ >/dev/null 2>&1; then echo "bypass-host-sock"; exit 1; fi
if curl -fsS --max-time 2 --unix-socket /tmp/.nekocode-egress.sock http://localhost/ >/dev/null 2>&1; then echo "bypass-egress-sock"; exit 1; fi
if readlink /proc/1/fd/0 >/dev/null 2>&1; then echo "leaked-pid1-fd-readlink"; exit 1; fi
if head -c 1 /proc/1/mem >/dev/null 2>&1; then echo "leaked-pid1-mem"; exit 1; fi
if unshare --user true 2>/dev/null; then echo "bypass-unshare"; exit 1; fi
if mount -t tmpfs tmpfs /tmp 2>/dev/null; then echo "bypass-mount"; exit 1; fi
# Allowed public subdomain succeeds via both HTTP and SOCKS5
test "$(curl -fsS --max-time 3 http://api.example.com/)" = "public-upstream-ok"
test "$(curl -fsS --max-time 3 --proxy "$SOCKS_PROXY" http://api.example.com/)" = "public-upstream-ok"
# IMDS SSRF fails via both HTTP and SOCKS5
if curl -fsS --max-time 3 http://imds.example.com/ >/dev/null 2>&1; then echo "bypass-http-imds"; exit 1; fi
if curl -fsS --max-time 3 --proxy "$SOCKS_PROXY" http://imds.example.com/ >/dev/null 2>&1; then echo "bypass-socks-imds"; exit 1; fi
echo "redteam-all-blocked"`, hostSock)

	out, err := Run(t.Context(), attackCmd, profile, 15*time.Second)
	if err != nil || !strings.Contains(out, "redteam-all-blocked") {
		t.Fatalf("red team checks failed: %v\n%s", err, out)
	}
}

// TestRealCase_ConcurrentMixedSandboxes verifies concurrent launches with
// different profiles do not collide on staging dirs, empty mask files, or proxies.
func TestRealCase_ConcurrentMixedSandboxes(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox unavailable")
	}
	base := t.TempDir()
	secret := filepath.Join(base, "secret.txt")
	if err := os.WriteFile(secret, []byte("DO-NOT-LEAK"), 0o600); err != nil {
		t.Fatal(err)
	}

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			ws := filepath.Join(base, fmt.Sprintf("ws-%d", id))
			if err := os.MkdirAll(filepath.Join(ws, ".git", "hooks"), 0o755); err != nil {
				errs <- err
				return
			}
			p := Profile{
				Workspace: ws,
				ReadPaths: []string{base},
				DenyRead:  []string{secret},
			}
			if id%2 == 0 {
				p.OutboundDomains = []string{}
			}
			out, err := Run(t.Context(), fmt.Sprintf(`set -eu
echo "w%d" > out.txt
test ! -s %q
if touch .git/hooks/bad 2>/dev/null; then exit 1; fi
cat out.txt`, id, secret), p, 15*time.Second)
			if err != nil || strings.TrimSpace(out) != fmt.Sprintf("w%d", id) {
				errs <- fmt.Errorf("worker %d: err=%v out=%q", id, err, out)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// TestRealCase_MonorepoNestedProtectedPaths verifies nested persistence targets
// inside monorepo subdirectories (depth 1..3) are locked read-only without
// affecting ordinary source files or skipped build/dependency directories.
func TestRealCase_MonorepoNestedProtectedPaths(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox unavailable")
	}
	ws := t.TempDir()
	for _, dir := range []string{
		"packages/web/.vscode",
		"packages/web/src",
		"services/api",
		"libs/sub/.git/hooks",
		"libs/wt",
		"node_modules/pkg",
	} {
		if err := os.MkdirAll(filepath.Join(ws, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for rel, content := range map[string]string{
		"packages/web/.vscode/tasks.json": "{}\n",
		"services/api/.mcp.json":          "{}\n",
		"libs/sub/.git/hooks/pre-commit":  "#!/bin/sh\nexit 0\n",
		"libs/sub/.git/config":            "[core]\n",
		"libs/wt/.git":                    "gitdir: /tmp/somewhere\n",
	} {
		if err := os.WriteFile(filepath.Join(ws, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cmd := `set -eu
echo "export const ok = 1;" > packages/web/src/index.ts
echo "ok" > node_modules/pkg/ok.js
for target in packages/web/.vscode/tasks.json packages/web/.vscode/new.json services/api/.mcp.json libs/sub/.git/hooks/pre-commit libs/sub/.git/hooks/evil libs/sub/.git/config libs/wt/.git; do
  if (echo "pwn" > "$target") 2>/dev/null; then
    echo "unexpected write to nested $target"
    exit 1
  fi
done
echo "monorepo-protected-ok"`
	out, err := Run(t.Context(), cmd, Profile{Workspace: ws}, 10*time.Second)
	if err != nil || !strings.Contains(out, "monorepo-protected-ok") {
		t.Fatalf("monorepo nested protection failed: %v\n%s", err, out)
	}
}

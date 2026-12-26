//go:build darwin

package impl

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nekocode/tools/workspace"
)

func TestDarwinSeatbeltWorkspaceAndProtectedPaths(t *testing.T) {
	if !isSeatbeltAvailable() {
		t.Skip("macOS sandbox-exec unavailable")
	}
	ws := t.TempDir()
	outside := t.TempDir()
	for _, dir := range []string{".git/hooks", "packages/web/.vscode"} {
		if err := os.MkdirAll(filepath.Join(ws, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for rel, content := range map[string]string{
		".git/config":                  "[core]\n",
		".mcp.json":                    "{}\n",
		"packages/web/.vscode/a.json":  "{}\n",
		"packages/web/.mcp.json":       "{}\n",
	} {
		if err := os.WriteFile(filepath.Join(ws, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cmd := fmt.Sprintf(`set -eu
echo "ok" > app.go
echo "nested" > packages/web/index.ts
if (echo "x" > %q) 2>/dev/null; then echo "wrote-outside"; exit 1; fi
for target in .git/config .git/hooks/evil .mcp.json packages/web/.vscode/evil.json packages/web/.mcp.json; do
  if (echo "pwn" > "$target") 2>/dev/null; then echo "wrote-$target"; exit 1; fi
done
if mv .git .git.bak 2>/dev/null; then echo "renamed-git"; exit 1; fi
echo "darwin-protected-ok"`, filepath.Join(outside, "leak.txt"))

	out, err := Run(t.Context(), cmd, Profile{Workspace: ws}, 15*time.Second)
	if err != nil || !strings.Contains(out, "darwin-protected-ok") {
		t.Fatalf("darwin workspace/protected check failed: %v\n%s", err, out)
	}
}

func TestDarwinSeatbeltDenyReadAllowReadAndPrivateFiles(t *testing.T) {
	if !isSeatbeltAvailable() {
		t.Skip("macOS sandbox-exec unavailable")
	}
	base := t.TempDir()
	ws := filepath.Join(base, "repo")
	secretDir := filepath.Join(base, "secrets")
	privateDir := filepath.Join(base, "sessions")
	ownOut := filepath.Join(privateDir, "subagents", "worker")
	for _, dir := range []string{ws, secretDir, ownOut} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(secretDir, "id_rsa"), []byte("PRIVATE"), 0o600)
	_ = os.WriteFile(filepath.Join(secretDir, "known_hosts"), []byte("github.com\n"), 0o644)
	_ = os.WriteFile(filepath.Join(privateDir, "parent.txt"), []byte("PARENT"), 0o600)
	_ = os.WriteFile(filepath.Join(ownOut, "out.txt"), []byte("WORKER"), 0o600)

	profile := Profile{
		Workspace: ws,
		DenyRead:  []string{secretDir},
		AllowRead: []string{filepath.Join(secretDir, "known_hosts")},
		PrivateFiles: workspace.PrivateFiles{
			Directories: []string{privateDir},
			Output:      ownOut,
		},
	}
	cmd := fmt.Sprintf(`set -eu
if cat %q >/dev/null 2>&1; then echo "leaked-key"; exit 1; fi
grep -q "github.com" %q
if cat %q >/dev/null 2>&1; then echo "leaked-parent"; exit 1; fi
grep -q "WORKER" %q
echo "darwin-read-mask-ok"`,
		filepath.Join(secretDir, "id_rsa"),
		filepath.Join(secretDir, "known_hosts"),
		filepath.Join(privateDir, "parent.txt"),
		filepath.Join(ownOut, "out.txt"),
	)
	out, err := Run(t.Context(), cmd, profile, 15*time.Second)
	if err != nil || !strings.Contains(out, "darwin-read-mask-ok") {
		t.Fatalf("darwin read-mask check failed: %v\n%s", err, out)
	}
}

func TestDarwinSeatbeltAsyncStartTerminateAndEgressProxy(t *testing.T) {
	if !isSeatbeltAvailable() {
		t.Skip("macOS sandbox-exec unavailable")
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "darwin-proxy-ok")
	}))
	defer upstream.Close()

	ws := t.TempDir()
	// 1. Async Start + Terminate on sleeping command.
	p, err := Start(t.Context(), "sleep 30", Profile{Workspace: ws})
	if err != nil {
		t.Fatal(err)
	}
	if p.SandboxBackend() != BackendSeatbelt {
		t.Fatalf("backend = %q, want %q", p.SandboxBackend(), BackendSeatbelt)
	}
	go func() { _, _ = io.Copy(io.Discard, p.Stdout()) }()
	go func() { _, _ = io.Copy(io.Discard, p.Stderr()) }()
	if err := p.Terminate(2 * time.Second); err != nil {
		t.Fatalf("terminate: %v", err)
	}
	_ = p.Wait()

	// 2. Domain-restricted proxy denies unauthorized domain and records EgressDenials().
	p2, err := Start(t.Context(), "curl -fsS --max-time 3 http://blocked.example >/dev/null 2>&1", Profile{
		Workspace:       ws,
		OutboundDomains: []string{"*.example.com"},
		DeniedDomains:   []string{"secret.example.com"},
	})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, p2.Stdout()) }()
	go func() { _, _ = io.Copy(io.Discard, p2.Stderr()) }()
	if err := p2.Wait(); err == nil {
		t.Fatal("expected blocked domain curl to fail")
	}
	if !strings.Contains(formatEgressDenials(p2.EgressDenials()), "blocked.example:80") {
		t.Fatalf("expected structured egress denial, got %+v", p2.EgressDenials())
	}

	// 3. Offline Inspect+Verify keeps workspace read-only and provides writable $TMPDIR.
	verifyOut, err := Run(t.Context(), `set -eu
echo "tmp" > "$TMPDIR/check"
if touch ws-leak 2>/dev/null; then echo "wrote-ws"; exit 1; fi
echo "darwin-verify-ok"`, Profile{
		Inspect:         true,
		Verify:          true,
		Mode:            ModeReadOnly,
		OutboundDomains: []string{},
		Workspace:       ws,
	}, 15*time.Second)
	if err != nil || !strings.Contains(verifyOut, "darwin-verify-ok") {
		t.Fatalf("darwin inspect+verify failed: %v\n%s", err, verifyOut)
	}

	// 4. Real `go test` runs cleanly with redirected writable GOCACHE.
	if _, err := exec.LookPath("go"); err == nil {
		goWS := t.TempDir()
		_ = os.WriteFile(filepath.Join(goWS, "go.mod"), []byte("module example.com/mac\n\ngo 1.22\n"), 0o644)
		_ = os.WriteFile(filepath.Join(goWS, "ok_test.go"), []byte("package mac\nimport \"testing\"\nfunc TestOK(t *testing.T) {}\n"), 0o644)
		out, err := Run(context.Background(), "go test -v ./...", Profile{Workspace: goWS}, 30*time.Second)
		if err != nil || !strings.Contains(out, "--- PASS: TestOK") {
			t.Fatalf("darwin go test failed: %v\n%s", err, out)
		}
	}
}

//go:build linux
// +build linux

package impl

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"nekocode/internal/testutil"
	"nekocode/tools/workspace"
)

func TestNativeAvailabilityTracksDisableSetting(t *testing.T) {
	if os.Getenv("NEKOCODE_DISABLE_NATIVE_SANDBOX") != "" || exec.Command("unshare", "--user", "--map-root-user", "true").Run() != nil {
		t.Skip("user namespaces unavailable or disabled")
	}
	t.Setenv("NEKOCODE_DISABLE_NATIVE_SANDBOX", "1")
	if isNativeAvailable() {
		t.Fatal("native backend remained enabled")
	}
	t.Setenv("NEKOCODE_DISABLE_NATIVE_SANDBOX", "")
	if !isNativeAvailable() {
		t.Fatal("temporary disable setting outlived its scope")
	}
}

func TestNativeScratchSurvivesCommandsWithoutSharingTmp(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox not available")
	}
	ws, scratch := t.TempDir(), t.TempDir()
	profile := Profile{Workspace: ws, ScratchDir: scratch, WritePaths: []string{scratch}}
	if _, err := runNativeBash(t.Context(), `printf retained > "$NEKOCODE_SCRATCH/evidence"; mkdir -p "$GOCACHE"; printf cached > "$GOCACHE/entry"; printf transient > /tmp/command-marker`, profile, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	out, err := runNativeBash(t.Context(), `test ! -e /tmp/command-marker && cat "$NEKOCODE_SCRATCH/evidence" "$GOCACHE/entry"`, profile, 10*time.Second)
	if err != nil || out != "retainedcached" {
		t.Fatalf("state lost or /tmp shared: %q, %v", out, err)
	}
}

func TestNativeLoopbackProbe(t *testing.T) {
	if os.Getenv("NEKOCODE_NATIVE_LOOPBACK_PROBE") != "1" {
		t.Skip("sandbox helper only")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("loopback-ok")) }))
	defer server.Close()
	client := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 2 * time.Second}
	response, err := client.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, response.Body.Close)
	data, err := io.ReadAll(response.Body)
	if err != nil || string(data) != "loopback-ok" {
		t.Fatalf("local HTTP failed: %q, %v", data, err)
	}
	if connection, err := net.DialTimeout("tcp4", "198.51.100.1:80", 200*time.Millisecond); err == nil {
		testutil.Cleanup(t, connection.Close)
		t.Fatal("isolated network unexpectedly reached outbound address")
	}
}

func TestNativeLoopbackSupportsHTTPWithoutOutboundNetwork(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox not available")
	}
	ws := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	probe := filepath.Join(ws, "loopback-probe")
	if err = os.WriteFile(probe, data, 0700); err != nil {
		t.Fatal(err)
	}
	command := "NEKOCODE_NATIVE_LOOPBACK_PROBE=1 '" + strings.ReplaceAll(probe, "'", "'\\''") + "' -test.run='^TestNativeLoopbackProbe$' -test.v"
	out, err := runNativeBash(t.Context(), command, Profile{Workspace: ws}, 10*time.Second)
	if err != nil || !strings.Contains(out, "--- PASS: TestNativeLoopbackProbe") {
		t.Fatalf("isolated local HTTP: %v\n%s", err, out)
	}
}

func TestRunNativeBash_SimpleEcho(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox not available (user namespaces not working)")
	}

	ws := t.TempDir()
	out, err := runNativeBash(t.Context(), "echo hello", Profile{Workspace: ws}, 10*time.Second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(out, "hello") {
		t.Fatalf("expected 'hello' in output, got: %q", out)
	}
}

func TestRunNativeBash_WorkspaceWrite(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox not available")
	}

	ws := t.TempDir()
	_, err := runNativeBash(t.Context(), "echo test > wsfile.txt", Profile{Workspace: ws}, 10*time.Second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(ws, "wsfile.txt"))
	if err != nil {
		t.Fatalf("file not written: %v", err)
	}
	if !strings.Contains(string(data), "test") {
		t.Fatalf("file content mismatch: %q", string(data))
	}
}

func TestRunNativeBash_ReadOnlyWorkspace(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox not available")
	}

	ws := t.TempDir()
	_, err := runNativeBash(t.Context(), "echo test > wsfile.txt", Profile{Workspace: ws, Mode: ModeReadOnly}, 10*time.Second)
	if err == nil {
		t.Fatal("expected workspace write to fail in read-only mode")
	}
	if _, statErr := os.Stat(filepath.Join(ws, "wsfile.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("read-only workspace leaked write, stat err = %v", statErr)
	}
}

func TestNativeSeparateReadAndWriteRoots(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox not available")
	}
	base := t.TempDir()
	for _, name := range []string{"project", "reference", "cache"} {
		if err := os.Mkdir(filepath.Join(base, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	p := Profile{
		Workspace:  filepath.Join(base, "project"),
		Mode:       ModeReadOnly,
		ReadPaths:  []string{filepath.Join(base, "reference")},
		WritePaths: []string{filepath.Join(base, "cache")},
	}
	cmd := "test -r ../reference && test ! -w ../reference && test ! -w . && test -w ../cache"
	if out, err := runNativeBash(t.Context(), cmd, p, 10*time.Second); err != nil {
		t.Fatalf("unexpected mount permissions: %v, %s", err, out)
	}
}

func TestRunNativeBash_TmpIsIsolated(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox not available")
	}

	ws := t.TempDir()
	// Write to /tmp inside sandbox, verify it does NOT appear on host /tmp.
	_, err := runNativeBash(t.Context(), "echo isolated > /tmp/nekocode_isolated_test", Profile{Workspace: ws}, 10*time.Second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	_, err = os.Stat("/tmp/nekocode_isolated_test")
	if err == nil {
		t.Fatal("file in sandbox /tmp leaked to host")
	}
}

func TestRunNativeBash_CommandFailure(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox not available")
	}

	ws := t.TempDir()
	_, err := runNativeBash(t.Context(), "exit 42", Profile{Workspace: ws}, 10*time.Second)
	if err == nil {
		t.Fatal("expected error for non-zero exit")
	}
}

func TestRunNativeBash_CachePathMounted(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox not available")
	}

	home, _ := os.UserHomeDir()
	if home == "" {
		t.Skip("no home directory")
	}

	cacheDir := filepath.Join(home, ".npm")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatalf("create cache dir: %v", err)
	}

	ws := t.TempDir()
	out, err := runNativeBash(t.Context(), "ls ~/.npm", Profile{
		Workspace:  ws,
		WritePaths: []string{cacheDir},
	}, 10*time.Second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Output should not contain "No such file" — the mount worked.
	if strings.Contains(out, "No such file") {
		t.Fatalf("cache path not mounted: %q", out)
	}
}

// Verify source creation independently of host HOME permissions.
func TestRunNativeBash_WritePathCreated(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox not available")
	}
	testNativeWritePathCreation(t, t.TempDir())
}

// Also cover a source beneath a top-level bind that becomes read-only inside
// the sandbox. The host directory itself must be writable to honor WritePaths.
func TestRunNativeBash_WritePathCreatedUnderHome(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox not available")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("no home directory: %v", err)
	}
	base, err := os.MkdirTemp(home, ".nekocode_test_writepath_")
	if err != nil {
		if errors.Is(err, syscall.EROFS) || errors.Is(err, os.ErrPermission) {
			t.Skipf("host HOME is not writable: %v", err)
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	testNativeWritePathCreation(t, base)
}

func testNativeWritePathCreation(t *testing.T, base string) {
	t.Helper()
	newDir := filepath.Join(base, "missing", "nested")
	ws := t.TempDir()
	file := filepath.Join(newDir, "file.txt")
	command := "echo data > '" + strings.ReplaceAll(file, "'", "'\"'\"'") + "'"
	_, err := runNativeBash(t.Context(), command, Profile{
		Workspace: ws, WritePaths: []string{newDir},
	}, 10*time.Second)
	if err != nil {
		t.Fatalf("write to non-existent WritePath failed: %v", err)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "data\n" {
		t.Fatalf("host WritePath did not receive data: %q, %v", data, err)
	}
}

func TestRunNativeBash_ReadOnlySystem(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox not available")
	}

	ws := t.TempDir()
	// Try to write to /usr — should fail because it's read-only.
	_, err := runNativeBash(t.Context(), "echo x > /usr/test_write", Profile{Workspace: ws}, 10*time.Second)
	if err == nil {
		t.Fatal("expected write to /usr to fail")
	}
}

func TestRunNativeBash_Timeout(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox not available")
	}

	ws := t.TempDir()
	_, err := runNativeBash(t.Context(), "sleep 30", Profile{Workspace: ws}, 2*time.Second)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if !strings.Contains(err.Error(), "timed out") && !strings.Contains(err.Error(), "signal: killed") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRunNativeBash_LargeOutput(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox not available")
	}

	ws := t.TempDir()
	// Generate output larger than maxOutputBytes (1MB).
	out, err := runNativeBash(t.Context(), "head -c 2000000 /dev/urandom | base64", Profile{Workspace: ws}, 30*time.Second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(out) > maxOutputBytes+100 {
		t.Fatalf("output not truncated: got %d bytes", len(out))
	}
}

func TestDelegatedNativeProfileMountsOwnOutputReadOnly(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native namespaces unavailable")
	}
	project, private := t.TempDir(), t.TempDir()
	own := filepath.Join(private, "subagents", "selected")
	if err := os.MkdirAll(own, 0700); err != nil {
		t.Fatal(err)
	}
	profile := Profile{Workspace: project, PrivateFiles: workspace.PrivateFiles{Directories: []string{private}, Output: own}}
	out, err := Run(t.Context(), "cat /proc/self/mountinfo", profile, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	mounts := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 5 {
			mounts[fields[4]] = fields[5]
		}
	}
	for _, dir := range []string{private, own} {
		if !slices.Contains(strings.Split(mounts[dir], ","), "ro") {
			t.Errorf("expected read-only task mount at %s, options %q", dir, mounts[dir])
		}
	}
}

func TestDelegatedShellRequiresReadIsolation(t *testing.T) {
	available := isNativeAvailable
	isNativeAvailable = func() bool { return false }
	t.Cleanup(func() { isNativeAvailable = available })
	profile := Profile{Workspace: t.TempDir(), PrivateFiles: workspace.PrivateFiles{Directories: []string{t.TempDir()}}}
	_, runErr := Run(t.Context(), "true", profile, time.Second)
	_, startErr := Start(t.Context(), "true", profile)
	for _, err := range []error{runErr, startErr} {
		if !errors.Is(err, errPrivateFilesUnavailable) || errors.As(err, new(UnavailableError)) {
			t.Fatalf("unexpected delegated fallback: %v", err)
		}
	}
}

func TestInspectionFreezesWorkspaceAndTemporaryMounts(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox unavailable")
	}
	ws := t.TempDir()
	if out, err := exec.Command("git", "init", ws).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(ws, "visible"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	p := Profile{Inspect: true, Mode: ModeReadOnly, OutboundDomains: []string{}, Workspace: ws}
	out, err := Run(t.Context(), `set -e; git status --porcelain; test "$(cat visible)" = hello; test -z "$NEKOCODE_SCRATCH"; for f in visible .git/temp /tmp/temp /run/temp /temp; do if touch "$f" 2>/dev/null; then echo "wrote $f"; exit 1; fi; done; echo frozen`, p, 10*time.Second)
	if err != nil || !strings.Contains(out, "?? visible") || !strings.Contains(out, "frozen") {
		t.Fatalf("%v %s", err, out)
	}
}

func TestInspectionDoesNotFallBackToUnrestrictedBackend(t *testing.T) {
	t.Setenv("NEKOCODE_DISABLE_NATIVE_SANDBOX", "1")
	ws := t.TempDir()
	p := Profile{Inspect: true, Mode: ModeReadOnly, OutboundDomains: []string{}, Workspace: ws}
	if _, err := Start(t.Context(), "true", p); err == nil {
		t.Fatal("inspection started without native isolation")
	}
	for _, mutate := range []func(*Profile){
		func(p *Profile) { p.Network = true },
		func(p *Profile) { p.OutboundDomains = nil },
		func(p *Profile) { p.WritePaths = []string{ws} },
		func(p *Profile) { p.ScratchDir = ws },
		func(p *Profile) { p.Mode = ModeWorkspaceWrite },
	} {
		bad := p
		mutate(&bad)
		if err := protectAuthority(bad); err == nil {
			t.Fatalf("accepted %#v", bad)
		}
	}
}

func TestInspectionVerificationHasOnlyDisposableTemp(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox unavailable")
	}
	ws := t.TempDir()
	if err := os.Mkdir(filepath.Join(ws, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	p := Profile{Inspect: true, Verify: true, Workspace: ws, Mode: ModeReadOnly, OutboundDomains: []string{}}
	command := `set -eu
test -z "${NEKOCODE_SCRATCH:-}"
test ! -e "$TMPDIR/marker"
test "$TMPDIR" = "$GOTMPDIR"
mkdir -p "$GOCACHE" "$XDG_CACHE_HOME"
printf verified > "$TMPDIR/marker"
for f in project .git/marker /tmp/marker /run/marker /marker; do
 if touch "$f" 2>/dev/null; then echo "unexpected write: $f"; exit 1; fi
done
cat "$TMPDIR/marker"`
	for range 2 {
		out, err := Run(t.Context(), command, p, 10*time.Second)
		if err != nil || !strings.Contains(out, "verified") {
			t.Fatalf("%v %s", err, out)
		}
	}
	for _, change := range []func(*Profile){
		func(p *Profile) { p.Inspect = false },
		func(p *Profile) { p.Mode = ModeWorkspaceWrite },
		func(p *Profile) { p.WritePaths = []string{ws} },
		func(p *Profile) { p.ScratchDir = ws },
		func(p *Profile) { p.Network = true },
	} {
		bad := p
		change(&bad)
		if err := protectAuthority(bad); err == nil {
			t.Fatal("verification relaxed authority")
		}
	}
}

func TestNativeDefaultDropsPrivilegesAndInstallsSeccomp(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox unavailable")
	}
	ws := t.TempDir()
	cmd := `set -eu
awk '/^(NoNewPrivs|CapEff|CapBnd|Seccomp):/ { print $1, $2 }' /proc/self/status
if unshare --user true 2>/dev/null; then
  echo "unshare-succeeded"
  exit 1
fi
echo "seccomp-blocked-unshare"`
	out, err := Run(t.Context(), cmd, Profile{Workspace: ws}, 10*time.Second)
	if err != nil {
		t.Fatalf("default hardened sandbox failed: %v\n%s", err, out)
	}
	for _, want := range []string{
		"NoNewPrivs: 1",
		"CapEff: 0000000000000000",
		"CapBnd: 0000000000000000",
		"Seccomp: 2",
		"seccomp-blocked-unshare",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in default sandbox status:\n%s", want, out)
		}
	}
}

func TestNativeProtectsWorkspaceSensitivePathsReadOnly(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox unavailable")
	}
	ws := t.TempDir()
	for _, dir := range []string{".git/hooks", ".vscode"} {
		if err := os.MkdirAll(filepath.Join(ws, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		".git/hooks/pre-commit": "#!/bin/sh\nexit 0\n",
		".git/config":           "[core]\n\trepositoryformatversion = 0\n",
		".vscode/tasks.json":    "{}\n",
		".mcp.json":             "{}\n",
		".bashrc":               "# rc\n",
	}
	for rel, content := range files {
		if err := os.WriteFile(filepath.Join(ws, rel), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cmd := `set -eu
echo "code" > main.go
echo "idx" > .git/index
test -r .git/config
test -r .mcp.json
for target in .git/hooks/pre-commit .git/hooks/evil .git/config .vscode/tasks.json .vscode/evil.json .mcp.json .bashrc; do
  if (echo "pwn" > "$target") 2>/dev/null; then
    echo "unexpected write to $target"
    exit 1
  fi
done
for target in .git/config .mcp.json .bashrc .git/hooks .vscode; do
  if rm -rf "$target" 2>/dev/null; then
    echo "unexpected remove of $target"
    exit 1
  fi
  if mv "$target" "$target.bak" 2>/dev/null; then
    echo "unexpected rename of $target"
    exit 1
  fi
done
echo "protected-ok"`
	out, err := Run(t.Context(), cmd, Profile{Workspace: ws}, 10*time.Second)
	if err != nil || !strings.Contains(out, "protected-ok") {
		t.Fatalf("protected workspace paths check failed: %v\n%s", err, out)
	}

	// Non-existent protected paths must never be materialized as placeholder files on host.
	for _, absent := range []string{".idea", ".gitmodules", ".zshrc", ".profile"} {
		if _, err := os.Lstat(filepath.Join(ws, absent)); !os.IsNotExist(err) {
			t.Fatalf("absent protected path %s was unexpectedly materialized: %v", absent, err)
		}
	}

	// Explicit opt-out allows modifying protected paths when authorized.
	out, err = Run(t.Context(), `echo "# updated" >> .mcp.json && echo optout-ok`, Profile{
		Workspace:                     ws,
		AllowProtectedWorkspaceWrites: true,
	}, 10*time.Second)
	if err != nil || !strings.Contains(out, "optout-ok") {
		t.Fatalf("explicit opt-out failed: %v\n%s", err, out)
	}

	// AllowGitConfig unlocks .git/config while keeping .git/hooks read-only.
	out, err = Run(t.Context(), `set -eu
echo "# git-config-ok" >> .git/config
if (echo "pwn" > .git/hooks/evil) 2>/dev/null; then
  echo "hooks-unlocked"
  exit 1
fi
echo "git-config-only-ok"`, Profile{
		Workspace:      ws,
		AllowGitConfig: true,
	}, 10*time.Second)
	if err != nil || !strings.Contains(out, "git-config-only-ok") {
		t.Fatalf("AllowGitConfig check failed: %v\n%s", err, out)
	}
}

func TestNativeDenyReadAndAllowReadExceptions(t *testing.T) {
	if !isNativeAvailable() {
		t.Skip("native sandbox unavailable")
	}
	base := t.TempDir()
	ws := filepath.Join(base, "repo")
	// Mount hostHomeRead via ReadPaths so its files are genuinely visible inside
	// the sandbox (mirroring host $HOME) before DenyRead masks are applied.
	hostHomeRead := filepath.Join(base, "home")
	secretDir := filepath.Join(hostHomeRead, "secrets")
	allowedSubDir := filepath.Join(secretDir, "public")
	secretFile := filepath.Join(hostHomeRead, "token.txt")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(allowedSubDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretDir, "id_rsa"), []byte("PRIVATE-KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretDir, "known_hosts"), []byte("github.com ssh-ed25519 AAA\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sharedKnownHosts := filepath.Join(hostHomeRead, "shared-known-hosts")
	if err := os.WriteFile(sharedKnownHosts, []byte("gitlab.com ssh-ed25519 BBB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	allowedSymlink := filepath.Join(secretDir, "linked_hosts")
	if err := os.Symlink(sharedKnownHosts, allowedSymlink); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(allowedSubDir, "info.txt"), []byte("public-info\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretFile, []byte("SUPER-SECRET-TOKEN"), 0o600); err != nil {
		t.Fatal(err)
	}
	dotfileTarget := filepath.Join(hostHomeRead, "dotfiles-npmrc")
	if err := os.WriteFile(dotfileTarget, []byte("//registry/:_authToken=LEAK"), 0o600); err != nil {
		t.Fatal(err)
	}
	dotfileLink := filepath.Join(hostHomeRead, ".npmrc")
	if err := os.Symlink(dotfileTarget, dotfileLink); err != nil {
		t.Fatal(err)
	}
	danglingLink := filepath.Join(hostHomeRead, ".broken-rc")
	if err := os.Symlink("/tmp/definitely-missing-in-sandbox-tmp", danglingLink); err != nil {
		t.Fatal(err)
	}

	// Baseline: without DenyRead, both secretDir and secretFile are readable.
	baselineOut, err := Run(t.Context(), `grep -q "PRIVATE-KEY" "`+filepath.Join(secretDir, "id_rsa")+`" && grep -q "SUPER-SECRET-TOKEN" "`+secretFile+`" && echo baseline-ok`, Profile{
		Workspace: ws,
		ReadPaths: []string{hostHomeRead},
	}, 10*time.Second)
	if err != nil || !strings.Contains(baselineOut, "baseline-ok") {
		t.Fatalf("baseline read check failed: %v\n%s", err, baselineOut)
	}

	profile := Profile{
		Workspace: ws,
		ReadPaths: []string{hostHomeRead},
		DenyRead:  []string{secretDir, secretFile, dotfileLink, danglingLink, filepath.Join(hostHomeRead, "nonexistent")},
		AllowRead: []string{filepath.Join(secretDir, "known_hosts"), allowedSymlink, allowedSubDir},
	}
	cmd := `set -eu
test ! -e /.nekocode-empty-ro
test ! -e "` + filepath.Join(secretDir, "id_rsa") + `"
if touch "` + filepath.Join(secretDir, "newfile") + `" 2>/dev/null; then
  echo "wrote-masked-dir"
  exit 1
fi
grep -q "github.com" "` + filepath.Join(secretDir, "known_hosts") + `"
grep -q "gitlab.com" "` + allowedSymlink + `"
grep -q "public-info" "` + filepath.Join(allowedSubDir, "info.txt") + `"
if (echo "x" >> "` + filepath.Join(secretDir, "known_hosts") + `") 2>/dev/null; then
  echo "wrote-allowed-read-file"
  exit 1
fi
if [ -s "` + secretFile + `" ]; then
  echo "leaked-secret-file"
  exit 1
fi
if [ -s "` + dotfileLink + `" ] || [ -s "` + dotfileTarget + `" ]; then
  echo "leaked-symlink-target"
  exit 1
fi
if (echo "x" > "` + secretFile + `") 2>/dev/null; then
  echo "wrote-masked-file"
  exit 1
fi
echo "deny-read-ok"`
	out, err := Run(t.Context(), cmd, profile, 10*time.Second)
	if err != nil || !strings.Contains(out, "deny-read-ok") {
		t.Fatalf("deny_read/allow_read check failed: %v\n%s", err, out)
	}
	if _, err := os.Lstat(filepath.Join(hostHomeRead, "nonexistent")); !os.IsNotExist(err) {
		t.Fatalf("nonexistent deny_read target was materialized: %v", err)
	}

	// Exact AllowRead matching DenyRead opts out of masking that directory.
	out, err = Run(t.Context(), `grep -q "PRIVATE-KEY" "`+filepath.Join(secretDir, "id_rsa")+`" && echo exact-allow-ok`, Profile{
		Workspace: ws,
		ReadPaths: []string{hostHomeRead},
		DenyRead:  []string{secretDir},
		AllowRead: []string{secretDir},
	}, 10*time.Second)
	if err != nil || !strings.Contains(out, "exact-allow-ok") {
		t.Fatalf("exact allow_read opt-out failed: %v\n%s", err, out)
	}

	// Explicit DenyRead must fail closed when native namespaces are unavailable.
	available := isNativeAvailable
	isNativeAvailable = func() bool { return false }
	t.Cleanup(func() { isNativeAvailable = available })
	for _, err := range []error{
		func() error { _, e := Run(t.Context(), "true", profile, time.Second); return e }(),
		func() error { _, e := Start(t.Context(), "true", profile); return e }(),
	} {
		if !errors.Is(err, errDenyReadUnavailable) || errors.As(err, new(UnavailableError)) {
			t.Fatalf("deny_read fell back instead of failing closed: %v", err)
		}
	}
}

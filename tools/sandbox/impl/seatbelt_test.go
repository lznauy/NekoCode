package impl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/tools/workspace"
)

func TestBuildSeatbeltProfileWorkspaceWriteAndProtectionOrder(t *testing.T) {
	resolve := func(p string) (string, error) {
		if strings.HasPrefix(p, "/var/") {
			return "/private" + p, nil
		}
		return p, nil
	}
	sbpl, err := buildSeatbeltProfile(seatbeltConfig{
		Profile: Profile{
			Mode:       ModeWorkspaceWrite,
			ScratchDir: "/Users/dev/Library/Caches/nekocode/shell/actor-1",
			DenyRead:   []string{"/Users/dev/.ssh", "/Users/dev/.aws"},
			AllowRead:  []string{"/Users/dev/.ssh/known_hosts", "/Users/dev/.aws"},
			PrivateFiles: workspace.PrivateFiles{
				Directories: []string{"/Users/dev/.nekocode/sessions/parent"},
				Output:      "/Users/dev/.nekocode/sessions/parent/subagents/worker",
			},
		},
		Workspace:      "/Users/dev/project",
		TempDir:        "/var/folders/tmp/sb1",
		ProxyPort:      43210,
		AuthorityDir:   "/Users/dev/.nekocode/permissions",
		RunID:          "nk-test-run1",
		ResolveSymlink: resolve,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify workspace write & actor scratch are allowed, while high-risk paths and authority dir are denied AFTER allow (last-match-wins) with RunID tags.
	allowWS := `(allow file-write* (subpath "/Users/dev/project"))`
	allowScratch := `(allow file-write* (subpath "/Users/dev/Library/Caches/nekocode/shell/actor-1"))`
	denyHooks := `(deny file-write* (with message "nk-test-run1") (subpath "/Users/dev/project/.git/hooks"))`
	denyConfig := `(deny file-write* (with message "nk-test-run1") (subpath "/Users/dev/project/.git/config"))`
	denyUnlinkMCP := `(deny file-write-unlink (with message "nk-test-run1") (literal "/Users/dev/project/.mcp.json"))`
	denyAuth := `(deny file-write* (with message "nk-test-run1") (subpath "/Users/dev/.nekocode/permissions"))`
	for _, snippet := range []string{allowWS, allowScratch, denyHooks, denyConfig, denyUnlinkMCP, denyAuth} {
		if !strings.Contains(sbpl, snippet) {
			t.Fatalf("missing %q in SBPL:\n%s", snippet, sbpl)
		}
	}
	if strings.Index(sbpl, allowWS) > strings.Index(sbpl, denyHooks) {
		t.Fatal("Seatbelt write-deny for .git/hooks must appear after workspace write-allow")
	}
	if strings.Index(sbpl, allowWS) > strings.Index(sbpl, denyAuth) {
		t.Fatal("Seatbelt write-deny for authority dir must appear after workspace write-allow")
	}

	// Symlink variant for /var -> /private/var must be emitted for TempDir.
	if !strings.Contains(sbpl, `(allow file-write* (subpath "/private/var/folders/tmp/sb1"))`) {
		t.Fatalf("missing symlink-expanded TempDir in SBPL:\n%s", sbpl)
	}

	// Core same-sandbox signal and process-info rules must be present.
	for _, coreRule := range []string{
		"(allow signal (target same-sandbox))",
		"(allow process-info* (target same-sandbox))",
		`(deny file-write-unlink (with message "nk-test-run1") (literal "/Users/dev/project/.git"))`,
	} {
		if !strings.Contains(sbpl, coreRule) {
			t.Fatalf("missing core rule %q in SBPL:\n%s", coreRule, sbpl)
		}
	}

	// Read hiding: .ssh denied, metadata traversal allowed on .ssh, known_hosts re-allowed; .aws opted out via exact AllowRead.
	denySSH := `(deny file-read* (with message "nk-test-run1") (subpath "/Users/dev/.ssh"))`
	metaSSH := `(allow file-read-metadata (literal "/Users/dev/.ssh"))`
	allowKnownHosts := `(allow file-read* (literal "/Users/dev/.ssh/known_hosts"))`
	if !strings.Contains(sbpl, denySSH) || !strings.Contains(sbpl, metaSSH) || !strings.Contains(sbpl, allowKnownHosts) {
		t.Fatalf("missing deny/metadata/allow read rules:\n%s", sbpl)
	}
	if strings.Index(sbpl, denySSH) > strings.Index(sbpl, metaSSH) || strings.Index(sbpl, metaSSH) > strings.Index(sbpl, allowKnownHosts) {
		t.Fatal("metadata traversal and AllowRead carve-out must appear after DenyRead in Seatbelt last-match-wins order")
	}
	if strings.Contains(sbpl, `(deny file-read* (with message "nk-test-run1") (subpath "/Users/dev/.aws"))`) {
		t.Fatal("exact AllowRead should opt out of DenyRead for .aws")
	}

	// PrivateFiles: parent denied, intermediate ancestors allow metadata traversal, worker output re-allowed read-only.
	denyParent := `(deny file-read* (with message "nk-test-run1") (subpath "/Users/dev/.nekocode/sessions/parent"))`
	metaSubagents := `(allow file-read-metadata (literal "/Users/dev/.nekocode/sessions/parent/subagents"))`
	allowWorker := `(allow file-read* (subpath "/Users/dev/.nekocode/sessions/parent/subagents/worker"))`
	if strings.Index(sbpl, denyParent) < 0 || strings.Index(sbpl, metaSubagents) < strings.Index(sbpl, denyParent) || strings.Index(sbpl, allowWorker) < strings.Index(sbpl, metaSubagents) {
		t.Fatalf("invalid PrivateFiles ordering in SBPL:\n%s", sbpl)
	}

	// Proxy network policy: deny network* then allow ONLY valid SBPL "localhost:<port>"
	// (literal "127.0.0.1:<port>" / "::1:<port>" is rejected by Apple's SBPL compiler).
	for _, netRule := range []string{
		`(deny network* (with message "nk-test-run1"))`,
		`(allow network-outbound (remote ip "localhost:43210"))`,
	} {
		if !strings.Contains(sbpl, netRule) {
			t.Fatalf("missing network rule %q in SBPL:\n%s", netRule, sbpl)
		}
	}
	for _, invalid := range []string{`127.0.0.1:43210`, `::1:43210`} {
		if strings.Contains(sbpl, invalid) {
			t.Fatalf("invalid Apple SBPL literal IP %q emitted:\n%s", invalid, sbpl)
		}
	}
}

func TestBuildSeatbeltProfileModesAndValidation(t *testing.T) {
	// AllowGitConfig unlocks .git/config while keeping .git/hooks locked.
	sbpl, err := buildSeatbeltProfile(seatbeltConfig{
		Profile:   Profile{Mode: ModeWorkspaceWrite, AllowGitConfig: true},
		Workspace: "/repo",
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sbpl, "/repo/.git/config") {
		t.Fatalf("AllowGitConfig should not deny .git/config:\n%s", sbpl)
	}
	if !strings.Contains(sbpl, `(deny file-write* (subpath "/repo/.git/hooks"))`) {
		t.Fatalf("AllowGitConfig must keep .git/hooks locked:\n%s", sbpl)
	}

	// Inspect+Verify: workspace not writable, only disposable TempDir writable, offline.
	verifySBPL, err := buildSeatbeltProfile(seatbeltConfig{
		Profile:   Profile{Inspect: true, Verify: true, Mode: ModeReadOnly, OutboundDomains: []string{}},
		Workspace: "/repo",
		TempDir:   "/tmp/verify-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(verifySBPL, `(allow file-write* (subpath "/repo"))`) {
		t.Fatal("Inspect+Verify must not allow workspace writes")
	}
	if !strings.Contains(verifySBPL, `(allow file-write* (subpath "/tmp/verify-1"))`) {
		t.Fatal("Inspect+Verify must allow disposable TempDir writes")
	}
	if !strings.Contains(verifySBPL, "(deny network*)") || strings.Contains(verifySBPL, "(allow network*)") {
		t.Fatal("Inspect+Verify must stay offline")
	}

	// Reject policy injection via newlines or hiding root "/".
	if _, err := buildSeatbeltProfile(seatbeltConfig{
		Profile:   Profile{DenyRead: []string{"/"}},
		Workspace: "/repo",
	}); err == nil {
		t.Fatal("expected deny_read root rejection")
	}
	if _, err := buildSeatbeltProfile(seatbeltConfig{
		Profile:   Profile{},
		Workspace: "/repo\n(allow default)",
	}); err == nil {
		t.Fatal("expected control character rejection")
	}

	// Real monorepo directory: nested .vscode and .mcp.json are included in SBPL.
	mono := t.TempDir()
	_ = os.MkdirAll(filepath.Join(mono, "packages", "web", ".vscode"), 0o755)
	_ = os.WriteFile(filepath.Join(mono, "packages", "web", ".mcp.json"), []byte("{}"), 0o644)
	monoSBPL, err := buildSeatbeltProfile(seatbeltConfig{
		Profile:   Profile{Mode: ModeWorkspaceWrite},
		Workspace: mono,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		filepath.Join(mono, "packages", "web", ".vscode"),
		filepath.Join(mono, "packages", "web", ".mcp.json"),
	} {
		if !strings.Contains(monoSBPL, want) {
			t.Fatalf("missing nested protected path %q in SBPL:\n%s", want, monoSBPL)
		}
	}
}

func TestParseSeatbeltViolations(t *testing.T) {
	sample := `
2026-12-25 13:15:00.123 Df kernel[0:1] (Sandbox) Sandbox: bash(4200) deny(1) file-write-create /repo/.git/hooks/evil nk-run-a
2026-12-25 13:15:00.124 Df kernel[0:1] (Sandbox) Sandbox: bash(4200) deny(1) file-write-create /repo/.git/hooks/evil nk-run-a
2026-12-25 13:15:00.125 Df kernel[0:1] (Sandbox) Sandbox: curl(4201) deny(1) network-outbound 93.184.216.34:443 nk-run-a
2026-12-25 13:15:00.126 Df kernel[0:1] (Sandbox) Sandbox: python(5500) deny(1) file-read-data /Users/dev/.ssh/id_rsa nk-run-b
2026-12-25 13:15:00.127 Df kernel[0:1] (Sandbox) Sandbox: unrelated(9999) allow something nk-run-a
`
	runA := parseSeatbeltViolations(sample, "nk-run-a", 4200)
	if len(runA) != 2 || runA[0] != "deny(1) file-write-create /repo/.git/hooks/evil" || runA[1] != "deny(1) network-outbound 93.184.216.34:443" {
		t.Fatalf("runA violations (must exclude runB) = %v", runA)
	}
	runB := parseSeatbeltViolations(sample, "nk-run-b", 4200)
	if len(runB) != 1 || runB[0] != "deny(1) file-read-data /Users/dev/.ssh/id_rsa" {
		t.Fatalf("runB violations = %v", runB)
	}
	exactPID := parseSeatbeltViolations(sample, "", 4200)
	if len(exactPID) != 1 || !strings.HasPrefix(exactPID[0], "deny(1) file-write-create /repo/.git/hooks/evil") {
		t.Fatalf("exact pid violations = %v", exactPID)
	}
}

func TestBuildSeatbeltProfileSymlinkedDenyAndAllowRead(t *testing.T) {
	resolve := func(p string) (string, error) {
		if strings.HasPrefix(p, "/var/") {
			return "/private" + p, nil
		}
		return p, nil
	}
	// Workspace is canonicalized (/private/var/...), while user passes /var/...
	// in deny_read and relative path in allow_read (resolved against Workspace).
	sbpl, err := buildSeatbeltProfile(seatbeltConfig{
		Profile: Profile{
			Mode:      ModeWorkspaceWrite,
			DenyRead:  []string{"/var/folders/ws", "/var/folders/ws/secrets"},
			AllowRead: []string{"secrets/public.txt"},
		},
		Workspace:      "/private/var/folders/ws",
		ResolveSymlink: resolve,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Workspace itself (via /var symlink alias) must NOT be read-denied.
	if strings.Contains(sbpl, `(deny file-read* (subpath "/private/var/folders/ws"))`) {
		t.Fatalf("symlinked deny_read hid workspace itself:\n%s", sbpl)
	}
	// secrets/public.txt carve-out must still be emitted even though deny_read used /var and allow_read resolved to /private/var.
	for _, want := range []string{
		`(deny file-read* (subpath "/private/var/folders/ws/secrets"))`,
		`(allow file-read-metadata (literal "/private/var/folders/ws/secrets"))`,
		`(allow file-read* (literal "/private/var/folders/ws/secrets/public.txt"))`,
	} {
		if !strings.Contains(sbpl, want) {
			t.Fatalf("missing %q in SBPL:\n%s", want, sbpl)
		}
	}
}

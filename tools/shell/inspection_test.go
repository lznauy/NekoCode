package shell

import (
	"nekocode/tools/core"
	"strings"
	"testing"
)

func TestInspectionRejectsWritableAndHostRequests(t *testing.T) {
	tool := &ShellTool{InspectOnly: true}
	for _, args := range []map[string]any{{"sandbox_mode": "host"}, {"sandbox_mode": "workspace-write"}, {"network": true}, {"writable_roots": []any{t.TempDir()}}, {"outbound_domains": []any{"example.com"}}} {
		if r := tool.effectiveSandboxRequest(args); r.validationErr == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	r := tool.effectiveSandboxRequest(nil)
	if r.Mode != "read-only" || r.OutboundDomains == nil || len(r.OutboundDomains) != 0 {
		t.Fatalf("bad defaults: %+v", r)
	}
	_, err := tool.ExecuteWithPermission(t.Context(), map[string]any{"command": "true"}, core.PermissionRequest{Capabilities: []string{core.CapProcessHost}})
	if err == nil || !strings.Contains(err.Error(), "host") {
		t.Fatalf("unexpected host grant handling: %v", err)
	}
}

func TestVerificationRequiresInspection(t *testing.T) {
	inspect := &ShellTool{InspectOnly: true}
	for _, bad := range []map[string]any{
		{"verify": "true"}, {"verify": nil}, {"verify": true, "network": true},
		{"verify": true, "sandbox_mode": "host"}, {"verify": true, "writable_roots": []any{t.TempDir()}},
	} {
		if inspect.effectiveSandboxRequest(bad).validationErr == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
	args := map[string]any{"verify": true}
	if (&ShellTool{}).effectiveSandboxRequest(args).validationErr == nil {
		t.Fatal("ordinary shell silently accepted verify")
	}
	if req := inspect.effectiveSandboxRequest(args); req.validationErr != nil || req.Mode != "read-only" || req.OutboundDomains == nil || len(req.OutboundDomains) != 0 {
		t.Fatal(req)
	}
}

func TestInspectionRecoveryHints(t *testing.T) {
	for _, tc := range []struct {
		inspect             bool
		output, want, avoid string
	}{
		{true, "Read-only file system", "fresh $TMPDIR", "writable_roots"},
		{true, "cd: /.nekocode-verify-123/foo: No such file or directory", "same command", "sandbox_mode"},
		{true, "go.mod: No such file or directory", "go.mod", "recovery_hint"},
		{false, "Read-only file system", "writable_roots", "verify=true"},
	} {
		got := formatProcessResult(processResult{info: processInfo{status: "failed", inspect: tc.inspect}, output: tc.output})
		if !strings.Contains(got, tc.want) || strings.Contains(got, tc.avoid) {
			t.Errorf("unexpected recovery advice %q", got)
		}
	}
}

func TestInspectionBuildScratchAfterMaskedFailure(t *testing.T) {
	for _, status := range []string{"done", "failed"} {
		r := processResult{info: processInfo{status: status, inspect: true}, output: "go: mkdir /tmp/go-build123: read-only file system\nexit=0"}
		if got := shellCompletionHints(r); !strings.Contains(got, "verify=true") || !strings.Contains(got, "GOCACHE") {
			t.Fatal(got)
		}
		r.info.inspect = false
		if got := shellCompletionHints(r); got != "" {
			t.Fatal(got)
		}
	}
}

func TestInspectionBuildSpaceHint(t *testing.T) {
	for _, status := range []string{"running", "failed", "done"} {
		for _, diagnostic := range []string{
			"link: cannot write /.nekocode-verify-123/go-link/1.o: no space left on device",
			"link: mapping output file failed: no space left on device",
		} {
			r := processResult{info: processInfo{status: status, inspect: true}, output: diagnostic}
			if got := shellCompletionHints(r); !strings.Contains(got, "incomplete") {
				t.Fatal(got)
			}
			r.info.inspect = false
			if got := shellCompletionHints(r); got != "" {
				t.Fatal(got)
			}
		}
	}
}

func TestInspectionProbeSetupDiagnostic(t *testing.T) {
	for _, status := range []string{"running", "done", "failed"} {
		r := processResult{info: processInfo{status: status, inspect: true}, output: "mkdir: cannot create directory /tmp/probe: Read-only file system"}
		if got := formatProcessResult(r); !strings.Contains(got, "$TMPDIR") || strings.Contains(got, "writable_roots") {
			t.Fatal(got)
		}
		r.info.inspect = false
		if got := formatProcessResult(r); strings.Contains(got, "fixtures") {
			t.Fatal(got)
		}
	}
}

func TestOfflineModuleLookupAdvice(t *testing.T) {
	for _, status := range []string{"running", "failed", "done"} {
		for _, diagnostic := range []string{"go: module lookup disabled by GOPROXY=off", "Get https://proxy.invalid/pkg/@v/v1.zip: proxyconnect tcp: connection refused\nEXIT=141"} {
			r := processResult{info: processInfo{status: status, inspect: true}, output: diagnostic}
			if got := shellCompletionHints(r); !strings.Contains(got, "GOMODCACHE") {
				t.Fatal(got)
			}
			r.info.inspect = false
			if got := shellCompletionHints(r); got != "" {
				t.Fatal(got)
			}
		}
	}
	r := processResult{info: processInfo{status: "failed", inspect: true}, output: "proxyconnect tcp: connection refused"}
	if got := shellCompletionHints(r); got != "" {
		t.Fatal(got)
	}
}

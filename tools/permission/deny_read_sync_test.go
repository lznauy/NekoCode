package permission

import (
	"path/filepath"
	"testing"

	"nekocode/protocol"
)

func TestGlobalSandboxDenyReadAppliesToBuiltInFileReadTools(t *testing.T) {
	ws := "/work/repo"
	home := "/home/dev"
	decl := PermissionsDecl{
		Sandbox: map[string]protocol.SandboxConfig{
			"shell": {
				DenyRead:  []string{"./.env", "secrets", "~/.cloud", "/etc/private.key", "./opted-out.txt"},
				AllowRead: []string{"opted-out.txt", "secrets/public.txt"},
			},
			// Command-specific deny_read must NOT globally block built-in file tools.
			"shell(curl *)": {
				DenyRead: []string{"only-for-curl.txt"},
			},
		},
	}

	engine, err := NewEngineForWorkspace(decl, nil, "")
	if err != nil {
		t.Fatalf("NewEngineForWorkspace: %v", err)
	}

	deniedTargets := []string{
		filepath.Join(ws, ".env"),
		filepath.Join(ws, "secrets", "prod.pem"),
		filepath.Join(home, ".cloud", "credentials"),
		"/etc/private.key",
	}
	for _, tool := range []string{"read", "grep", "glob", "list", "tree", "diff"} {
		for _, target := range deniedTargets {
			dec := engine.EvaluateContext(t.Context(), tool, CallInfoForPath(target, ws, home), EffectAllow)
			if dec.Effect != EffectDeny {
				t.Errorf("tool=%s target=%s: got %v, want EffectDeny", tool, target, dec.Effect)
			}
		}
	}

	// Non-denied files, exact opt-outs (even with ./ spelling diff), allow_read
	// subpath carve-outs, and command-specific deny_read remain allowed.
	for _, target := range []string{
		filepath.Join(ws, "main.go"),
		filepath.Join(ws, "opted-out.txt"),
		filepath.Join(ws, "secrets", "public.txt"),
		filepath.Join(ws, "only-for-curl.txt"),
	} {
		dec := engine.EvaluateContext(t.Context(), "read", CallInfoForPath(target, ws, home), EffectAllow)
		if dec.Effect != EffectAllow {
			t.Errorf("read(%s) unexpectedly restricted: %v", target, dec.Effect)
		}
	}

	// Explicit permissions.deny is never bypassed by sandbox allow_read.
	decl.Deny = []string{"read(/secrets/public.txt)"}
	engine2, err := NewEngineForWorkspace(decl, nil, "")
	if err != nil {
		t.Fatalf("NewEngineForWorkspace with explicit deny: %v", err)
	}
	if dec := engine2.EvaluateContext(t.Context(), "read", CallInfoForPath(filepath.Join(ws, "secrets", "public.txt"), ws, home), EffectAllow); dec.Effect != EffectDeny {
		t.Fatalf("explicit permissions.deny bypassed by allow_read: %v", dec.Effect)
	}
}

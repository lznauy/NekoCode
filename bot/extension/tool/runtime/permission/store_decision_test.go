package permission

import (
	"nekocode/bot/extension/tool/runtime/core"
	"os"
	"path/filepath"
	"testing"
)

func TestStoreDecisionReportsUnreadablePolicy(t *testing.T) {
	store := NewStore(t.TempDir())
	if err := os.MkdirAll(filepath.Dir(store.Path()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.Path(), []byte("invalid JSON"), 0600); err != nil {
		t.Fatal(err)
	}
	d := store.Decide("shell", core.PermissionRequest{Capabilities: []string{core.CapProcessHost}})
	if d.Err == nil || d.Allow || d.Deny {
		t.Fatalf("corrupt policy must remain distinguishable from no match: %+v", d)
	}
}
func TestStoreDecisionDenyWinsForExactTool(t *testing.T) {
	root := t.TempDir()
	store := NewStore(root)
	req := core.PermissionRequest{Capabilities: []string{core.CapProcessHost}}
	if err := store.mutate(func(f *permissionFile) bool {
		f.Projects[root] = permissionProject{Grants: []Grant{
			{Effect: "allow", Tool: "shell", Capabilities: req.Capabilities, Workspace: root},
			{Effect: "deny", Tool: "shell", Capabilities: req.Capabilities, Workspace: root},
		}}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	d := store.Decide("shell", req)
	if d.Err != nil || !d.Deny || d.Allow {
		t.Fatalf("allow overrode deny: %+v", d)
	}
	if other := store.Decide("bg", req); other.Allow || other.Deny || other.Err != nil {
		t.Fatalf("another tool inherited the shell grant: %+v", other)
	}
}

func TestStoreDecisionMissingPolicyAndExplicitAllow(t *testing.T) {
	store := NewStore(t.TempDir())
	req := core.PermissionRequest{Scope: "project", Capabilities: []string{core.CapProcessHost}}
	if d := store.Decide("shell", req); d.Err != nil || d.Allow || d.Deny {
		t.Fatalf("missing policy must remain an unmatched request: %+v", d)
	}
	if err := store.Allow("shell", req); err != nil {
		t.Fatal(err)
	}
	if d := store.Decide("shell", req); d.Err != nil || !d.Allow || d.Deny || d.Grant.Tool != "shell" {
		t.Fatalf("exact tool grant not recognized: %+v", d)
	}
	if err := os.Remove(store.Path()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(store.Path(), 0700); err != nil {
		t.Fatal(err)
	}
	if d := store.Decide("shell", req); d.Err == nil || d.Allow || d.Deny {
		t.Fatalf("filesystem read error disappeared: %+v", d)
	}
}

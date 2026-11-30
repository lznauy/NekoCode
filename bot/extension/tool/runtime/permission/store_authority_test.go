package permission

import (
	"encoding/json"
	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/extension/tool/runtime/workspace"
	"os"
	"path/filepath"
	"testing"
)

func TestProjectCannotSupplyTrustedApprovals(t *testing.T) {
	project := t.TempDir()
	store := NewStore(project)
	legacy := filepath.Join(project, ".nekocode", "permissions.json")
	if err := os.MkdirAll(filepath.Dir(legacy), 0700); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(permissionFile{Version: permissionStoreVersion, Projects: map[string]permissionProject{project: {Grants: []Grant{{Effect: "allow", Tool: "shell", Capabilities: []string{core.CapProcessHost}, Workspace: project}}, Rules: []Rule{{Tool: "shell", Specifier: "*", Effect: EffectAllow}}, Workspaces: []WorkspaceRoot{{Path: project, Access: "read-write"}}}}})
	if err := os.WriteFile(legacy, payload, 0600); err != nil {
		t.Fatal(err)
	}
	req := core.PermissionRequest{Scope: "project", Capabilities: []string{core.CapProcessHost}}
	if store.Decide("shell", req).Allow {
		t.Fatal("trusted project-controlled capability")
	}
	rules, err := store.RememberedRules()
	if err != nil {
		t.Fatal(err)
	}
	roots, err := store.WorkspaceRoots()
	if err != nil || len(rules) != 0 || len(roots) != 0 {
		t.Fatal("trusted project-controlled rules or roots")
	}
	if err := store.Allow("shell", req); err != nil {
		t.Fatal(err)
	}
	if !NewStore(project).Decide("shell", req).Allow {
		t.Fatal("trusted grant did not survive store recreation")
	}
	after, err := os.ReadFile(legacy)
	if err != nil || string(after) != string(payload) {
		t.Fatal("legacy file was migrated or modified")
	}
	m := workspace.New(filepath.Dir(store.Path()), nil)
	if _, _, ok, err := m.CheckWrite(store.Path()); err == nil || ok {
		t.Fatal("trusted store writable through workspace")
	}
}

func TestPermissionStoreUsesOneProjectIdentityThroughDirectoryLink(t *testing.T) {
	real := t.TempDir()
	alias := filepath.Join(t.TempDir(), "linked-project")
	if err := os.Symlink(real, alias); err != nil {
		t.Skip(err)
	}
	viaLink, viaPath := NewStore(alias), NewStore(real)
	if err := viaLink.RememberRule(Rule{Tool: "shell", Specifier: "report", Effect: EffectAllow}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{real, alias} {
		engine, err := NewEngineForWorkspace(PermissionsDecl{}, NewStore(path), path)
		if err != nil {
			t.Fatal(err)
		}
		decision := engine.EvaluateContext(t.Context(), "shell", CallInfoForShell("report"), EffectAsk)
		if decision.Rule.Workspace != viaPath.root || decision.Effect != EffectAllow {
			t.Fatalf("rules via %s: %+v", path, decision)
		}
	}
	// Reject a noncanonical project declaration even if it currently resolves to this directory.
	data := permissionFile{Version: permissionStoreVersion, Projects: map[string]permissionProject{alias: {}}}
	if err := savePermissionFile(viaPath.Path(), data); err != nil {
		t.Fatal(err)
	}
	if _, err := viaPath.RememberedRules(); err == nil {
		t.Fatal("accepted a noncanonical on-disk project owner")
	}
}

func TestCheckoutRetainsParentCapabilityDenialsOnly(t *testing.T) {
	parent := NewStore(t.TempDir())
	child := parent.ForWorkspace(t.TempDir())
	sibling := parent.ForWorkspace(t.TempDir())
	req := core.PermissionRequest{Scope: "project", Capabilities: []string{core.CapNetOutbound}}
	hash := func() string {
		t.Helper()
		digest, err := child.GrantsHash()
		if err != nil {
			t.Fatal(err)
		}
		return digest
	}
	empty := hash()
	if err := parent.Allow("shell", req); err != nil {
		t.Fatal(err)
	}
	if d := child.Decide("shell", req); d.Err != nil || d.Allow || d.Deny || hash() != empty {
		t.Fatalf("parent allow changed checkout authority: %+v", d)
	}
	if err := child.Allow("shell", req); err != nil {
		t.Fatal(err)
	}
	allowed := hash()
	if d := child.Decide("shell", req); !d.Allow || d.Deny || allowed == empty {
		t.Fatalf("checkout grant missing: %+v", d)
	}
	if d := sibling.Decide("shell", req); d.Allow || d.Err != nil {
		t.Fatalf("sibling inherited an allow: %+v", d)
	}
	if err := parent.mutate(func(f *permissionFile) bool {
		p := f.Projects[parent.root]
		p.Grants[0].Effect = "deny"
		f.Projects[parent.root] = p
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if d := child.Decide("shell", req); !d.Deny || d.Allow || hash() == allowed {
		t.Fatalf("parent denial did not override local allow: %+v", d)
	}
	if err := os.WriteFile(parent.Path(), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if d := child.Decide("shell", req); d.Err == nil || d.Allow {
		t.Fatalf("checkout ignored unreadable parent restrictions: %+v", d)
	}
}

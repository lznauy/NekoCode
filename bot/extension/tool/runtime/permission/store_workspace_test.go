package permission

import (
	"fmt"
	"nekocode/bot/extension/tool/runtime/core"
	"os"
	"path/filepath"
	"testing"
)

func TestWorkspaceRootsDoNotFollowReplacedDirectory(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	approved := filepath.Join(base, "approved")
	other := filepath.Join(base, "other")
	for _, path := range []string{approved, other} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	store := NewStore(t.TempDir())
	if err := store.RememberWorkspaceRoot(WorkspaceRoot{Path: approved, Access: "read-write"}); err != nil {
		t.Fatal(err)
	}
	if roots, err := NewStore(store.root).WorkspaceRoots(); err != nil || len(roots) != 1 {
		t.Fatalf("valid grant lost: %v", roots)
	}
	if err := os.Rename(approved, approved+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, approved); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if roots, err := NewStore(store.root).WorkspaceRoots(); err != nil || len(roots) != 0 {
		t.Fatalf("replaced directory must require approval again: %v", roots)
	}
}

func TestWorkspaceDirectoryRequiresExplicitScope(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	nested := filepath.Join(dir, "build")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	store := NewStore(t.TempDir())
	p := permissionFile{Version: permissionStoreVersion, Projects: map[string]permissionProject{
		store.root: {Workspaces: []WorkspaceRoot{{Path: nested, Access: "read-write"}}},
	}}
	if err := savePermissionFile(store.Path(), p); err != nil {
		t.Fatal(err)
	}
	if roots, err := store.WorkspaceRoots(); err == nil || len(roots) != 0 {
		t.Fatalf("restored invalid workspace %+v %v", roots, err)
	}
	if err := store.RememberWorkspaceRoot(WorkspaceRoot{Path: dir, Access: "read-only"}); err == nil {
		t.Fatal("overwrote an invalid store")
	}
}

func TestRememberedFileCanBeRecreatedAfterRestart(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(base, "output")
	if err := os.Mkdir(parent, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "result.log")
	if err := os.WriteFile(path, []byte("result"), 0600); err != nil {
		t.Fatal(err)
	}
	fileOnly := true
	store := NewStore(t.TempDir())
	if err := store.RememberWorkspaceRoot(WorkspaceRoot{Path: path, Access: "read-write", FileOnly: &fileOnly}); err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		roots, err := NewStore(store.root).WorkspaceRoots()
		if err != nil {
			t.Fatal(err)
		}
		if want && len(roots) == 1 && roots[0].Path == path && roots[0].Access == "read-write" && roots[0].FileOnly != nil && *roots[0].FileOnly {
			return
		}
		if want || len(roots) != 0 {
			t.Fatalf("restore file grant: want present=%t, got %+v", want, roots)
		}
	}
	check(true)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "missing"), path); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	check(false)
	if err := os.Rename(parent, parent+".old"); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := os.Symlink(base, parent); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestDevelopmentWorkspaceGrantRequiresReapproval(t *testing.T) {
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore(project)
	path := filepath.Join(project, "report.log")
	// A development build wrote its scope only in the optional file_only field.
	data := fmt.Sprintf(`{"version":1,"projects":{%q:{"workspaces":[{"path":%q,"access":"read-only","file_only":true}]}}}`, project, path)
	if err := os.MkdirAll(filepath.Dir(store.Path()), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.Path(), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if d := store.Decide("shell", core.PermissionRequest{}); d.Err == nil || d.Allow {
		t.Fatalf("unexpected old permission-store decision: %+v", d)
	}
	if err := store.RememberWorkspaceRoot(WorkspaceRoot{Path: project, Access: "read-write"}); err == nil {
		t.Fatal("modified an unsupported permission store")
	}
	if roots, err := store.WorkspaceRoots(); err == nil || len(roots) != 0 {
		t.Fatalf("restored obsolete workspace scope: %+v", roots)
	}
	current, err := os.ReadFile(store.Path())
	if err != nil || string(current) != data {
		t.Fatal("reading old file grants rewrote the permission store", err)
	}
}

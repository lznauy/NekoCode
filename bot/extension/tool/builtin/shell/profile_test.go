package shell

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/extension/tool/runtime/sandbox"
	"nekocode/bot/extension/tool/runtime/workspace"
)

func TestPermissionPlanUsesShellSandboxSchema(t *testing.T) {
	tool := &ShellTool{}
	request := tool.PermissionPlan(map[string]any{
		"network":        true,
		"writable_roots": []any{"/cache,staging"},
	}, "/repo")
	if request == nil {
		t.Fatal("expected permission plan")
	}
	if !slices.Equal(request.Capabilities, []string{core.CapNetOutbound, core.CapFsWritePath}) {
		t.Fatalf("capabilities = %v", request.Capabilities)
	}
	if request.Details["workspace"] != "/repo" {
		t.Fatalf("details = %v", request.Details)
	}
	actual := permissionRequired("write", request.Capabilities, request.Scope, "/repo", []string{"/cache,staging"})
	if !slices.Equal(request.WritePaths, []string{"/cache,staging"}) || !slices.Equal(actual.Request.WritePaths, request.WritePaths) {
		t.Fatalf("write paths differ: planned %q, requested %q", request.WritePaths, actual.Request.WritePaths)
	}
}

func TestPermissionPlanHostIsRememberableScoped(t *testing.T) {
	// Host grants are rememberable like any other capability: jev-safe can
	// grant them automatically, so an explicit user "always allow" must be
	// offerable in the approval UI (scope "project", not "once").
	tool := &ShellTool{}
	request := tool.PermissionPlan(map[string]any{
		"sandbox_mode":   "host",
		"network":        true,
		"writable_roots": []any{"/cache"},
	}, "/repo")
	if request == nil || !slices.Equal(request.Capabilities, []string{core.CapProcessHost}) {
		t.Fatalf("request = %+v", request)
	}
	if request.Scope != "project" {
		t.Fatalf("scope = %q, want project (rememberable)", request.Scope)
	}
}

func TestApplyWorkspaceRoots(t *testing.T) {
	cwd := t.TempDir()
	extraRW := t.TempDir()
	extraRO := t.TempDir()
	manager := workspace.New(cwd, []workspace.Root{
		{Path: extraRW, Access: workspace.AccessReadWrite},
		{Path: extraRO, Access: workspace.AccessReadOnly},
		{Path: t.TempDir(), Access: workspace.AccessReadWrite, FileOnly: true},
	})

	profile := sandbox.Profile{Workspace: cwd}
	ctx := workspace.WithManager(context.Background(), manager)
	if err := applyWorkspaceRoots(ctx, &profile, cwd); err != nil {
		t.Fatal(err)
	}

	if len(profile.WritePaths) != 1 || profile.WritePaths[0] != extraRW {
		t.Fatalf("read-write root should become a WritePath, got %v", profile.WritePaths)
	}
	if len(profile.ReadPaths) != 1 || profile.ReadPaths[0] != extraRO {
		t.Fatalf("read-only root should become a ReadPath, got %v", profile.ReadPaths)
	}
}

func TestApplyWorkspaceRootsSkipsCwd(t *testing.T) {
	cwd := t.TempDir()
	manager := workspace.New(cwd, nil)

	profile := sandbox.Profile{Workspace: cwd}
	ctx := workspace.WithManager(context.Background(), manager)
	if err := applyWorkspaceRoots(ctx, &profile, cwd); err != nil {
		t.Fatal(err)
	}

	if len(profile.WritePaths) != 0 || len(profile.ReadPaths) != 0 {
		t.Fatalf("primary workspace must not be duplicated: write=%v read=%v",
			profile.WritePaths, profile.ReadPaths)
	}
}

func TestDelegatedShellUsesOwnRootAndRejectsHostExecution(t *testing.T) {
	project, outputs, extra := t.TempDir(), t.TempDir(), t.TempDir()
	own := filepath.Join(outputs, "subagents", "task")
	if err := os.MkdirAll(own, 0700); err != nil {
		t.Fatal(err)
	}
	parent := workspace.New(project, []workspace.Root{{Path: extra, Access: workspace.AccessReadWrite}, {Path: outputs, Access: workspace.AccessReadOnly}})
	worker, err := parent.Delegate("task", own, outputs)
	if err != nil {
		t.Fatal(err)
	}
	ctx := workspace.WithManager(t.Context(), worker)
	profile := sandbox.Profile{Workspace: project}
	if err := applyWorkspaceRoots(ctx, &profile, project); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(profile.ReadPaths, []string{own}) || !slices.Equal(profile.WritePaths, []string{extra}) || !slices.Equal(profile.PrivateFiles.Directories, []string{outputs}) || profile.PrivateFiles.Output != own {
		t.Fatalf("incorrect effective delegated shell profile: %+v", profile)
	}
	sh := &ShellTool{}
	_, err = sh.ExecuteWithPermission(ctx, map[string]any{"command": "true", "sandbox_mode": "host"}, core.PermissionRequest{Capabilities: []string{core.CapProcessHost}})
	if err == nil || !strings.Contains(err.Error(), "private session-file isolation") {
		t.Fatalf("delegated host authorization: %v", err)
	}
}

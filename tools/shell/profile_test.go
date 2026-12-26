package shell

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/permission"
	"nekocode/tools/sandbox"
	"nekocode/tools/workspace"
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

func TestSandboxConfigPropagatesWildcardDeniedDomainsAndReadMasks(t *testing.T) {
	decl := permission.PermissionsDecl{
		Sandbox: map[string]protocol.SandboxConfig{
			"shell(curl *)": {
				OutboundDomains: []string{"*.example.com"},
				DeniedDomains:   []string{"secret.example.com"},
				DenyRead:        []string{"~/.secrets"},
				AllowRead:       []string{"~/.ssh/known_hosts"},
				AllowGitConfig:  true,
			},
			"shell(echo *)": {
				DeniedDomains: []string{"blocked.org"},
				DenyRead:      []string{"~/.extra-secret"},
			},
		},
	}
	engine, err := permission.NewEngineForWorkspace(decl, nil, "")
	if err != nil {
		t.Fatalf("build engine: %v", err)
	}
	tool := &ShellTool{}
	tool.SetSandboxEngine(engine)

	req := tool.effectiveSandboxRequest(map[string]any{
		"command":          "curl https://api.example.com && echo done",
		"outbound_domains": []any{"api.example.com"},
	})
	if req.validationErr != nil {
		t.Fatalf("unexpected validation err: %v", req.validationErr)
	}
	if !slices.Equal(req.OutboundDomains, []string{"api.example.com"}) {
		t.Fatalf("OutboundDomains = %v, want [api.example.com]", req.OutboundDomains)
	}
	if !slices.Equal(req.DeniedDomains, []string{"blocked.org", "secret.example.com"}) {
		t.Fatalf("DeniedDomains = %v", req.DeniedDomains)
	}
	for _, want := range []string{"~/.secrets", "~/.extra-secret"} {
		if !slices.Contains(req.DenyRead, want) {
			t.Fatalf("DenyRead = %v, missing %q", req.DenyRead, want)
		}
	}

	hostReq := tool.effectiveSandboxRequest(map[string]any{
		"command":      "echo hi",
		"sandbox_mode": "host",
	})
	if hostReq.validationErr == nil || !strings.Contains(hostReq.validationErr.Error(), "denied_domains") {
		t.Fatalf("expected denied_domains + host rejection, got %v", hostReq.validationErr)
	}

	// Global shell allow_read / allow_git_config must survive more specific
	// builtin sandbox rules (e.g. builtin shell(git pull *)), and InspectOnly
	// must still honor configured deny_read restrictions.
	globalDecl := permission.PermissionsDecl{
		Sandbox: map[string]protocol.SandboxConfig{
			"shell": {
				DenyRead:       []string{".env"},
				AllowRead:      []string{"~/.ssh"},
				AllowGitConfig: true,
			},
		},
	}
	globalEngine, err := permission.NewEngineForWorkspace(globalDecl, nil, "")
	if err != nil {
		t.Fatalf("build global engine: %v", err)
	}
	globalTool := &ShellTool{}
	globalTool.SetSandboxEngine(globalEngine)
	pullReq := globalTool.effectiveSandboxRequest(map[string]any{"command": "git pull origin main"})
	if pullReq.validationErr != nil {
		t.Fatalf("git pull req err: %v", pullReq.validationErr)
	}
	if !slices.Contains(pullReq.AllowRead, "~/.ssh") || !pullReq.AllowGitConfig || !slices.Contains(pullReq.DenyRead, ".env") {
		t.Fatalf("builtin git pull rule dropped global shell settings: %+v", pullReq)
	}

	inspectTool := &ShellTool{InspectOnly: true}
	inspectTool.SetSandboxEngine(globalEngine)
	inspectReq := inspectTool.effectiveSandboxRequest(map[string]any{"command": "cat .env"})
	if inspectReq.validationErr != nil {
		t.Fatalf("inspect req err: %v", inspectReq.validationErr)
	}
	if !slices.Contains(inspectReq.DenyRead, ".env") {
		t.Fatalf("InspectOnly dropped configured deny_read: %+v", inspectReq)
	}

	// Verify PermissionPlan surfaces denied_domains and buildProfileFromRequest
	// propagates upstream_proxy.
	proxyDecl := permission.PermissionsDecl{
		Sandbox: map[string]protocol.SandboxConfig{
			"shell": {
				OutboundDomains: []string{"*.example.com"},
				DeniedDomains:   []string{"secret.example.com"},
				UpstreamProxy:   "http://proxy.corp.example:8080",
			},
		},
	}
	proxyEngine, err := permission.NewEngineForWorkspace(proxyDecl, nil, "")
	if err != nil {
		t.Fatalf("build proxy engine: %v", err)
	}
	ws := t.TempDir()
	proxyTool := &ShellTool{}
	proxyTool.SetSandboxEngine(proxyEngine)
	plan := proxyTool.PermissionPlan(map[string]any{"command": "curl https://api.example.com"}, ws)
	if plan == nil {
		t.Fatal("expected PermissionPlan for outbound_domains")
	}
	if gotDenied, ok := plan.Details["denied_domains"].([]string); !ok || !slices.Equal(gotDenied, []string{"secret.example.com"}) {
		t.Fatalf("PermissionPlan denied_domains = %#v, want [secret.example.com]", plan.Details["denied_domains"])
	}
	proxyReq := proxyTool.effectiveSandboxRequest(map[string]any{"command": "curl https://api.example.com"})
	if proxyReq.UpstreamProxy != "http://proxy.corp.example:8080" {
		t.Fatalf("UpstreamProxy = %q, want http://proxy.corp.example:8080", proxyReq.UpstreamProxy)
	}
	proxyProfile, err := buildProfileFromRequest(ws, proxyReq, []string{core.CapNetOutbound})
	if err != nil {
		t.Fatalf("buildProfileFromRequest: %v", err)
	}
	if proxyProfile.UpstreamProxy != "http://proxy.corp.example:8080" {
		t.Fatalf("sandbox.Profile.UpstreamProxy = %q", proxyProfile.UpstreamProxy)
	}
}

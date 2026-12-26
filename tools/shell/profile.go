package shell

import (
	"context"
	"fmt"
	"nekocode/tools/netpolicy"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nekocode/tools/core"
	"nekocode/tools/sandbox"
	"nekocode/tools/workspace"
)

type sandboxRequest struct {
	Mode            string
	OutboundDomains []string
	DeniedDomains   []string
	UpstreamProxy   string
	validationErr   error
	Network         bool
	WritableRoots   []string
	DenyRead        []string
	AllowRead       []string
	AllowGitConfig  bool
}

// PermissionPlan describes the capability escalation implied by the shell's
// explicit sandbox arguments before execution. The executor uses this to fold
// command and capability approval into one atomic decision.
func (t *ShellTool) PermissionPlan(args map[string]any, workspace string) *core.PermissionRequest {
	request := t.effectiveSandboxRequest(args)
	if request.validationErr != nil {
		return nil
	}
	capabilities := request.permissionCapabilities()
	if len(capabilities) == 0 {
		return nil
	}
	scope := "project"
	// Note: no CapProcessHost special case — host grants are rememberable
	// like any other capability (see tool_shell.go).
	permission := &core.PermissionRequest{
		Reason:       fmt.Sprintf("shell command requests sandbox profile: %s", strings.Join(capabilities, ", ")),
		Capabilities: capabilities,
		Scope:        scope,
		WritePaths:   append([]string(nil), request.WritableRoots...),
		Details: map[string]any{
			"workspace": workspace,
			"sandbox":   "native",
		},
	}
	if request.OutboundDomains != nil {
		permission.Details["outbound_domains"] = request.OutboundDomains
	}
	if len(request.DeniedDomains) > 0 {
		permission.Details["denied_domains"] = request.DeniedDomains
	}
	return permission
}

func (r sandboxRequest) permissionCapabilities() []string {
	switch r.Mode {
	case "host":
		return []string{core.CapProcessHost}
	}
	var caps []string
	if r.Network {
		caps = append(caps, core.CapNetOutbound)
	}
	if len(r.WritableRoots) > 0 {
		caps = append(caps, core.CapFsWritePath)
	}
	return uniqueStrings(caps)
}

func buildProfileFromRequest(workspace string, req sandboxRequest, authorizedCaps []string) (sandbox.Profile, error) {
	mode := strings.TrimSpace(req.Mode)
	if mode == "" {
		mode = "workspace-write"
	}
	profile := sandbox.Profile{
		Workspace:       workspace,
		OutboundDomains: req.OutboundDomains,
		DeniedDomains:   req.DeniedDomains,
		UpstreamProxy:   req.UpstreamProxy,
		DenyRead:        append([]string(nil), req.DenyRead...),
		AllowRead:       append([]string(nil), req.AllowRead...),
		AllowGitConfig:  req.AllowGitConfig,
	}
	switch mode {
	case "workspace-write":
		// Default mode.
	case "read-only":
		profile.Mode = sandbox.ModeReadOnly
	case "host":
		return profile, fmt.Errorf("host execution must use RunHost")
	default:
		return profile, fmt.Errorf("unsupported sandbox_mode %q (want read-only, workspace-write, or host)", mode)
	}
	if req.Network && hasCapability(authorizedCaps, core.CapNetOutbound) {
		profile.Network = true
	}
	if len(req.WritableRoots) > 0 && hasCapability(authorizedCaps, core.CapFsWritePath) {
		profile.WritePaths = append(profile.WritePaths, req.WritableRoots...)
	}
	return profile, nil
}

// applyWorkspaceRoots mounts every authorized workspace root into the sandbox
// profile: read-write roots become WritePaths, read-only roots ReadPaths.
// Without this the sandbox only exposes the process cwd, and commands touching
// an added workspace fail with "cannot access". These roots are already
// user-authorized (same semantics as the file tools), so no capability check.
func applyWorkspaceRoots(ctx context.Context, profile *sandbox.Profile, cwd string) error {
	manager, ok := workspace.FromContext(ctx)
	if !ok {
		manager = workspace.New(cwd, nil)
	}
	profile.PrivateFiles = manager.PrivateFiles()
	if profile.PrivateFiles.Output != "" {
		for i, root := range profile.WritePaths {
			canonical, err := manager.Resolve(root)
			if err != nil {
				return err
			}
			if err := profile.PrivateFiles.Check(canonical, workspace.AccessReadWrite); err != nil {
				return err
			}
			profile.WritePaths[i] = canonical
		}
	}
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = resolved
	}
	for _, root := range manager.Snapshot() {
		if root.FileOnly {
			continue
		}
		if root.Path == cwd {
			continue // already covered by profile.Workspace
		}
		if info, err := os.Stat(root.Path); err != nil || !info.IsDir() {
			continue // stale root (deleted since authorization); mounting it would fail
		}
		if !profile.Inspect && root.Access == workspace.AccessReadWrite {
			profile.WritePaths = append(profile.WritePaths, root.Path)
		} else {
			profile.ReadPaths = append(profile.ReadPaths, root.Path)
		}
	}
	return nil
}

func hasCapability(caps []string, target string) bool {
	return slices.Contains(caps, target)
}

func containsAllCapabilities(have, need []string) bool {
	for _, n := range need {
		if !hasCapability(have, n) {
			return false
		}
	}
	return true
}

func permissionRequired(reason string, caps []string, scope string, workspace string, writePaths []string) core.RequiredPermissionError {
	req := core.PermissionRequest{
		Reason:       reason,
		Capabilities: uniqueStrings(caps),
		Scope:        scope,
		WritePaths:   append([]string(nil), writePaths...),
		Details: map[string]any{
			"workspace": workspace,
			"sandbox":   "native",
		},
	}
	return core.RequiredPermissionError{Request: req}
}

func hostPermission(reason string, workspace string, writePaths []string) core.RequiredPermissionError {
	err := permissionRequired(
		fmt.Sprintf("%s; unsandboxed host execution is required", reason),
		[]string{core.CapProcessHost},
		"project",
		workspace,
		writePaths,
	)
	err.Request.Details["sandbox"] = "unavailable"
	return err
}

func uniqueStrings(values []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func (t *ShellTool) effectiveSandboxRequest(args map[string]any) sandboxRequest {
	if v, present := args["verify"]; present {
		if _, ok := v.(bool); !ok || !t.InspectOnly {
			return sandboxRequest{validationErr: fmt.Errorf("verify must be a boolean on an inspection shell")}
		}
	}
	r := sandboxRequestFromArgs(args)
	if r.validationErr != nil {
		return r
	}
	if t.InspectOnly {
		if (r.Mode != "" && r.Mode != "read-only") || r.Network || len(r.OutboundDomains) > 0 || len(r.WritableRoots) > 0 {
			return sandboxRequest{validationErr: fmt.Errorf("inspection requires an offline read-only sandbox")}
		}
		inspectReq := sandboxRequest{Mode: "read-only", OutboundDomains: []string{}}
		if profile, ok := t.sandboxProfileFor(args); ok {
			if len(profile.DenyRead) > 0 {
				inspectReq.DenyRead = uniqueStrings(profile.DenyRead)
			}
			if len(profile.AllowRead) > 0 {
				inspectReq.AllowRead = uniqueStrings(profile.AllowRead)
			}
		}
		return inspectReq
	}
	if profile, ok := t.sandboxProfileFor(args); ok {
		if profile.OutboundDomains != nil {
			r.OutboundDomains = netpolicy.Intersect(r.OutboundDomains, profile.OutboundDomains)
		}
		if len(profile.DeniedDomains) > 0 {
			r.DeniedDomains = netpolicy.Union(r.DeniedDomains, profile.DeniedDomains)
		}
		if len(profile.DenyRead) > 0 {
			r.DenyRead = uniqueStrings(append(r.DenyRead, profile.DenyRead...))
		}
		if len(profile.AllowRead) > 0 {
			r.AllowRead = uniqueStrings(append(r.AllowRead, profile.AllowRead...))
		}
		if profile.AllowGitConfig {
			r.AllowGitConfig = true
		}
		if profile.UpstreamProxy != "" {
			r.UpstreamProxy = profile.UpstreamProxy
		}
	}
	if r.OutboundDomains != nil || len(r.DeniedDomains) > 0 {
		if r.Mode == "host" {
			r.validationErr = fmt.Errorf(`outbound_domains/denied_domains cannot be used with host execution: host mode cannot enforce domain restrictions; use sandbox_mode="workspace-write" or "read-only". If unrestricted host execution is intended, remove outbound_domains and denied_domains from both the tool arguments and matching permissions.sandbox rules (an empty array still requires isolation)`)
		}
		if r.OutboundDomains != nil {
			r.Network = len(r.OutboundDomains) > 0
		}
	}
	return r
}

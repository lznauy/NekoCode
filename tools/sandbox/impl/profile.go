package impl

import (
	"errors"
	"os"

	"nekocode/tools/workspace"
)

type SandboxMode string

const (
	// ModeWorkspaceWrite is the default local-work mode: the workspace is
	// writable and network intent is controlled separately by Profile.Network.
	// Exact read visibility and isolation depend on the selected backend.
	ModeWorkspaceWrite SandboxMode = "workspace-write"

	// ModeReadOnly binds the workspace read-only. Explicit WritePaths, if any,
	// remain writable because callers must authorize them separately.
	ModeReadOnly SandboxMode = "read-only"
)

// Profile describes the sandbox environment for a command. The public
// sandbox.Profile type is a type alias pointing at this struct.
//
// A zero-value Profile (with only Workspace set) requests the strictest
// write-capable profile. The native backend provides filesystem, /tmp, and
// network isolation; reduced fallbacks may only enforce write restrictions.
type Profile struct {
	PrivateFiles workspace.PrivateFiles

	// Mode controls the filesystem access level for the workspace.
	// Empty is treated as ModeWorkspaceWrite by default.
	Mode SandboxMode
	// Inspect additionally freezes ephemeral mounts and requires native offline isolation.
	Inspect bool
	// Verify gives an inspection command its own disposable tmpfs, never a host path.
	Verify bool

	// Workspace is the primary working directory, bind-mounted read-write
	// at its host-absolute path unless ModeReadOnly is selected. Required.
	Workspace string

	// ScratchDir is actor-owned command state assigned by the shell host, not
	// a model-selected writable root. It survives commands in that actor's
	// toolbox; /tmp remains private to each sandbox. The shell host pins the
	// original directory with ScratchFile rather than authorizing this path.
	ScratchDir  string
	ScratchFile *os.File `json:"-"`
	// ScratchFD is assigned only by native launch when inheriting ScratchFile.
	ScratchFD     int
	ScratchSource string

	// Network records whether network use is authorized.
	//   false (default) = request network isolation where the backend supports it
	//   true            = native backend shares the host network namespace
	Network bool

	// Non-nil requires fail-closed domain isolation; empty denies all egress.
	OutboundDomains []string
	// DeniedDomains blocks matching domains (including wildcards like
	// "*.example.com") even when covered by OutboundDomains or Network=true.
	DeniedDomains []string
	// UpstreamProxy optionally chains the sandbox egress proxy to a host or
	// corporate upstream proxy ("http://...", "https://...", "socks5://...",
	// "socks5h://...", or "env" to read host HTTP_PROXY/HTTPS_PROXY/ALL_PROXY).
	UpstreamProxy string
	// Internal socket used only by the native supervisor.
	EgressSocket string

	// WritePaths are extra host directories bind-mounted as read-write
	// inside the sandbox, in addition to Workspace. Use cases: package
	// manager caches, authorized external project directories.
	// Paths may use ~/ prefixes; they are resolved to absolute paths.
	WritePaths []string

	// ReadPaths are extra host directories bind-mounted read-only inside
	// the sandbox, in addition to Workspace. Use case: additional workspace
	// roots the user authorized as read-only — without this the native
	// backend hides them entirely and commands fail with "cannot access".
	// Paths may use ~/ prefixes; they are resolved to absolute paths.
	ReadPaths []string

	// DenyRead lists host paths (directories or files) hidden inside the
	// sandbox via read-only tmpfs or empty read-only file overlays. Requires
	// Linux native namespaces (fail-closed; never falls back to Landlock).
	DenyRead []string

	// AllowRead carves read-only exceptions inside DenyRead paths (or excludes
	// an identical/descendant DenyRead entry).
	AllowRead []string

	// AllowGitConfig leaves .git/config writable while keeping other
	// high-risk persistence paths (.git/hooks, .vscode, .mcp.json, etc.) locked.
	AllowGitConfig bool

	// AllowProtectedWorkspaceWrites disables the default read-only lock on
	// high-risk persistence paths inside writable roots (such as .git/hooks,
	// .git/config, .vscode, .mcp.json, and shell rc files).
	AllowProtectedWorkspaceWrites bool

	// StagingRoot is an internal field used by the native backend to pass
	// the host-side mountpoint to the re-exec'd child process (via JSON).
	// Callers should not set it — it is assigned automatically.
	StagingRoot string
}

// hasEgressIsolation reports whether this profile requires the Linux native
// network-namespace supervisor + seccomp isolation.
func (p Profile) hasEgressIsolation() bool {
	return p.OutboundDomains != nil || (p.Network && len(p.DeniedDomains) > 0)
}

// needsEgressProxy reports whether the host-side HTTP/HTTPS proxy must be
// started for this profile.
func (p Profile) needsEgressProxy() bool {
	if p.OutboundDomains != nil {
		return len(p.OutboundDomains) > 0
	}
	return p.Network && len(p.DeniedDomains) > 0
}

// isOffline reports whether the profile permits no outbound networking at all
// (either default offline mode or an explicit empty OutboundDomains ceiling).
func (p Profile) isOffline() bool {
	if p.OutboundDomains != nil {
		return len(p.OutboundDomains) == 0
	}
	return !p.Network
}

var errPrivateFilesUnavailable = errors.New("delegated shell requires private session-file isolation from Linux native namespaces")
var errDenyReadUnavailable = errors.New("deny_read path hiding requires Linux native namespaces")

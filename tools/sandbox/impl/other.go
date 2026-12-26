//go:build !linux && !darwin

package impl

import (
	"context"
	"fmt"
	"time"

	"nekocode/tools/toolutil"

	tbsb "github.com/tirdyhouse/sandbox"
)

// Run (macOS/Windows): uses the github.com/tirdyhouse/sandbox backend
// (macOS sandbox-exec / Windows Low Integrity Level) for file-write protection.
//
// The returned error is an UnavailableError when the platform backend is not
// available; callers should treat it as a signal to request host-execution
// permission.
func Run(ctx context.Context, command string, profile Profile, timeout time.Duration) (string, error) {
	if err := protectAuthority(profile); err != nil {
		return "", err
	}
	if len(profile.PrivateFiles.Directories) != 0 {
		return "", errPrivateFilesUnavailable
	}
	if profile.hasEgressIsolation() {
		return "", NetworkIsolationError{Reason: "domain isolation requires Linux native namespaces"}
	}
	if len(profile.DenyRead) != 0 {
		return "", errDenyReadUnavailable
	}
	ws, err := profile.workspacePath()
	if err != nil {
		return "", err
	}
	if !tbsb.Available() {
		return "", UnavailableError{Reason: tbsb.ReasonUnavailable()}
	}

	// runTbsbBash runs command under the tirdyhouse/sandbox backend (macOS
	// sandbox-exec / Windows Low Integrity Level).
	//
	// It uses the package's public Command API, which applies the platform's
	// built-in sandbox so the command can only write to WritableDirs (workspace
	// plus allowed cache paths); everything else is read-only.
	//
	// NOTE: the public Cmd does not expose the child process handle, so per-run
	// timeout enforcement is not applied on these platforms. Long-running
	// commands rely on the caller's context cancellation. Native timeout/kill
	// is available on Linux via the namespace and Landlock backends.
	cmd := tbsb.Command("bash", "-o", "pipefail", "-c", command)
	cmd.Dir = ws
	cmd.Policy.WritableDirs = profile.writableDirs(ws)

	out, err := cmd.CombinedOutput()
	cleaned := toolutil.StripAnsi(string(out))
	cleaned = truncateCapturedOutput(cleaned)
	if err != nil {
		return "", fmt.Errorf("command failed: %v\nOutput: %s", err, cleaned)
	}
	return cleaned, nil
}

func Start(ctx context.Context, command string, profile Profile) (*Process, error) {
	if err := protectAuthority(profile); err != nil {
		return nil, err
	}
	if len(profile.PrivateFiles.Directories) != 0 {
		return nil, errPrivateFilesUnavailable
	}
	if profile.hasEgressIsolation() {
		return nil, NetworkIsolationError{Reason: "domain isolation requires Linux native namespaces"}
	}
	if len(profile.DenyRead) != 0 {
		return nil, errDenyReadUnavailable
	}
	return nil, UnavailableError{Reason: "async sandbox start is unavailable on this platform"}
}

// IsAvailable reports whether the current system has a usable sandbox backend.
func IsAvailable() bool {
	return tbsb.Available()
}

// SupportsReadHiding reports whether the current platform can enforce
// read-hiding masks (DenyRead).
func SupportsReadHiding() bool {
	return false
}

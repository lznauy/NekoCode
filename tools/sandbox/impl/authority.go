package impl

import (
	"fmt"
	"os"

	"nekocode/tools/authority"
)

// Security failures are ordinary errors, never sandbox-unavailability signals.
func protectAuthority(profile Profile) error {
	if os.Getenv("NEKOCODE_SANDBOX_HIDE_FS") != "" {
		return fmt.Errorf("NEKOCODE_SANDBOX_HIDE_FS is unsupported; unset it to use the current filesystem policy")
	}
	if profile.Verify && !profile.Inspect {
		return fmt.Errorf("verification requires offline inspection")
	}
	if profile.Inspect && (profile.Mode != ModeReadOnly || profile.Network || profile.OutboundDomains == nil || len(profile.OutboundDomains) > 0 || len(profile.WritePaths) > 0 || profile.ScratchDir != "" || profile.ScratchFile != nil) {
		return fmt.Errorf("inspection requires an offline read-only profile without scratch")
	}
	if profile.Mode != "" && profile.Mode != ModeReadOnly && profile.Mode != ModeWorkspaceWrite {
		return fmt.Errorf("unsupported sandbox mode %q", profile.Mode)
	}
	if profile.Workspace != "" && profile.Mode != ModeReadOnly {
		if err := authority.CheckWritable(profile.Workspace); err != nil {
			return err
		}
	}
	for _, path := range cleanPaths(profile.WritePaths) {
		if err := authority.CheckWritable(path); err != nil {
			return err
		}
	}
	if profile.ScratchFile != nil {
		if err := authority.CheckWritable(scratchAccessPath(profile)); err != nil {
			return err
		}
	}
	return nil
}

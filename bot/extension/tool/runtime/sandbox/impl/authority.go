package impl

import (
	"fmt"
	"os"

	"nekocode/bot/extension/tool/runtime/authority"
)

// Security failures are ordinary errors, never sandbox-unavailability signals.
func protectAuthority(profile Profile) error {
	if os.Getenv("NEKOCODE_SANDBOX_HIDE_FS") != "" {
		return fmt.Errorf("NEKOCODE_SANDBOX_HIDE_FS is unsupported; unset it to use the current filesystem policy")
	}
	if profile.Mode != "" && profile.Mode != ModeReadOnly && profile.Mode != ModeWorkspaceWrite {
		return fmt.Errorf("unsupported sandbox mode %q", profile.Mode)
	}
	if profile.Workspace != "" && profile.Mode != ModeReadOnly {
		if err := authority.CheckWritable(profile.Workspace); err != nil {
			return err
		}
	}
	paths, err := resolveWritePaths(profile.WritePaths)
	if err != nil {
		return err
	}
	for _, path := range paths {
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

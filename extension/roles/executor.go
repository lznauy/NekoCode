package roles

import (
	"context"
	"fmt"

	"nekocode/agent/mode"
)

// ExecutorID is the embedded role whose delegated tools are supplied by the host.
const ExecutorID = "builtin/executor"

func (p Profile) CheckMain() error {
	if p.RequiredRole != "" {
		return fmt.Errorf("role %s requires %s delegation and cannot start a main session", p.Name, p.RequiredRole)
	}
	return nil
}

// CheckSource validates host-captured origin, before creating or restoring a
// worker. A model argument or a saved profile cannot grant a coordinator role.
func (p Profile) CheckSource(ctx context.Context) error {
	if p.RequiredRole == "" {
		return nil
	}
	snapshot, ok := mode.FromContext(ctx)
	if !ok {
		return fmt.Errorf("profile %q requires %s origin", p.Name, p.RequiredRole)
	}
	if _, err := mode.Validate(snapshot); err != nil {
		return err
	}
	if snapshot.Role != p.RequiredRole {
		return fmt.Errorf("profile %q requires %s origin", p.Name, p.RequiredRole)
	}
	return nil
}

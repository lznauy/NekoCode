package protocol

import (
	"context"
	"errors"
)

// ErrTaskRoleChanged means the host rejected a background turn before model execution.
var ErrTaskRoleChanged = errors.New("background submission belongs to an earlier role configuration")

// RoleIdentity identifies the host-selected role and its effective configuration.
type RoleIdentity struct {
	ID       string `json:"role_id,omitempty"`
	Revision string `json:"role_revision,omitempty"`
}

// TaskRoleScope governs access to a session's delegated work. The zero scope
// is reserved for host inspection outside a model turn.
type TaskRoleScope struct {
	Role  RoleIdentity
	Mixed bool
}

func (s TaskRoleScope) Allows(owner RoleIdentity) bool {
	return s == (TaskRoleScope{}) || owner.ID != "" && s.Role == owner
}

type taskRoleKey struct{}

func WithTaskRole(ctx context.Context, scope TaskRoleScope) context.Context {
	return context.WithValue(ctx, taskRoleKey{}, scope)
}

func HasTaskRole(ctx context.Context) bool {
	_, ok := ctx.Value(taskRoleKey{}).(TaskRoleScope)
	return ok
}

func TaskRoleFromContext(ctx context.Context) TaskRoleScope {
	scope, _ := ctx.Value(taskRoleKey{}).(TaskRoleScope)
	return scope
}

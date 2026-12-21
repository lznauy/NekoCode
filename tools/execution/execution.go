package execution

import (
	"context"

	"nekocode/session/checkpoint"
	"nekocode/tools/core"
)

// ExecutionState carries mutable tool execution state that must be isolated
// per agent/sub-agent run.
type ExecutionState struct {
	records recordVersions
	// OnFileChanged is bound before the executor starts serving calls.
	OnFileChanged func(ctx context.Context, tool, path string)
	Reads         ReadEvidence
	OutputStore   *core.OutputStore
	FileCache     *FileStateCache
	Checkpoints   *checkpoint.Manager
}

type executionStateCtxKey struct{}

func NewExecutionState() *ExecutionState {
	return &ExecutionState{
		OutputStore: core.NewOutputStore(""),
		FileCache:   NewFileStateCache(),
	}
}

func WithExecutionState(ctx context.Context, state *ExecutionState) context.Context {
	if state == nil {
		return ctx
	}
	return context.WithValue(ctx, executionStateCtxKey{}, state)
}

func ExecutionStateFromContext(ctx context.Context) *ExecutionState {
	if ctx == nil {
		return nil
	}
	state, _ := ctx.Value(executionStateCtxKey{}).(*ExecutionState)
	return state
}

func FileCacheFromContext(ctx context.Context) *FileStateCache {
	if state := ExecutionStateFromContext(ctx); state != nil && state.FileCache != nil {
		return state.FileCache
	}
	return nil
}

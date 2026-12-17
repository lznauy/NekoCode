package core

import (
	"context"

	"nekocode/protocol"
	"nekocode/tools/composeconfig"
)

// Invocation holds per-call host bindings. They are never serialized with model arguments.
// A child call replaces the whole binding, including when it has no callbacks.
type Invocation struct {
	id          string
	Task        *TaskCallback
	BatchMember bool
	Batch       BatchDispatch
	Compose     *ComposeBridge
}

type invocationKey struct{}

func (call *ToolCallItem) InvocationContext(ctx context.Context) context.Context {
	hooks := call.Hooks
	hooks.id = call.ID
	return hooks.WithContext(ctx)
}

func (v Invocation) WithContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, invocationKey{}, v)
}

func InvocationFromContext(ctx context.Context) Invocation {
	v, _ := ctx.Value(invocationKey{}).(Invocation)
	return v
}

func WithToolCallID(ctx context.Context, id string) context.Context {
	return Invocation{id: id}.WithContext(ctx)
}

func ToolCallIDFromContext(ctx context.Context) string { return InvocationFromContext(ctx).id }

// TaskCallbackFn forwards delegated task tool events to the caller.
type TaskCallbackFn func(ev protocol.StepEvent)

// TaskCallback carries trusted runtime identity alongside delegated events.
type TaskCallback struct {
	ID       string
	Callback TaskCallbackFn
	Begin    func(context.Context) error
	// Finish supplies a fallback for rejected or cancelled calls and returns
	// the first terminal event, even when the worker already reported it.
	Finish func(fallbackStatus string) protocol.TaskObservation
}

// BatchItem identifies one independently verifiable deliverable.
type BatchItem struct {
	ID           string `json:"id"`
	Input        string `json:"input"`
	Output       string `json:"output,omitempty"`
	Instructions string `json:"instructions,omitempty"`
}

type BatchDispatch func(context.Context, map[string]any, []BatchItem) (ToolOutput, error)

// Composable tools opt into the program surface. Positional parameters provide
// shorthand for frequent calls. Object arguments always use the public schema.
type Composable interface{ ComposePositional() []string }

const (
	DefaultComposeCalls = composeconfig.DefaultCalls
	BulkComposeCalls    = 24
	MaxComposeCalls     = composeconfig.MaxCalls
)

type ComposeMethod struct {
	Positional []string
	Parameters []Parameter
}
type ComposeBridge struct {
	RequestContains  func(string) bool
	CanSearchResults bool
	Methods          map[string]ComposeMethod
	Dispatch         func(context.Context, []ToolCallItem) []ToolCallResult
}

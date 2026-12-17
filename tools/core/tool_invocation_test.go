package core

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestInvocationBindingsStayLocal(t *testing.T) {
	parent := ToolCallItem{ID: "outer", Hooks: Invocation{
		Task: &TaskCallback{ID: "private"}, Compose: &ComposeBridge{},
		Batch: func(context.Context, map[string]any, []BatchItem) (ToolOutput, error) { return ToolOutput{}, nil },
	}}
	data, err := json.Marshal(parent)
	if err != nil || strings.Contains(string(data), "Hooks") || strings.Contains(string(data), "private") {
		t.Fatalf("serialized hooks: %s %v", data, err)
	}
	ctx := parent.InvocationContext(t.Context())
	child := ToolCallItem{ID: "inner", Args: map[string]any{"_sub_callback": "untrusted"}}
	nested := child.InvocationContext(ctx)
	hooks := InvocationFromContext(nested)
	if hooks.Task != nil || hooks.Compose != nil || hooks.Batch != nil || ToolCallIDFromContext(nested) != "inner" {
		t.Fatal("child inherited host bindings")
	}
	if ToolCallIDFromContext(ctx) != "outer" || InvocationFromContext(ctx).Task != parent.Hooks.Task {
		t.Fatal("parent binding changed")
	}
}

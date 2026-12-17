package toolpolicy

import (
	"context"

	"nekocode/provider/types"
	"nekocode/tools/execution"
)

// ObserveReadContext binds write preconditions to the actual model request,
// not to successful tool execution or the user-visible transcript.
func ObserveReadContext(ctx context.Context, messages []types.Message) {
	deliveries := make(map[string]string)
	for _, message := range messages {
		if message.Role == "tool" && !message.IsError && message.ReadID != "" {
			deliveries[message.ReadID] = message.Content
		}
	}
	execution.FileReadsFromContext(ctx).Observe(deliveries)
}

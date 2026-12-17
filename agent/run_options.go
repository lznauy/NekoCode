package agent

import (
	"context"

	"nekocode/protocol"
)

// RunOptions binds host capabilities for this run only. They are never inherited
// by a child execution through its cancellation context.
type RunOptions struct {
	// Nil keeps the callbacks configured on the agent.
	Output      *Output
	Interaction *Interaction
	// ReviewGoal inspects the same decision as the checklist before closeout.
	ReviewGoal  func(GoalDecision) string
	OnGoalRetry func() // Only when the agent accepts an in-run correction.
	// Preservation carries the original files for this run only.
	Preservation *GoalPreservation
	Delivery     DeliveryOptions
}

// HostOptions binds only capabilities the host actually implements.
// Step stays separate so callers can annotate events before publishing.
func HostOptions(host protocol.RunHost) RunOptions {
	output := &Output{Text: host.Text, Reason: host.Reason, Phase: host.Phase}
	if resetter, ok := host.(protocol.RunTextResetter); ok {
		output.ResetText = resetter.ResetText
	}
	return RunOptions{Output: output, Interaction: &Interaction{Confirm: host.Confirm, Ask: host.Ask, Todos: host.Todos}}
}

type deliveryOptionsKey struct{}

// WithDeliveryOptions carries delivery preferences through hosts whose Run
// signature has no options argument. Explicit RunOptions fields take precedence.
func WithDeliveryOptions(ctx context.Context, options DeliveryOptions) context.Context {
	return context.WithValue(ctx, deliveryOptionsKey{}, options)
}

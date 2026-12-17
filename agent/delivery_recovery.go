package agent

import (
	"context"

	"nekocode/agent/contextmgr"
	"nekocode/protocol"
	"nekocode/provider/types"
)

const recoveryPrompt = "The previous turn ended after tool results without an answer. Follow the original request. Prior results do not prove current file state or integration."

type deliveryRecovery struct {
	format AnswerFormat
	mode   RecoveryMode
}

func (r deliveryRecovery) active() bool { return r.mode != "" }

// Recovery requires an explicit host option and an unanswered tool turn.
func resolveDelivery(ctx context.Context, before contextmgr.ManagerSnapshot, images []types.MessageImage, options DeliveryOptions) deliveryRecovery {
	defaults, _ := ctx.Value(deliveryOptionsKey{}).(DeliveryOptions)
	if options.Format == "" {
		options.Format = defaults.Format
	}
	if options.Recovery == "" {
		options.Recovery = defaults.Recovery
	}
	recovery := deliveryRecovery{format: options.Format}
	if options.Recovery != ResumeWork && options.Recovery != ReceiptOnly {
		return recovery
	}
	if len(images) != 0 || protocol.IsGoalContinuation(ctx) || protocol.CoordinationFromContext(ctx).Notification {
		return recovery
	}
	if _, ok := unansweredToolTurn(before.Messages, before.ContextRole); ok {
		recovery.mode = options.Recovery
	}
	return recovery
}

// Require complete call/result pairs in the active context. An answer,
// notification, orphaned result or compaction boundary breaks the chain.
func unansweredToolTurn(history []types.Message, role types.RoleIdentity) (int, bool) {
	n := len(history)
	if n == 0 || history[n-1].Actor.RoleIdentity != role {
		return 0, false
	}
	last := history[n-1]
	if last.Role == "user" && last.Source == types.MessageSourceHint && last.Content == interruptedMarker {
		if n < 2 || last.Actor != history[n-2].Actor {
			return 0, false
		}
		history = history[:n-1]
	}
	return contextmgr.UnansweredToolRequestIndex(history)
}

type RecoveryMode string

const (
	ResumeWork   RecoveryMode = "resume"
	ReceiptOnly  RecoveryMode = "receipt"
	FreshRequest RecoveryMode = "fresh"
)

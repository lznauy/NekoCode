package broker

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"

	"time"

	"nekocode/protocol"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/eventbus"
)

type ApprovalBroker struct {
	pendingRequests[core.ApprovalView, protocol.ConfirmReply]
}

type approvalHashInput struct {
	ToolName string                    `json:"tool_name"`
	Kind     protocol.ConfirmKind      `json:"kind"`
	ArgsHash string                    `json:"args_hash"`
	Approval *protocol.ApprovalContext `json:"approval,omitempty"`
}

func NewApprovalBroker(eventBus *eventbus.EventBus, source core.SourceRef, runID func() core.RunID) *ApprovalBroker {
	return &ApprovalBroker{pendingRequests[core.ApprovalView, protocol.ConfirmReply]{
		eventBus: eventBus, source: source, runID: runID, kind: "approval",
		requested: core.EventApprovalRequested, resolved: core.EventApprovalResolved,
		rejected: protocol.ConfirmReply{Cancelled: true}, complete: completeApproval,
	}}
}

func (b *ApprovalBroker) Request(req protocol.ConfirmRequest) protocol.ConfirmReply {
	wait := b.Register(req)
	if wait == nil {
		return protocol.ConfirmReply{Cancelled: true}
	}
	return wait()
}

// Register publishes an approval and returns its blocking wait function.
func (b *ApprovalBroker) Register(req protocol.ConfirmRequest) func() protocol.ConfirmReply {
	return b.RegisterForRun(b.currentRunID(), req)
}

func (b *ApprovalBroker) RegisterForRun(runID core.RunID, req protocol.ConfirmRequest) func() protocol.ConfirmReply {
	return b.RegisterScoped(runID, runID, "", "", req)
}

// RegisterScoped separates cancellation ownership from the public event run ID.
func (b *ApprovalBroker) RegisterScoped(ownerID, runID core.RunID, sessionID, attemptID string, req protocol.ConfirmRequest) func() protocol.ConfirmReply {
	select {
	case <-req.Done:
		return nil
	default:
	}
	id := newRequestID("apr_")
	now := time.Now()
	argsHash := stableHash(protocol.ToolInputArgs(req.Args))
	view := core.ApprovalView{
		SessionID: sessionID, AttemptID: attemptID,
		ID:           id,
		ToolName:     req.ToolName,
		CallID:       req.CallID,
		SubAgentID:   req.SubAgentID,
		Args:         core.CloneMap(protocol.ApprovalArgs(req.Args)),
		ArgsHash:     argsHash,
		ToolCallHash: stableHash(approvalHashInput{ToolName: req.ToolName, Kind: req.Kind, ArgsHash: argsHash, Approval: req.Approval}),
		Kind:         string(req.Kind),
		Status:       core.ApprovalPending,
		CreatedAt:    now,
		Source:       b.source,
		Approval:     req.Approval.Clone(),
	}
	return b.register(id, ownerID, runID, sessionID, req.Done, view)
}

func (b *ApprovalBroker) Decide(id string, decision core.ApprovalDecision) error {
	return b.resolve(id, decision.ConfirmReply())
}

func completeApproval(view *core.ApprovalView, reply protocol.ConfirmReply) error {
	if !reply.Cancelled && !slices.ContainsFunc(view.Approval.DecisionOptions(), func(option protocol.ApprovalOption) bool {
		return option.Allowed == reply.Allowed && option.Remember == reply.Remember
	}) {
		return fmt.Errorf("runtime: approval %s does not offer that decision", view.ID)
	}
	resolvedAt := time.Now()
	view.ResolvedAt = &resolvedAt
	if reply.Cancelled {
		view.Status = core.ApprovalExpired
	} else if reply.Allowed {
		view.Status = core.ApprovalApproved
	} else {
		view.Status = core.ApprovalRejected
	}
	return nil
}

func stableHash(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

package broker

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"nekocode/protocol"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/eventbus"
)

type ApprovalBroker struct {
	mu       sync.Mutex
	nextID   uint64
	pending  map[string]*approvalRecord
	eventBus *eventbus.EventBus
	source   core.SourceRef
	runID    func() core.RunID
	closed   bool
}

type approvalRecord struct {
	ownerID            core.RunID
	done               <-chan struct{}
	view               core.ApprovalView
	reply              chan protocol.ConfirmReply
	runID              core.RunID
	requestedPublished bool
	resolvedReply      protocol.ConfirmReply
}

type approvalHashInput struct {
	ToolName string                    `json:"tool_name"`
	Kind     protocol.ConfirmKind      `json:"kind"`
	ArgsHash string                    `json:"args_hash"`
	Approval *protocol.ApprovalContext `json:"approval,omitempty"`
}

func NewApprovalBroker(eventBus *eventbus.EventBus, source core.SourceRef, runID func() core.RunID) *ApprovalBroker {
	return &ApprovalBroker{
		pending:  make(map[string]*approvalRecord),
		eventBus: eventBus,
		source:   source,
		runID:    runID,
	}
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
	id := fmt.Sprintf("apr_%d", atomic.AddUint64(&b.nextID, 1))
	now := time.Now()
	argsHash := stableHash(protocol.ToolInputArgs(req.Args))
	rec := &approvalRecord{
		ownerID: ownerID,
		done:    req.Done,
		reply:   make(chan protocol.ConfirmReply, 1),
		runID:   runID,
		view: core.ApprovalView{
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
		},
	}

	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.pending[id] = rec
	viewCopy := rec.view.Clone()
	b.mu.Unlock()

	b.eventBus.Publish(rec.event(core.EventApprovalRequested, viewCopy))
	// Resolutions during requested callbacks are published after every requested
	// observer returns. Only one side owns terminal publication and the reply.
	b.mu.Lock()
	rec.requestedPublished = true
	resolved := rec.view.Status != core.ApprovalPending
	b.mu.Unlock()
	if resolved {
		b.publishResolved([]*approvalRecord{rec})
	}

	return func() protocol.ConfirmReply {
		var reply protocol.ConfirmReply
		select {
		case reply = <-rec.reply:
		case <-rec.done:
			// A simultaneous human decision may already own the terminal event.
			_ = b.Decide(id, core.ApprovalDecision{Cancelled: true})
			reply = <-rec.reply
		}
		return reply
	}
}

func (b *ApprovalBroker) Decide(id string, decision core.ApprovalDecision) error {
	b.mu.Lock()
	rec, ok := b.pending[id]
	if !ok {
		b.mu.Unlock()
		return fmt.Errorf("runtime: approval %s not pending", id)
	}
	if rec.view.Status != core.ApprovalPending {
		b.mu.Unlock()
		return fmt.Errorf("runtime: approval %s already resolved", id)
	}
	reply := decision.ConfirmReply()
	var decisionErr error
	select {
	case <-rec.done:
		decisionErr = fmt.Errorf("runtime: approval %s expired", id)
		reply = protocol.ConfirmReply{Cancelled: true}
	default:
	}
	if !reply.Cancelled && !slices.ContainsFunc(rec.view.Approval.DecisionOptions(), func(option protocol.ApprovalOption) bool {
		return option.Allowed == reply.Allowed && option.Remember == reply.Remember
	}) {
		b.mu.Unlock()
		return fmt.Errorf("runtime: approval %s does not offer that decision", id)
	}
	resolvedAt := time.Now()
	rec.view.ResolvedAt = &resolvedAt
	if reply.Cancelled {
		rec.view.Status = core.ApprovalExpired
	} else if reply.Allowed {
		rec.view.Status = core.ApprovalApproved
	} else {
		rec.view.Status = core.ApprovalRejected
	}
	delete(b.pending, id)
	rec.resolvedReply = reply
	publishResolved := rec.requestedPublished
	b.mu.Unlock()

	if publishResolved {
		b.publishResolved([]*approvalRecord{rec})
	}
	return decisionErr
}

func (b *ApprovalBroker) Pending() []core.ApprovalView {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]core.ApprovalView, 0, len(b.pending))
	for _, rec := range b.pending {
		out = append(out, rec.view.Clone())
	}
	return out
}

func (b *ApprovalBroker) RejectAll() {
	b.rejectAll(false, "")
}

func (b *ApprovalBroker) Close() {
	b.rejectAll(true, "")
}

func (b *ApprovalBroker) rejectAll(closeBroker bool, onlyRun core.RunID) {
	b.mu.Lock()
	if closeBroker {
		b.closed = true
	}
	var publishedRecords []*approvalRecord
	for id, rec := range b.pending {
		if onlyRun != "" && rec.ownerID != onlyRun {
			continue
		}
		resolvedAt := time.Now()
		rec.view.ResolvedAt = &resolvedAt
		rec.view.Status = core.ApprovalExpired
		rec.resolvedReply = protocol.ConfirmReply{Cancelled: true}
		if rec.requestedPublished {
			publishedRecords = append(publishedRecords, rec)
		}
		delete(b.pending, id)
	}
	b.mu.Unlock()

	b.publishResolved(publishedRecords)
}

// Commit every terminal projection before releasing any worker, then allow
// ordinary observers to reenter the broker and consume the committed replies.
func (b *ApprovalBroker) publishResolved(records []*approvalRecord) {
	events := make([]core.Event, 0, len(records))
	for _, rec := range records {
		events = append(events, rec.event(core.EventApprovalResolved, rec.view.Clone()))
	}
	b.eventBus.PublishCommitted(events, func() {
		for _, rec := range records {
			rec.reply <- rec.resolvedReply
		}
	})
}

func (rec *approvalRecord) event(kind core.EventType, view core.ApprovalView) core.Event {
	event := core.Event{RunID: rec.runID, SessionID: view.SessionID, Type: kind, Source: view.Source, Payload: view}
	if rec.ownerID != rec.runID {
		event.RecordingRunID = &rec.ownerID
	}
	return event
}

func (b *ApprovalBroker) currentRunID() core.RunID {
	if b.runID == nil {
		return ""
	}
	return b.runID()
}

func stableHash(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// RejectRun leaves other executions and background interactions untouched.
func (b *ApprovalBroker) RejectRun(runID core.RunID) {
	if runID != "" {
		b.rejectAll(false, runID)
	}
}

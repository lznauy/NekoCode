package a2aapi

import (
	"context"
	"errors"
	"iter"
	"strings"
	"sync"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"

	controlruntime "nekocode/runtime"
)

// Runtime is the transport-neutral subset used by the A2A adapter.
type Runtime interface {
	StartRunInSession(context.Context, string, controlruntime.Input) (controlruntime.RunID, string, error)
	CancelRun(context.Context, controlruntime.RunID) error
	DecideApproval(context.Context, string, controlruntime.ApprovalDecision) error
	AnswerQuestion(context.Context, string, controlruntime.QuestionReply) error
	ReplayEvents(context.Context, controlruntime.EventFilter) (<-chan controlruntime.Event, error)
	WaitRun(context.Context, controlruntime.RunID) error
	DeleteInactiveSession(string) error
	CurrentSessionID() string
}

type pendingKind string

const (
	pendingApproval      pendingKind = "approval"
	pendingQuestion      pendingKind = "question"
	maxContexts                      = 64
	maxMessagePartBytes              = 1 << 20
	maxProtocolIDBytes               = 256
	maxContextTurns                  = 128
	maxContextInputBytes             = 1 << 20
)

type pendingInteraction struct {
	kind      pendingKind
	id        string
	questions int
	message   *a2a.Message
}

type taskBinding struct {
	mu               sync.Mutex
	monitorCancel    context.CancelFunc
	monitorDone      chan struct{}
	foreground       int
	monitorPauses    int
	runID            controlruntime.RunID
	after            uint64
	artifactID       a2a.ArtifactID
	artifactText     strings.Builder
	confirmedText    string
	pending          []*pendingInteraction
	terminal         bool
	contextID        string
	contextHeld      bool
	evictedSessionID string
}

type contextBinding struct {
	sessionID  string
	lastUsed   uint64
	active     int
	turns      int
	inputBytes int
}

type contextReservation struct {
	contextID        string
	sessionID        string
	inputBytes       int
	previousLastUsed uint64
	reused           bool
	evictedID        string
	evicted          *contextBinding
}

type executor struct {
	rt    Runtime
	store taskstore.Store

	startMu               sync.Mutex
	mu                    sync.Mutex
	tasks                 map[a2a.TaskID]*taskBinding
	contexts              map[string]*contextBinding
	pendingSessionDeletes map[string]struct{}
	contextClock          uint64
}

func newExecutor(rt Runtime) *executor {
	return &executor{
		rt:                    rt,
		tasks:                 make(map[a2a.TaskID]*taskBinding),
		contexts:              make(map[string]*contextBinding),
		pendingSessionDeletes: make(map[string]struct{}),
	}
}

func (e *executor) Execute(ctx context.Context, execCtx *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		if err := validateProtocolIDs(execCtx); err != nil {
			yield(nil, err)
			return
		}
		text, err := messageText(execCtx.Message)
		if err != nil {
			yield(nil, err)
			return
		}

		binding := e.binding(execCtx.TaskID)
		binding.mu.Lock()
		if handoff, _ := ctx.Value(monitorHandoffKey{}).(*monitorHandoff); handoff == nil {
			binding.foreground++
		}
		binding.mu.Unlock()
		e.stopMonitor(binding)
		if execCtx.StoredTask != nil && e.store != nil {
			stored, err := e.store.Get(ctx, execCtx.TaskID)
			if err != nil {
				yield(nil, err)
				return
			}
			if stored.Task.Status.State.Terminal() {
				yield(a2a.NewStatusUpdateEvent(execCtx, stored.Task.Status.State, stored.Task.Status.Message), nil)
				e.deleteBinding(execCtx.TaskID, binding)
				return
			}
		}
		if execCtx.StoredTask == nil {
			if text == "" {
				e.deleteBinding(execCtx.TaskID, binding)
				yield(nil, a2a.NewError(a2a.ErrInvalidParams, "a new task requires text input"))
				return
			}
			if !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
				e.deleteBinding(execCtx.TaskID, binding)
				return
			}
		}

		binding.mu.Lock()
		pending := binding.firstInteraction()
		runID := binding.runID
		binding.mu.Unlock()
		if pending != nil {
			if err := e.resolvePending(ctx, pending, execCtx.Message, text); err != nil {
				yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateInputRequired, pendingReplyMessage(execCtx, pending, err.Error())), nil)
				return
			}
			binding.mu.Lock()
			binding.removeInteraction(pending.id)
			next := binding.firstInteraction()
			binding.mu.Unlock()
			if next != nil {
				if !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateInputRequired, next.message), nil) {
					e.abandonRun(execCtx.TaskID, binding)
				}
				return
			}
		} else if runID == "" {
			if execCtx.StoredTask != nil {
				e.deleteBinding(execCtx.TaskID, binding)
				yield(nil, a2a.NewError(a2a.ErrTaskNotFound, "NekoCode run for task was not found"))
				return
			}
			if err := e.startRun(ctx, execCtx, binding, text); err != nil {
				message := err.Error()
				var failure *controlruntime.ProtocolError
				if errors.As(err, &failure) && failure.Operation == controlruntime.OpScopedSessionNavigation {
					message += ". Start a new A2A context with a new contextId."
				}
				yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateFailed, statusMessage(execCtx, message, nil)), nil)
				e.deleteBinding(execCtx.TaskID, binding)
				return
			}
		}
		if !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, nil), nil) {
			e.abandonRun(execCtx.TaskID, binding)
			return
		}
		e.streamRun(ctx, execCtx, binding, yield, false)
	}
}

// A reservation belongs to the binding only after the runtime accepts it.
// Before that point a failed start rolls back all counters and any eviction.
func (e *executor) startRun(ctx context.Context, execCtx *a2asrv.ExecutorContext, binding *taskBinding, text string) error {
	e.startMu.Lock()
	e.retrySessionDeletes()
	reservation, err := e.reserveContext(execCtx.ContextID, e.rt.CurrentSessionID(), len(text))
	if err != nil {
		e.startMu.Unlock()
		return err
	}
	// The run outlives both returnImmediately and INPUT_REQUIRED responses.
	runID, sessionID, err := e.rt.StartRunInSession(context.WithoutCancel(ctx), reservation.sessionID, controlruntime.Input{
		Source: controlruntime.SourceRef{Kind: "a2a", ID: string(execCtx.TaskID)},
		Sender: controlruntime.SenderRef{ID: execCtx.Message.ID, Display: senderName(execCtx)},
		Text:   text,
	})
	if err != nil {
		e.rollbackContextReservation(reservation)
		e.startMu.Unlock()
		if reservation.sessionID == "" && sessionID != "" {
			e.deleteOrQueueSession(sessionID)
		}
		return err
	}
	e.rememberSession(execCtx.ContextID, sessionID)
	binding.mu.Lock()
	binding.runID = runID
	binding.contextID, binding.contextHeld = execCtx.ContextID, true
	if reservation.evicted != nil {
		binding.evictedSessionID = reservation.evicted.sessionID
	}
	binding.mu.Unlock()
	e.startMu.Unlock()
	return nil
}

func (e *executor) Cancel(ctx context.Context, execCtx *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		binding := e.lookup(execCtx.TaskID)
		if binding == nil {
			yield(nil, a2a.NewError(a2a.ErrTaskNotFound, "NekoCode run for task was not found"))
			return
		}
		e.stopMonitor(binding)
		binding.mu.Lock()
		runID, terminal := binding.runID, binding.terminal
		binding.mu.Unlock()
		if runID == "" {
			yield(nil, a2a.NewError(a2a.ErrTaskNotFound, "NekoCode run for task was not found"))
			return
		}
		if terminal {
			yield(nil, a2a.NewError(a2a.ErrTaskNotCancelable, "NekoCode run has already finished"))
			return
		}
		if rt, ok := e.rt.(interface {
			CancelRunWithResult(context.Context, controlruntime.RunID) (controlruntime.RunCancellation, error)
		}); ok {
			result, err := rt.CancelRunWithResult(ctx, runID)
			if err != nil {
				yield(nil, err)
				return
			}
			switch result.State {
			case controlruntime.CancellationTerminal:
				// The foreground reader or the monitor resumed by the request
				// interceptor still owns the terminal event and its artifacts.
				yield(nil, a2a.NewError(a2a.ErrTaskNotCancelable, "NekoCode run has already finished"))
				return
			case controlruntime.CancellationAbsent:
				yield(nil, a2a.NewError(a2a.ErrTaskNotFound, "NekoCode run for task was not found"))
				return
			}
		} else if err := e.rt.CancelRun(ctx, runID); err != nil {
			yield(nil, err)
			return
		}
		binding.mu.Lock()
		binding.terminal = true
		binding.mu.Unlock()
		_ = e.rt.WaitRun(context.WithoutCancel(ctx), runID)
		yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCanceled, nil), nil)
		e.deleteBinding(execCtx.TaskID, binding)
	}
}

func (e *executor) streamRun(ctx context.Context, execCtx *a2asrv.ExecutorContext, binding *taskBinding, yield func(a2a.Event, error) bool, monitoring bool) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	binding.mu.Lock()
	runID, after := binding.runID, binding.after
	binding.mu.Unlock()
	events, err := e.rt.ReplayEvents(ctx, controlruntime.EventFilter{Reliable: true, RunID: runID, After: after})
	if err == nil && events == nil {
		err = errors.New("NekoCode event stream unavailable")
	}
	for err == nil {
		var event controlruntime.Event
		select {
		case <-ctx.Done():
			err = ctx.Err()
			continue
		case ev, open := <-events:
			if !open {
				err = errors.New("NekoCode event stream closed unexpectedly")
				continue
			}
			event = ev
		}
		update, accepted := binding.project(execCtx, event)
		if !accepted {
			continue
		}
		if update != nil && !yield(update, nil) {
			e.abandonRun(execCtx.TaskID, binding)
			return
		}
		if event.IsRunTerminal() {
			e.finishTask(ctx, execCtx, binding, event, yield)
			return
		}
		// Foreground requests hand off when the client must answer. A monitor
		// keeps following all outstanding requests until the next handoff.
		if status, ok := update.(*a2a.TaskStatusUpdateEvent); !monitoring && ok && status.Status.State == a2a.TaskStateInputRequired {
			return
		}
	}
	if monitoring && ctx.Err() != nil {
		return
	}
	if ctx.Err() == nil {
		yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateFailed, statusMessage(execCtx, err.Error(), nil)), nil)
	}
	e.abandonRun(execCtx.TaskID, binding)
}

// Advance the replay cursor and update the visible artifact or pending prompt
// together. Never hold the binding lock while yielding to a client or store.
func (b *taskBinding) project(execCtx *a2asrv.ExecutorContext, event controlruntime.Event) (a2a.Event, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	// Replay batches can overlap across a handoff. Zero is unsequenced.
	if event.Sequence != 0 {
		if event.Sequence <= b.after {
			return nil, false
		}
		b.after = event.Sequence
	}
	switch event.Type {
	case controlruntime.EventAssistantDelta:
		if delta := deltaText(event.Payload); delta != "" {
			return b.artifact(execCtx, delta, true), true
		}
	case controlruntime.EventAssistantMessage:
		b.confirmedText = messageContent(event.Payload)
		return b.artifact(execCtx, b.confirmedText, false), true
	case controlruntime.EventAssistantReset:
		return b.artifact(execCtx, b.confirmedText, false), true
	case controlruntime.EventRunDone, controlruntime.EventRunFailed:
		// A failed run with no partial answer keeps its last visible output.
		if result, ok := event.Payload.(controlruntime.RunResult); ok && (event.Type == controlruntime.EventRunDone || result.Output != "") {
			return b.artifact(execCtx, result.Output, false), true
		}
	case controlruntime.EventSystemMessage:
		if text := messageContent(event.Payload); text != "" {
			return systemArtifact(execCtx, text), true
		}
	case controlruntime.EventApprovalRequested, controlruntime.EventQuestionRequested, controlruntime.EventApprovalResolved, controlruntime.EventQuestionResolved:
		return b.interactionUpdate(execCtx, event), true
	}
	return nil, true
}

func systemArtifact(execCtx *a2asrv.ExecutorContext, text string) *a2a.TaskArtifactUpdateEvent {
	event := a2a.NewArtifactEvent(execCtx, a2a.NewTextPart(text))
	event.Artifact.Name = "system"
	return event
}

func (e *executor) abandonRun(taskID a2a.TaskID, binding *taskBinding) {
	binding.mu.Lock()
	if binding.terminal || binding.runID == "" {
		binding.mu.Unlock()
		return
	}
	binding.terminal = true
	runID := binding.runID
	binding.mu.Unlock()
	go func() {
		_ = e.rt.CancelRun(context.Background(), runID)
		_ = e.rt.WaitRun(context.Background(), runID)
		e.deleteBinding(taskID, binding)
	}()
}

// Caller holds b.mu. Deltas append to a single result; canonical text
// replaces it only when the displayed value actually changed.
func (b *taskBinding) artifact(execCtx *a2asrv.ExecutorContext, text string, appendText bool) a2a.Event {
	if !appendText {
		if b.artifactText.String() == text {
			return nil
		}
		b.artifactText.Reset()
	}
	b.artifactText.WriteString(text)
	part := a2a.NewTextPart(text)
	if b.artifactID == "" {
		event := a2a.NewArtifactEvent(execCtx, part)
		b.artifactID = event.Artifact.ID
		event.Artifact.Name = "result"
		return event
	}
	event := a2a.NewArtifactUpdateEvent(execCtx, b.artifactID, part)
	if !appendText {
		event.Append = false
		event.Artifact.Name = "result"
	}
	return event
}

// Finalize only after cleanup. Its system messages are emitted after RunDone,
// so read the bounded history behind the WaitRun barrier before publishing the
// A2A terminal status. Custom runtimes may omit the optional history reader.
func (e *executor) finishTask(ctx context.Context, execCtx *a2asrv.ExecutorContext, binding *taskBinding, terminal controlruntime.Event, yield func(a2a.Event, error) bool) {
	state, detail := a2a.TaskStateCompleted, ""
	switch terminal.Type {
	case controlruntime.EventRunFailed:
		state, detail = a2a.TaskStateFailed, runError(terminal.Payload)
	case controlruntime.EventRunCancelled:
		state = a2a.TaskStateCanceled
	}
	binding.mu.Lock()
	runID := binding.runID
	binding.mu.Unlock()
	if err := e.rt.WaitRun(context.WithoutCancel(ctx), runID); err != nil {
		state = a2a.TaskStateFailed
		detail = err.Error()
	}
	binding.mu.Lock()
	binding.terminal = true
	binding.mu.Unlock()
	defer e.deleteBinding(execCtx.TaskID, binding)
	if history, ok := e.rt.(interface {
		EventHistory(controlruntime.EventFilter) []controlruntime.Event
	}); ok {
		for _, event := range history.EventHistory(controlruntime.EventFilter{RunID: runID, After: terminal.Sequence, Types: []controlruntime.EventType{controlruntime.EventSystemMessage}}) {
			text := messageContent(event.Payload)
			if text == "" {
				continue
			}
			if !yield(systemArtifact(execCtx, text), nil) {
				return
			}
			if detail != "" {
				detail += "\n"
			}
			detail += text
		}
	}
	var message *a2a.Message
	if detail != "" {
		message = statusMessage(execCtx, detail, nil)
	}
	yield(a2a.NewStatusUpdateEvent(execCtx, state, message), nil)
}

func (e *executor) resolvePending(ctx context.Context, pending *pendingInteraction, message *a2a.Message, text string) error {
	if err := validateInteractionReply(message, pending.id); err != nil {
		return err
	}
	switch pending.kind {
	case pendingApproval:
		allowed, err := approvalDecision(message, text)
		if err != nil {
			return err
		}
		return e.rt.DecideApproval(ctx, pending.id, controlruntime.ApprovalDecision{Allowed: allowed})
	case pendingQuestion:
		reply, err := questionReply(message, text, pending.questions)
		if err != nil {
			return err
		}
		return e.rt.AnswerQuestion(ctx, pending.id, reply)
	default:
		return errors.New("unknown pending interaction")
	}
}

func (e *executor) binding(taskID a2a.TaskID) *taskBinding {
	e.mu.Lock()
	defer e.mu.Unlock()
	binding := e.tasks[taskID]
	if binding == nil {
		binding = &taskBinding{}
		e.tasks[taskID] = binding
	}
	return binding
}

func (e *executor) lookup(taskID a2a.TaskID) *taskBinding {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.tasks[taskID]
}

var _ a2asrv.AgentExecutor = (*executor)(nil)

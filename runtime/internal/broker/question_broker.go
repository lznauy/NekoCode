package broker

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"nekocode/protocol"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/eventbus"
)

type QuestionBroker struct {
	mu       sync.Mutex
	nextID   uint64
	pending  map[string]*questionRecord
	eventBus *eventbus.EventBus
	source   core.SourceRef
	runID    func() core.RunID
	closed   bool
}

type questionRecord struct {
	ownerID            core.RunID
	done               <-chan struct{}
	view               core.QuestionView
	reply              chan protocol.QuestionReply
	runID              core.RunID
	requestedPublished bool
	resolvedReply      protocol.QuestionReply
}

func NewQuestionBroker(eventBus *eventbus.EventBus, source core.SourceRef, runID func() core.RunID) *QuestionBroker {
	return &QuestionBroker{
		pending:  make(map[string]*questionRecord),
		eventBus: eventBus,
		source:   source,
		runID:    runID,
	}
}

func (b *QuestionBroker) Request(req protocol.QuestionRequest) protocol.QuestionReply {
	wait := b.Register(req)
	if wait == nil {
		return protocol.QuestionReply{Rejected: true}
	}
	return wait()
}

// Register publishes a question and returns its blocking wait function.
func (b *QuestionBroker) Register(req protocol.QuestionRequest) func() protocol.QuestionReply {
	return b.RegisterForRun(b.currentRunID(), req)
}

func (b *QuestionBroker) RegisterForRun(runID core.RunID, req protocol.QuestionRequest) func() protocol.QuestionReply {
	return b.RegisterScoped(runID, runID, "", "", req)
}

// RegisterScoped separates cancellation ownership from the public event run ID.
func (b *QuestionBroker) RegisterScoped(ownerID, runID core.RunID, sessionID, attemptID string, req protocol.QuestionRequest) func() protocol.QuestionReply {
	select {
	case <-req.Done:
		return nil
	default:
	}
	id := fmt.Sprintf("q_%d", atomic.AddUint64(&b.nextID, 1))
	rec := &questionRecord{
		ownerID: ownerID,
		done:    req.Done,
		reply:   make(chan protocol.QuestionReply, 1),
		runID:   runID,
		view: core.QuestionView{
			SessionID: sessionID, AttemptID: attemptID,
			ID:         id,
			SubAgentID: req.SubAgentID,
			Questions:  core.CloneQuestions(req.Questions),
			Status:     core.QuestionPending,
			CreatedAt:  time.Now(),
			Source:     b.source,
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

	b.eventBus.Publish(rec.event(core.EventQuestionRequested, viewCopy))
	// Resolutions during requested callbacks are published after every requested
	// observer returns. Only one side owns terminal publication and the reply.
	b.mu.Lock()
	rec.requestedPublished = true
	resolved := rec.view.Status != core.QuestionPending
	b.mu.Unlock()
	if resolved {
		b.publishResolved([]*questionRecord{rec})
	}

	return func() protocol.QuestionReply {
		select {
		case reply := <-rec.reply:
			return reply
		case <-rec.done:
			_ = b.Answer(id, protocol.QuestionReply{Rejected: true})
			return <-rec.reply
		}
	}
}

func (b *QuestionBroker) Answer(id string, reply protocol.QuestionReply) error {
	b.mu.Lock()
	rec, ok := b.pending[id]
	if !ok {
		b.mu.Unlock()
		return fmt.Errorf("runtime: question %s not pending", id)
	}
	if rec.view.Status != core.QuestionPending {
		b.mu.Unlock()
		return fmt.Errorf("runtime: question %s already resolved", id)
	}
	var decisionErr error
	select {
	case <-rec.done:
		decisionErr = fmt.Errorf("runtime: question %s expired", id)
		reply = protocol.QuestionReply{Rejected: true}
	default:
		if !reply.Rejected {
			if err := reply.ValidateAnswers(rec.view.Questions); err != nil {
				b.mu.Unlock()
				return err
			}
		}
	}
	resolvedAt := time.Now()
	rec.view.ResolvedAt = &resolvedAt
	if reply.Rejected {
		rec.view.Status = core.QuestionRejected
	} else {
		rec.view.Status = core.QuestionAnswered
	}
	delete(b.pending, id)
	rec.resolvedReply = cloneQuestionReply(reply)
	publishResolved := rec.requestedPublished
	b.mu.Unlock()

	if publishResolved {
		b.publishResolved([]*questionRecord{rec})
	}
	return decisionErr
}

func (b *QuestionBroker) Pending() []core.QuestionView {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]core.QuestionView, 0, len(b.pending))
	for _, rec := range b.pending {
		out = append(out, rec.view.Clone())
	}
	return out
}

func (b *QuestionBroker) RejectAll() {
	b.rejectAll(false, "")
}

func (b *QuestionBroker) Close() {
	b.rejectAll(true, "")
}

func (b *QuestionBroker) rejectAll(closeBroker bool, onlyRun core.RunID) {
	b.mu.Lock()
	if closeBroker {
		b.closed = true
	}
	var publishedRecords []*questionRecord
	for id, rec := range b.pending {
		if onlyRun != "" && rec.ownerID != onlyRun {
			continue
		}
		resolvedAt := time.Now()
		rec.view.ResolvedAt = &resolvedAt
		rec.view.Status = core.QuestionRejected
		rec.resolvedReply = protocol.QuestionReply{Rejected: true}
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
func (b *QuestionBroker) publishResolved(records []*questionRecord) {
	events := make([]core.Event, 0, len(records))
	for _, rec := range records {
		events = append(events, rec.event(core.EventQuestionResolved, rec.view.Clone()))
	}
	b.eventBus.PublishCommitted(events, func() {
		for _, rec := range records {
			rec.reply <- rec.resolvedReply
		}
	})
}

func (rec *questionRecord) event(kind core.EventType, view core.QuestionView) core.Event {
	event := core.Event{RunID: rec.runID, SessionID: view.SessionID, Type: kind, Source: view.Source, Payload: view}
	if rec.ownerID != rec.runID {
		event.RecordingRunID = &rec.ownerID
	}
	return event
}

func (b *QuestionBroker) currentRunID() core.RunID {
	if b.runID == nil {
		return ""
	}
	return b.runID()
}

func cloneQuestionReply(reply protocol.QuestionReply) protocol.QuestionReply {
	reply.Answers = append([][]string(nil), reply.Answers...)
	for i := range reply.Answers {
		reply.Answers[i] = append([]string(nil), reply.Answers[i]...)
	}
	return reply
}

// RejectRun leaves other executions and background interactions untouched.
func (b *QuestionBroker) RejectRun(runID core.RunID) {
	if runID != "" {
		b.rejectAll(false, runID)
	}
}

package broker

import (
	"time"

	"nekocode/protocol"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/eventbus"
)

type QuestionBroker struct {
	pendingRequests[core.QuestionView, protocol.QuestionReply]
}

func NewQuestionBroker(eventBus *eventbus.EventBus, source core.SourceRef, runID func() core.RunID) *QuestionBroker {
	return &QuestionBroker{pendingRequests[core.QuestionView, protocol.QuestionReply]{
		eventBus: eventBus, source: source, runID: runID, kind: "question",
		requested: core.EventQuestionRequested, resolved: core.EventQuestionResolved,
		rejected: protocol.QuestionReply{Rejected: true}, complete: completeQuestion,
	}}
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
	id := newRequestID("q_")
	view := core.QuestionView{
		SessionID: sessionID, AttemptID: attemptID,
		ID:         id,
		SubAgentID: req.SubAgentID,
		Questions:  core.CloneQuestions(req.Questions),
		Status:     core.QuestionPending,
		CreatedAt:  time.Now(),
		Source:     b.source,
	}
	return b.register(id, ownerID, runID, sessionID, req.Done, view)
}

func (b *QuestionBroker) Answer(id string, reply protocol.QuestionReply) error {
	return b.resolve(id, cloneQuestionReply(reply))
}

func completeQuestion(view *core.QuestionView, reply protocol.QuestionReply) error {
	if !reply.Rejected {
		if err := reply.ValidateAnswers(view.Questions); err != nil {
			return err
		}
	}
	resolvedAt := time.Now()
	view.ResolvedAt = &resolvedAt
	if reply.Rejected {
		view.Status = core.QuestionRejected
	} else {
		view.Status = core.QuestionAnswered
	}
	return nil
}

func cloneQuestionReply(reply protocol.QuestionReply) protocol.QuestionReply {
	reply.Answers = append([][]string(nil), reply.Answers...)
	for i := range reply.Answers {
		reply.Answers[i] = append([]string(nil), reply.Answers[i]...)
	}
	return reply
}

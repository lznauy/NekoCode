package tui

import (
	"context"
	"slices"

	"nekocode/client/tui/components/message"
	controlruntime "nekocode/runtime"
)

// Runtime approvals and questions share one FIFO so concurrent tasks never
// replace a prompt the user is reading. The active prompt stays at index zero.
type runtimePrompt struct {
	runID    controlruntime.RunID
	approval *controlruntime.ApprovalView
	question *controlruntime.QuestionView
}

func (p runtimePrompt) survivesRun(finished controlruntime.RunID) bool {
	if p.runID != "" && finished != "" {
		return p.runID != finished
	}
	// Older event sources may omit ownership. Keep their worker prompts.
	return p.approval != nil && p.approval.SubAgentID != "" || p.question != nil && p.question.SubAgentID != ""
}

func (p runtimePrompt) identity() (string, bool) {
	if p.approval != nil {
		return p.approval.ID, true
	}
	return p.question.ID, false
}

// Keep the active worker's card in place, including its draft and selection.
// The next prompt can open only after the finished run has left the queue.
func (m *Model) finishForeground(id controlruntime.RunID) {
	if m.runtimePromptActive && !m.runtimePrompts[0].survivesRun(id) {
		m.runtimePromptActive = false
	}
	m.runtimePrompts = slices.DeleteFunc(m.runtimePrompts, func(p runtimePrompt) bool { return !p.survivesRun(id) })
	m.foregroundReady()
	m.showRuntimePrompt()
}

func (m *Model) enqueueRuntimePrompt(p runtimePrompt) {
	id, approval := p.identity()
	for _, queued := range m.runtimePrompts {
		queuedID, queuedApproval := queued.identity()
		if id == queuedID && approval == queuedApproval {
			return
		}
	}
	m.runtimePrompts = append(m.runtimePrompts, p)
	m.showRuntimePrompt()
}

func (m *Model) showRuntimePrompt() {
	if m.runtimePromptActive || len(m.runtimePrompts) == 0 || m.state.prompting() {
		return
	}
	p := m.runtimePrompts[0]
	m.preConfirmState = m.state
	m.runtimePromptActive = true
	if p.approval != nil {
		view := p.approval
		req := view.ToConfirmRequest()
		m.ConfirmBar.SetRequestWithResult(&req, func(ok, remember bool) bool {
			return m.promptSubmitted(m.Runtime.DecideApproval(context.Background(), view.ID, controlruntime.ApprovalDecision{Allowed: ok, Remember: ok && remember}))
		})
		m.state = stateConfirming
	} else {
		view := p.question
		req := view.ToQuestionRequest()
		m.QuestionBar.SetRequestWithResult(&req, func(reply controlruntime.QuestionReply) bool {
			return m.promptSubmitted(m.Runtime.AnswerQuestion(context.Background(), view.ID, reply))
		})
		m.state = stateQuestioning
	}
	m.resizeMessages()
}

func (m *Model) promptSubmitted(err error) bool {
	if err != nil {
		m.Messages.AddMessage(message.ChatMessage{Role: "error", Content: "提交失败：" + err.Error()})
		return false
	}
	return true
}

func (m *Model) resolveRuntimePrompt(id string, approval bool) {
	for i, p := range m.runtimePrompts {
		queuedID, queuedApproval := p.identity()
		if id != queuedID || approval != queuedApproval {
			continue
		}
		active := i == 0 && m.runtimePromptActive
		m.runtimePrompts = slices.Delete(m.runtimePrompts, i, i+1)
		if active {
			m.ConfirmBar.Clear()
			m.QuestionBar.Clear()
			m.runtimePromptActive = false
			m.state = m.preConfirmState
			m.showRuntimePrompt()
			m.resizeMessages()
		}
		return
	}
}

func (m *Model) finishPromptInput() {
	if m.runtimePromptActive && len(m.runtimePrompts) > 0 {
		id, approval := m.runtimePrompts[0].identity()
		m.resolveRuntimePrompt(id, approval)
		return
	}
	// A local confirmation (such as session deletion) may have runtime prompts
	// waiting behind it too.
	m.state = m.preConfirmState
	m.showRuntimePrompt()
	m.resizeMessages()
}

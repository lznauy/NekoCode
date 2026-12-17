package taskview

import (
	"strings"
	"sync"

	"nekocode/adapter/connect"
	"nekocode/internal/interaction"
	controlruntime "nekocode/runtime"
)

const maxRunCards = 20

// cardStatus is the lifecycle state of a tracked run card.
type cardStatus int

const (
	statusCreated cardStatus = iota
	statusAccepted
	statusRunning
	statusWaitingApproval
	statusWaitingQuestion
	statusDone
	statusFailed
	statusAborted
)

type Tracker struct {
	mu    sync.Mutex
	runs  map[controlruntime.RunID]*taskCard
	order []controlruntime.RunID
	last  controlruntime.RunID
}

type taskCard struct {
	inputAccepted    bool
	pendingApprovals map[string]bool
	pendingQuestions map[string]bool
	Title            string
	Status           cardStatus
	LastPhase        string
	Tools            []toolCard
	Diffs            []string
	Result           string
	Error            string
}

type toolCard struct {
	CallID, SubAgentID, AttemptID string
	Name, Brief, Status           string
}

func NewTracker() *Tracker {
	return &Tracker{
		runs: make(map[controlruntime.RunID]*taskCard),
	}
}

// Track records ev into the run cards — pure bookkeeping for /last /diff
// /status. It never produces push text: progress events are dashboard
// state, and outbound rendering lives in the connector's sink.
func (t *Tracker) Track(ev controlruntime.Event) {
	t.mu.Lock()
	defer t.mu.Unlock()

	switch ev.Type {
	case controlruntime.EventInputAccepted:
		if p, ok := ev.Payload.(controlruntime.MessagePayload); ok && !p.Steering {
			card := t.card(ev.RunID)
			if !card.inputAccepted {
				card.inputAccepted = true
				card.Title = firstLine(p.Content)
			}
			if card.Status == statusCreated {
				card.Status = statusAccepted
			}
		}
	case controlruntime.EventRunStarted:
		card := t.card(ev.RunID)
		if card.Status == statusCreated || card.Status == statusAccepted {
			card.Status = statusRunning
		}
	case controlruntime.EventPhaseChanged:
		if p, ok := ev.Payload.(controlruntime.PhasePayload); ok {
			t.card(ev.RunID).LastPhase = p.Phase
		}
	case controlruntime.EventToolStarted:
		if p, ok := ev.Payload.(controlruntime.ToolPayload); ok {
			card := t.card(ev.RunID)
			tool := toolCard{CallID: p.CallID, SubAgentID: p.SubAgentID, AttemptID: p.AttemptID,
				Name: p.ToolName, Brief: interaction.ToolBrief(p.ToolName, p.DisplayArguments()), Status: "running"}
			card.Tools = append(card.Tools, tool)
		}
	case controlruntime.EventToolPreview:
		if p, ok := ev.Payload.(controlruntime.ToolPayload); ok {
			if strings.TrimSpace(p.Preview) == "" || !isDiffLike(p.ToolName, p.Preview) {
				return
			}
			card := t.card(ev.RunID)
			card.Diffs = append(card.Diffs, cleanDiffPreview(p.Preview))
		}
	case controlruntime.EventToolCompleted, controlruntime.EventToolBlocked:
		if p, ok := ev.Payload.(controlruntime.ToolPayload); ok {
			status := "done"
			if ev.Type == controlruntime.EventToolBlocked || p.IsError {
				status = "blocked"
			}
			t.finishTool(t.card(ev.RunID), p, status)
		}
	case controlruntime.EventApprovalRequested, controlruntime.EventApprovalResolved:
		if p, ok := ev.Payload.(controlruntime.ApprovalView); ok && p.ID != "" {
			card := t.card(ev.RunID)
			card.updateWait(card.pendingApprovals, p.ID, ev.Type == controlruntime.EventApprovalRequested)
		}
	case controlruntime.EventQuestionRequested, controlruntime.EventQuestionResolved:
		if p, ok := ev.Payload.(controlruntime.QuestionView); ok && p.ID != "" {
			card := t.card(ev.RunID)
			card.updateWait(card.pendingQuestions, p.ID, ev.Type == controlruntime.EventQuestionRequested)
		}
	case controlruntime.EventRunDone:
		if p, ok := ev.Payload.(controlruntime.RunResult); ok {
			card := t.card(ev.RunID)
			card.finish(statusDone)
			card.Result = p.Output
		}
	case controlruntime.EventRunFailed:
		if p, ok := ev.Payload.(controlruntime.RunResult); ok {
			card := t.card(ev.RunID)
			card.finish(statusFailed)
			card.Result = p.Output
			card.Error = p.Error
		}
	case controlruntime.EventRunCancelled:
		t.card(ev.RunID).finish(statusAborted)
	}
}

// DoneReply renders the run's terminal push text: the result body (plus the
// /diff shortcut) for a finished run, or the failure card for a failed one.
// It returns "" when there is nothing worth sending.
func (t *Tracker) DoneReply(runID controlruntime.RunID) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	card := t.runs[runID]
	if card == nil {
		return ""
	}
	return t.doneReplyLocked(card)
}

func (t *Tracker) Status() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.order) == 0 {
		return compactMessage(htmlTitle("状态"), HTMLEscape("空闲"), HTMLEscape("发送消息即可开始任务。"))
	}
	card := t.runs[t.last]
	if card == nil {
		return compactMessage(htmlTitle("状态"), HTMLEscape("空闲"))
	}
	return t.statusSummaryLocked(card)
}

func (t *Tracker) LastSummary() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.order) == 0 {
		return HTMLEscape("还没有远程任务。")
	}
	card := t.runs[t.last]
	if card == nil {
		return HTMLEscape("还没有远程任务。")
	}
	if card.Status == statusDone || card.Status == statusFailed {
		return t.lastSummaryLocked(card)
	}
	return t.cardStatusLocked(card)
}

func (t *Tracker) DiffSummary(runID controlruntime.RunID) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if runID == "" {
		runID = t.last
	}
	card := t.runs[runID]
	if card == nil {
		return HTMLEscape("未找到匹配的任务。")
	}
	if len(card.Diffs) == 0 {
		return HTMLEscape("暂无 diff 预览。")
	}
	return compactMessage(htmlTitle("差异"), htmlPre(connect.TruncateRunes(card.Diffs[len(card.Diffs)-1], 3000)))
}

func (t *Tracker) card(id controlruntime.RunID) *taskCard {
	if id == "" {
		id = "run_unknown"
	}
	if card, ok := t.runs[id]; ok {
		return card
	}
	card := &taskCard{Status: statusCreated, pendingApprovals: make(map[string]bool), pendingQuestions: make(map[string]bool)}
	t.runs[id] = card
	t.order = append(t.order, id)
	t.last = id
	if len(t.order) > maxRunCards {
		drop := t.order[0]
		t.order = t.order[1:]
		delete(t.runs, drop)
	}
	return card
}

func (card *taskCard) finish(status cardStatus) {
	card.Status = status
	for i := range card.Tools {
		if card.Tools[i].Status == "running" {
			card.Tools[i].Status = "interrupted"
		}
	}
}

func (card *taskCard) updateWait(pending map[string]bool, id string, requested bool) {
	switch card.Status {
	case statusDone, statusFailed, statusAborted:
		return
	}
	if requested {
		pending[id] = true
	} else if pending[id] {
		delete(pending, id)
	} else {
		return
	}
	switch {
	case len(card.pendingApprovals) > 0:
		card.Status = statusWaitingApproval
	case len(card.pendingQuestions) > 0:
		card.Status = statusWaitingQuestion
	default:
		card.Status = statusRunning
	}
}

func (t *Tracker) finishTool(card *taskCard, p controlruntime.ToolPayload, status string) {
	brief := interaction.ToolBrief(p.ToolName, p.DisplayArguments())
	match := -1
	for i := len(card.Tools) - 1; i >= 0; i-- {
		tool := &card.Tools[i]
		if (tool.Status != "running" && tool.Status != "interrupted") || tool.Name != p.ToolName || tool.SubAgentID != p.SubAgentID ||
			(p.AttemptID != "" && tool.AttemptID != "" && tool.AttemptID != p.AttemptID) {
			continue
		}
		if tool.CallID == p.CallID || p.CallID == "" {
			match = i
			break
		}
		if tool.CallID == "" && match < 0 {
			match = i // Older events may omit the call ID.
		}
	}
	if match >= 0 {
		if brief != "" {
			card.Tools[match].Brief = brief
		}
		card.Tools[match].Status = status
		return
	}
	card.Tools = append(card.Tools, toolCard{
		Name:   p.ToolName,
		Brief:  brief,
		Status: status,
	})
}

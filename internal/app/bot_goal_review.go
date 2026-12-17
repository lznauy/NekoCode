package app

import (
	"context"
	"errors"
	"slices"
	"strings"

	"nekocode/agent"
	"nekocode/agent/mode"
	"nekocode/protocol"
	"nekocode/session"
)

// Exactly one disposition belongs to the last reviewed answer. A retry
// invalidates that disposition until the next answer has been reviewed.
type goalDisposition uint8

const (
	goalWorking goalDisposition = iota
	goalAwaitingAcceptance
	goalNeedsReview
	goalVerified
	goalPending
	goalBlocked
	goalBudgetLimited
)

type goalAudit struct {
	disposition  goalDisposition
	preservation agent.GoalPreservation
	goal         *session.Goal
	sessionID    string
	runID        string
	receipt      string
	checkIssue   string
	external     bool
	task         string
	inflight     int
	progress     bool
	batchInvalid bool
}

func (s *sessionState) goalForRun(ctx context.Context, sessionID string, id mode.ID) *goalAudit {
	if id != mode.Standard || protocol.CoordinationFromContext(ctx).Notification {
		return nil
	}
	g := s.store.CurrentGoal()
	if g == nil || g.Status != "active" {
		return nil
	}
	a := &goalAudit{
		goal: g, sessionID: sessionID, runID: protocol.ExecutionFromContext(ctx).RunID,
		external:     protocol.GoalScheduling(ctx),
		preservation: agent.GoalPreservation{Files: g.PreservedFiles, Criteria: g.Criteria},
	}
	a.preservation.Save = func(files []protocol.PreservedFile) error {
		// Commit original file digests before execution. The live conversation
		// and acceptance decision belong to the final turn commit.
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := a.checkCurrent(s.store); err != nil {
			return err
		}
		snapshot := s.store.Current()
		snapshot.Goal.PreservedFiles = slices.Clone(files)
		return s.store.Save(snapshot)
	}
	return a
}

func (a *goalAudit) checkCurrent(store *session.Manager) error {
	g := store.CurrentGoal()
	if store.CurrentID() != a.sessionID || g == nil || g.Status != "active" ||
		g.Objective != a.goal.Objective || g.Criteria != a.goal.Criteria || g.Check != a.goal.Check ||
		g.CheckTest != a.goal.CheckTest || g.Delegated != a.goal.Delegated {
		return errors.New("session goal changed during the run")
	}
	return nil
}

func (a *goalAudit) bind(ctx context.Context, host protocol.RunHost, options *agent.RunOptions) (context.Context, agent.RunCallback) {
	if a.goal.CheckTest != "" {
		ctx = protocol.WithGoalTest(ctx, a.goal.Check, a.goal.CheckTest)
	}
	options.Preservation = &a.preservation
	options.ReviewGoal = a.review
	options.OnGoalRetry = func() {
		a.goal.Attempts++
		a.progress = false
		if h, ok := host.(interface{ GoalContinuation(int) }); ok {
			h.GoalContinuation(a.goal.Attempts)
		}
	}
	return ctx, func(event protocol.StepEvent) {
		event.GoalProgress = a.observe(event)
		host.Step(event)
	}
}

func (b *Bot) commitGoalRun(a *goalAudit, result *agent.RunResult, cancelErr, persistenceErr error) error {
	b.sessions.mu.Lock()
	defer b.sessions.mu.Unlock()
	if err := a.checkCurrent(b.sessions.store); err != nil {
		return protocol.MarkEvidenceIncomplete(err)
	}
	a.finish(result, cancelErr, persistenceErr)
	return b.saveGoal(a.goal)
}

// An explicit command takes precedence even in a conflicting saved goal.
func (a *goalAudit) delegated() bool {
	return a.goal.Check == "" && a.goal.Delegated
}

func (a *goalAudit) prompt() string {
	g := a.goal
	prompt := "Active user goal: " + g.Objective + "\nUser clarification: " + g.Criteria +
		"\nRespect the objective and constraints. Check the final artifact against agreed requirements and report gaps. For vague goals, do reversible work and propose concrete acceptance criteria on separate GOAL PROPOSE: lines before GOAL REVIEW. Use GOAL REVIEW for a required decision or GOAL NEXT for actionable work, alone on the final line."
	if g.Check != "" {
		prompt += "\nThe user selected this acceptance command. Run it alone as the final shell tool, and inspect its result. If the test runner selects zero tests, investigate discovery or request review of the selector: " + g.Check
	}
	if g.CheckTest != "" {
		prompt += "\nRequire a passing test event for this exact Go test: " + g.CheckTest
	}
	if a.delegated() {
		prompt += "\nThe user delegated acceptance. State the criteria applied and evidence. Verify the final deliverable against the agreed criteria with a tool in this run. For test criteria, verify that the intended tests ran. If verification is unavailable, end with GOAL REVIEW. End with GOAL DONE only when all conditions hold."
	}
	if g.Evidence != "" {
		prompt += "\nPrevious goal review: " + g.Evidence
	}
	return prompt
}

func (a *goalAudit) review(decision agent.GoalDecision) string {
	marker := decision.Marker
	a.goal.Proposal = decision.Proposal
	delegated := a.delegated() && marker == agent.GoalDone && decision.HasReport
	if delegated && (a.receipt == "" || a.inflight != 0) {
		a.checkIssue = "Delegated acceptance lacks a successful final tool observation from this run. Review the deliverable before accepting."
	}
	if marker == agent.GoalNext {
		a.receipt = ""
	}
	switch {
	case marker == agent.GoalReview || a.preservation.NeedsReview || (a.checkIssue != "" && marker != agent.GoalNext):
		a.disposition = goalNeedsReview
	case a.receipt != "" && (a.goal.Check != "" || delegated):
		a.disposition = goalVerified
	case marker != agent.GoalNext && a.goal.Check == "":
		a.disposition = goalAwaitingAcceptance
	case a.goal.Attempts >= goalContinuationLimit:
		a.disposition = goalBudgetLimited
	case !a.progress && a.goal.Attempts > 0:
		a.disposition = goalBlocked
	case a.external:
		a.disposition = goalPending
	default:
		a.disposition = goalWorking
		return "Use previous results to address the next unmet criterion. Distinguish setup from product failures and retry only with a new explanation. If blocked, explain why and end with GOAL REVIEW."
	}
	return ""
}

func (a *goalAudit) finish(result *agent.RunResult, cancelErr, persistenceErr error) {
	g := a.goal
	g.PreservedFiles = a.preservation.Files
	g.PendingFrom = ""
	if a.disposition != goalWorking && strings.TrimSpace(result.FinalOutput) != "" && !result.Interrupted {
		g.Evidence = protocol.SubagentTextPreview(result.FinalOutput, 2048)
	}
	if a.disposition == goalWorking || result.Interrupted || cancelErr != nil || result.Error != nil || persistenceErr != nil || result.StopReason != "completed" {
		g.Status = "paused"
		return
	}
	g.Status = "review"
	if a.preservation.NeedsReview && a.disposition != goalNeedsReview {
		g.Evidence += "\nA file preservation requirement arrived after the final check. Review the recorded originals before accepting."
		return
	}
	switch a.disposition {
	case goalPending:
		if a.runID == "" {
			g.Status = "paused"
			return
		}
		// Commit the continuation together with its admission key.
		g.Attempts++
		g.Status = "active"
		g.PendingFrom = a.runID
	case goalBudgetLimited:
		g.Status = "budget_limited"
	case goalBlocked:
		g.Status = "blocked"
	case goalVerified:
		if a.receipt == "" {
			return
		}
		g.Status = "completed"
		if a.delegated() {
			g.Evidence += "\nDelegated acceptance receipt: " + a.receipt
			return
		}
		g.Evidence = "Acceptance command exited 0. Execution receipt: " + a.receipt
		if g.CheckTest != "" {
			g.Evidence += "\nPassed Go test: " + g.CheckTest
		}
	case goalNeedsReview:
		if a.checkIssue != "" {
			g.Evidence = a.checkIssue
		}
	}
}

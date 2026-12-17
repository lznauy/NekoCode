package app

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"nekocode/protocol"
	"nekocode/session"
	toolcore "nekocode/tools/core"
)

// Keep one result per tool/input pair across internal and externally scheduled turns.
func rememberGoalObservation(g *session.Goal, receipt *protocol.ExecutionReceipt) bool {
	const limit = 64
	prefix := receipt.Tool + " " + receipt.ArgumentsHash + " "
	digest := receipt.OutputHash
	if p := receipt.Process; p.SampleHash != "" {
		// Audit receipts identify a physical execution. Goal progress identifies
		// a new result even when two launches use different process handles.
		digest = fmt.Sprintf("%s/%s/%t/%d/%t", p.SampleHash, p.State, p.ExitCodeKnown, p.ExitCode, p.OutputComplete)
		if p.TestName != "" {
			digest += "/" + p.TestName + "/" + p.TestOutcome
		}
	}
	observation := prefix + digest
	if receipt.ErrorHash != "" {
		observation += " " + receipt.ErrorHash
	}
	index := slices.IndexFunc(g.RecentObservations, func(s string) bool { return strings.HasPrefix(s, prefix) })
	changed := index < 0 || g.RecentObservations[index] != observation
	if index >= 0 {
		g.RecentObservations = slices.Delete(g.RecentObservations, index, index+1)
	}
	g.RecentObservations = append(g.RecentObservations, observation)
	if len(g.RecentObservations) > limit {
		g.RecentObservations = g.RecentObservations[len(g.RecentObservations)-limit:]
	}
	return changed
}

// Both progress and acceptance must refer to this exact foreground call.
// A retry supersedes earlier physical executions of the same tool.
func (a *goalAudit) currentExecution(e *protocol.StepEvent) *protocol.ExecutionReceipt {
	records := e.Evidence.Executions
	if e.Evidence.PreservationFailed || e.NonExecution.ID != "" || len(records) == 0 {
		return nil
	}
	r := &records[len(records)-1]
	inputHash := r.ArgumentsHash
	if r.RequestHash != "" && !goalProcessTool(e.ToolName) {
		inputHash = r.RequestHash
	}
	if r.Execution != (protocol.ExecutionIdentity{RunID: a.runID}) || r.ID == "" ||
		r.Tool != e.ToolName || r.CallID != e.CallID || len(e.ToolInput) == 0 || r.ArgumentsHash == "" || inputHash != toolcore.EvidenceHash(e.ToolInput) {
		return nil
	}
	if a.runID == "" || e.CallID == "" {
		if a.goal.Check != "" && goalProcessTool(e.ToolName) {
			a.checkIssue = "The execution receipt lacks a run or call ID. Review the check before accepting."
		}
		return nil
	}
	return r
}

func (a *goalAudit) observe(e protocol.StepEvent) bool {
	if e.SubAgentID != "" {
		return false
	}
	switch e.Action {
	case protocol.StepActionToolStart, protocol.StepActionToolBlocked, protocol.StepActionExecuteTool:
	default:
		return false
	}
	// Blocked calls have no matching result. Only the first event of a new
	// batch can clear a sibling failure, even when no tool has started yet.
	if a.inflight == 0 && e.ToolBatchIndex == 0 {
		a.batchInvalid = false
	}
	todo := protocol.IsTodoTool(e.ToolName)
	// Delegated acceptance ignores checklist bookkeeping. An explicit
	// command must be the only call in its batch, even on pre-dispatch denial.
	if todo && a.delegated() {
		if e.Action == protocol.StepActionToolBlocked {
			return false
		}
	} else {
		a.receipt = ""
		if a.disposition == goalVerified {
			a.disposition = goalNeedsReview
		}
	}
	if e.Action == protocol.StepActionToolBlocked {
		a.task = ""
		a.batchInvalid = true
		return false
	}
	a.checkIssue = ""
	if e.Action == protocol.StepActionToolStart {
		// The user's acceptance command must run alone.
		if a.goal.Check != "" && a.inflight > 0 {
			a.batchInvalid = true
		}
		a.inflight++
		return false
	}
	if a.inflight > 0 {
		a.inflight--
	}
	previousTask := a.task
	a.task = ""
	if todo {
		return false
	}
	return a.observeResult(&e, previousTask)
}

func (a *goalAudit) observeResult(e *protocol.StepEvent, previousTask string) bool {
	receipt := a.currentExecution(e)
	eligible := receipt != nil && !a.batchInvalid && !e.IsError
	if a.delegated() {
		if eligible && delegatedSuccess(receipt) {
			a.receipt = receipt.ID
		} else {
			a.batchInvalid = true
		}
	} else if eligible && a.goal.Check != "" && a.matchesCheck(e, &receipt.Process, previousTask) {
		passed, task, issue := checkGoalProcess(receipt, a.goal.CheckTest)
		a.task, a.checkIssue = task, issue
		if passed {
			a.receipt = receipt.ID
		}
	}
	// Failed tests can inform the next action even when they cannot pass
	// acceptance. Polling a running process without new output cannot.
	if receipt == nil || receipt.Tool == "process" && receipt.Process.State == "running" && receipt.Process.NewOutputBytes == 0 {
		return false
	}
	changed := rememberGoalObservation(a.goal, receipt)
	a.progress = a.progress || changed
	return changed
}

func goalProcessTool(name string) bool { return name == "shell" || name == "process" }

// Only process tools can satisfy the command. Avoid decoding unrelated
// arguments, which may contain an entire file being edited.
func (a *goalAudit) matchesCheck(e *protocol.StepEvent, p *protocol.ProcessObservation, previousTask string) bool {
	if !goalProcessTool(e.ToolName) {
		return false
	}
	// Tool argument keys are case-sensitive. JSON struct decoding is not.
	var args map[string]any
	if json.Unmarshal(e.ToolInput, &args) != nil {
		return false
	}
	sameProcess := previousTask != "" && p.Task == previousTask
	if e.ToolName == "process" {
		action, _ := args["action"].(string)
		action = strings.ToLower(strings.TrimSpace(action))
		task, _ := args["task"].(string)
		return sameProcess && strings.TrimSpace(task) == previousTask && (action == "wait" || action == "watch")
	}
	// Reusing an already running process is valid only while its original
	// launch is still tracked.
	command, _ := args["command"].(string)
	return strings.TrimSpace(command) == a.goal.Check && (p.Reason != "reused_running" || sameProcess)
}

// Both acceptance modes require the same process evidence. Only an
// explicit check tracks an unfinished task and reports a diagnostic.
func checkGoalProcess(r *protocol.ExecutionReceipt, name string) (passed bool, task, issue string) {
	p := &r.Process
	switch {
	case p.TestReportState == "pending":
		return false, p.Task, "Go test output is still draining. Wait for the existing process before accepting the check."
	case p.TestReportState == "unreadable":
		return false, "", "Go test output could not be read completely. Execution receipt: " + r.ID
	case p.State == "running":
		return false, p.Task, ""
	case r.Status != "success" || p.FailedExit():
		return false, "", ""
	case name != "" && (p.TestName != name || p.TestOutcome != "pass"):
		outcome := "unverified"
		if p.TestName == name && p.TestOutcome != "" {
			outcome = p.TestOutcome
		}
		return false, "", fmt.Sprintf("Required Go test %s: %s. Execution receipt: %s", name, outcome, r.ID)
	case p.NoTestsRun:
		return false, "", "Acceptance command exited 0 but selected zero tests. Check the test selector or confirm that a compile-only check was intended. Execution receipt: " + r.ID
	default:
		return p.SuccessfulCheck(), "", ""
	}
}

// The model judges relevance. The runtime verifies that its supporting
// observation actually succeeded during this run.
func delegatedSuccess(r *protocol.ExecutionReceipt) bool {
	if !goalProcessTool(r.Tool) {
		return r.Status == "success"
	}
	passed, _, _ := checkGoalProcess(r, "")
	return passed
}

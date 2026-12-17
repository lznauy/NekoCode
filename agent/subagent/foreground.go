package subagent

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

// A scheduling interval covers one foreground attempt, including model/tool
// I/O. Resuming the saved task starts another interval in the same workspace.
const DefaultForegroundInterval = 10 * time.Minute

var errForegroundReview = errors.New("foreground attempt due for coordinator review")

type processWaitHistory struct {
	reviewTask   string
	launchArgs   string
	launchTask   string
	observations int
	elapsed      time.Duration
	last         protocol.ProcessObservation
}

func (w *processWaitHistory) observe(name string, args map[string]any, result core.ToolCallResult) {
	if w.reviewTask != "" {
		return // Keep the evidence for the handoff already promised to the coordinator.
	}
	for i := range result.Evidence.Executions {
		receipt := &result.Evidence.Executions[i]
		if receipt.Tool != name {
			continue
		}
		switch name {
		case "write", "edit":
			if receipt.Status == "success" && result.Error == "" {
				*w = processWaitHistory{}
				return
			}
		case "shell":
			// Only matching launch arguments link successive process handles.
			if receipt.ArgumentsHash == "" || receipt.ArgumentsHash != w.launchArgs {
				*w = processWaitHistory{}
			}
			w.launchArgs, w.launchTask = receipt.ArgumentsHash, receipt.Process.Task
			return
		case "process":
			if !isProcessWait(name, args) {
				return
			}
			if receipt.Process.Task != "" && receipt.EndedAt > receipt.StartedAt {
				w.recordWait(receipt.Process, time.Duration(receipt.EndedAt-receipt.StartedAt))
			}
		}
	}
	if name == "shell" {
		*w = processWaitHistory{} // No receipt to connect this launch to the previous one.
	}
}

func (w *processWaitHistory) recordWait(p protocol.ProcessObservation, elapsed time.Duration) {
	previous := w.last
	w.last = p
	var repeated bool
	switch {
	case p.State == "running" && p.Reason == "wait_timeout" && p.NewOutputBytes == 0:
		repeated = previous.State == p.State && previous.Task == p.Task
	case p.State == "exited" && p.SampleHash != "" && w.launchArgs != "" && p.Task == w.launchTask:
		// A relaunched probe may have a new handle but the same output and exit.
		repeated = previous.State == p.State && previous.SampleHash == p.SampleHash &&
			previous.ExitCodeKnown == p.ExitCodeKnown && previous.ExitCode == p.ExitCode
	default:
		w.observations, w.elapsed = 0, 0
		return
	}
	if !repeated {
		w.observations, w.elapsed = 1, elapsed
		return
	}
	w.observations++
	w.elapsed += elapsed
}

func isProcessWait(name string, args map[string]any) bool {
	action, _ := args["action"].(string)
	action = strings.ToLower(strings.TrimSpace(action))
	return name == "process" && (action == "wait" || action == "watch")
}

// Allow the model to use a finished test result or to complete the task.
// Yield only when it asks to spend another turn waiting.
func (w *processWaitHistory) deferWait(name string, args map[string]any, process core.Tool, actors ...string) bool {
	if !isProcessWait(name, args) || w.observations < 2 || w.elapsed < 2*time.Minute {
		return false
	}
	task, _ := args["task"].(string)
	task = strings.TrimSpace(task)
	expected := w.last.Task
	if w.last.State == "exited" {
		expected = w.launchTask
	}
	if task == "" || task != expected {
		return false
	}
	// The previous observation can be stale by the time the model asks again.
	// Let the tool deliver a ready result through its normal execution path.
	if probe, ok := process.(interface {
		WaitReadyFor(string, map[string]any) bool
	}); ok && len(actors) > 0 {
		if probe.WaitReadyFor(actors[0], args) {
			return false
		}
	} else if probe, ok := process.(interface{ WaitReady(map[string]any) bool }); ok && probe.WaitReady(args) {
		return false
	}
	if w.reviewTask == "" {
		w.reviewTask = task
	}
	return true
}

func (w processWaitHistory) description() string {
	if w.last.Task == "" {
		return ""
	}
	detail := fmt.Sprintf("Observed %d process waits totaling %s; last process %q reported %q (%s).", w.observations, w.elapsed.Round(time.Second), w.last.Task, w.last.State, w.last.Reason)
	if w.reviewTask != "" {
		detail += fmt.Sprintf(" Further observation of %q was deferred.", w.reviewTask)
	}
	return detail
}

func (r *engineRun) foregroundPartial() *Result {
	content := "Foreground attempt yielded for coordinator review. Inspect existing changes and process state before resuming this task. Verify missing prerequisites and their owner; an interrupted operation may have partial side effects."
	if r.cfg.IsolatedWorkspace {
		content = "Foreground worktree attempt reached its time limit. Its private process registry closes at handoff and terminates remaining managed processes. Previous process handles cannot be used on resume. Inspect the worktree and saved output before deciding whether to rerun a command."
		if r.cfg.Environment != nil {
			if processes := r.cfg.Environment().ManagedProcesses; processes != "" {
				content += " Last observed before shutdown: " + processes
			}
		}
		r.ctxMgr.Add("user", content, types.MessageSourceRuntimeEvent)
	}
	if detail := r.state.processWait.description(); detail != "" {
		content += " " + detail
	}
	result := r.protocolPartial(content)
	result.Summary = protocol.RunSummary{StepCount: r.step, StopReason: "foreground_interval"}
	return result
}

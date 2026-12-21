package agent

import (
	"context"
	"errors"
	"sync"

	"github.com/google/uuid"

	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/taskbridge"
)

// Reserve identities before dispatch. The executor worker pool owns concurrency.
func (r *toolRunner) admitTasks(ctx context.Context, batch *filteredCalls, callback RunCallback) func() {
	var tasks []*taskbridge.TaskCallback
	kept := 0
	for i := range batch.Allowed {
		c := &batch.Allowed[i]
		original := batch.AllowedIdx[i]
		if c.Name == "task" {
			task := r.reserveTask(c.Args, callback)
			if task == nil {
				batch.Blocked[original] = core.NotExecuted(ctx, *c, "task_admission", "task not started: saved task is already queued or running; retry after it finishes")
				continue
			}
			c.Hooks.Task = task
			tasks = append(tasks, task)
		}
		if kept != i {
			batch.Allowed[kept], batch.AllowedIdx[kept] = *c, original
		}
		kept++
	}
	batch.Allowed, batch.AllowedIdx = batch.Allowed[:kept], batch.AllowedIdx[:kept]
	return func() {
		for _, task := range tasks {
			task.Finish("interrupted")
		}
	}
}

// Each reservation owns one attempt. Begin and terminal events share the
// same lock so a late Begin cannot reclaim a released task.
func (r *toolRunner) reserveTask(args map[string]any, callback RunCallback) *taskbridge.TaskCallback {
	resume := stringArgValue(args["resume_id"])
	id := resume
	if id == "" {
		id = uuid.NewString()
	}
	if _, loaded := r.reserved.LoadOrStore(id, struct{}{}); loaded {
		return nil
	}
	fallback := protocol.StepEvent{
		Action:          protocol.StepActionSubAgentStart,
		SubAgentID:      id,
		SubAgentStatus:  "queued",
		SubAgentProfile: stringArgValue(args["profile"]),
		SubAgentSkills:  stringSliceValue(args["skills"]),
		SubAgentPrompt:  stringArgValue(args["prompt"]),
	}
	if callback != nil {
		callback(fallback)
	}

	task := &taskbridge.TaskCallback{ID: id}
	var mu sync.Mutex
	var admitted, started bool
	var result protocol.TaskObservation
	var attempt, isolation string
	var seq int
	begin := func(ctx context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		if err := ctx.Err(); err != nil {
			return err
		}
		if result.Status != "" || admitted {
			return errors.New("task reservation is no longer queued")
		}
		admitted = true
		return nil
	}

	// A runner may omit its start event or only emit tool events. Pair these
	// with a synthetic start, except for cancellation before admission.
	var emitStart sync.Once
	notify := func(ev protocol.StepEvent) {
		mu.Lock()
		if result.Status != "" {
			mu.Unlock()
			return
		}
		ending := ev.Action == protocol.StepActionSubAgentEnd
		if ending {
			r.reserved.Delete(id)
			if resume != "" && !started {
				// A rejected resume must leave the previous attempt untouched.
				ev = protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentStatus: "not_started"}
				admitted = false
			} else if ev.SubAgentStatus == "" {
				ev.SubAgentStatus = "interrupted"
			}
		}
		if attempt == "" && ev.SubAgentAttemptID != "" {
			attempt, seq = ev.SubAgentAttemptID, ev.SubAgentAttemptSeq
		}
		if isolation == "" && ev.SubAgentIsolation != "" {
			isolation = ev.SubAgentIsolation
		}
		ev.SubAgentID = id
		ev.SubAgentAttemptID, ev.SubAgentAttemptSeq = attempt, seq
		if ending {
			if !started && !admitted && resume == "" {
				result = protocol.TaskObservation{Status: "not_started"}
			} else {
				result = protocol.TaskObservation{ID: id, AttemptID: attempt, AttemptSeq: seq, Status: ev.SubAgentStatus, Isolation: isolation}
			}
		}
		started = started || !ending || admitted
		running := started
		mu.Unlock()

		if callback == nil {
			return
		}
		if running {
			emitStart.Do(func() {
				first := ev
				if first.Action != protocol.StepActionSubAgentStart {
					first = fallback
					first.SubAgentAttemptID, first.SubAgentAttemptSeq = ev.SubAgentAttemptID, ev.SubAgentAttemptSeq
					first.SubAgentStatus = "running"
				}
				if first.SubAgentPrompt == "" {
					first.SubAgentPrompt = fallback.SubAgentPrompt
				}
				if first.SubAgentStatus == "" {
					first.SubAgentStatus = "running"
				}
				callback(first)
			})
		}
		if ev.Action != protocol.StepActionSubAgentStart {
			callback(ev)
		}
	}
	task.Begin, task.Callback = begin, notify
	task.Finish = func(status string) protocol.TaskObservation {
		notify(protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentStatus: status})
		// The first terminal event freezes result under mu.
		return result
	}
	return task
}

func stringSliceValue(value any) []string {
	switch items := value.(type) {
	case []string:
		return append([]string(nil), items...)
	case []any:
		result := make([]string, 0, len(items))
		for _, item := range items {
			if text, ok := item.(string); ok {
				result = append(result, text)
			}
		}
		return result
	default:
		return nil
	}
}

func stringArgValue(v any) string { s, _ := v.(string); return s }

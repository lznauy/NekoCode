package backgroundstate

import "fmt"

// Recovery reconciles durable child records before orphaned work is marked interrupted.
type Recovery struct {
	Deleted func(session, task string) bool
	Result  func(*Task) error
	Usage   func(session, task string) (Usage, error)
}

func (recovery Recovery) reconcile(state *Snapshot, sessionID string) error {
	remaining := state.Tasks[:0]
	for i := range state.Tasks {
		task := &state.Tasks[i]
		// The durable deletion marker can precede both result cleanup and
		// the final scheduler write. Never recover a report from that gap.
		if deleted := recovery.Deleted; deleted != nil && deleted(sessionID, task.ID) {
			state.RetireUsage(*task)
			continue
		}
		if recovery.Result != nil {
			if err := recovery.Result(task); err != nil {
				return fmt.Errorf("recover background result for task %q: %w", task.ID, err)
			}
		}
		if read := recovery.Usage; read != nil {
			if usage, err := read(sessionID, task.ID); err == nil {
				usage = withoutRetired(usage, state.RetiredByTask[task.ID])
				if usage.TotalTokens >= task.Usage.TotalTokens {
					task.Usage = usage
				}
			}
		}
		if task.Status != "queued" && task.Status != "waiting_dependencies" {
			task.QueueReason = ""
		}
		remaining = append(remaining, *task)
	}
	state.Tasks = remaining
	return nil
}

func (state *Snapshot) RecoverOrphans() {
	for i := range state.Demands {
		d := &state.Demands[i]
		switch d.Status {
		case "queued":
			d.Status = "pending"
		case "claimed":
			d.Status = "interrupted"
			d.Error = "process stopped after admission; inspect the conversation before issuing a new demand"
		}
	}
	for i := range state.Tasks {
		task := &state.Tasks[i]
		if task.Delivery == "claimed" {
			task.Delivery = "failed"
		}
		if Pending(task.Status) {
			task.Status, task.QueueReason = "interrupted", ""
			task.Error = "process stopped; resume explicitly after reviewing effects"
		}
	}
}

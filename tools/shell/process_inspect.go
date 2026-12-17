package shell

import (
	"strings"

	"nekocode/internal/secrets"
	"nekocode/protocol"
)

func (r *taskRegistry) sessionTasks(session string) []*shellTask {
	r.cleanupExpired()
	r.mu.Lock()
	defer r.mu.Unlock()
	var tasks []*shellTask
	for _, t := range r.tasks {
		if t.owner == session || strings.HasPrefix(t.owner, session+"\x00") {
			tasks = append(tasks, t)
		}
	}
	return tasks
}

// Inspect samples the ring without advancing a worker's watch/read cursors.
func (s *ShellTool) Inspect(session, detailID string) []protocol.ShellProcess {
	var rows []protocol.ShellProcess
	for _, t := range s.registryOnce().sessionTasks(session) {
		t.mu.Lock()
		if t.managed {
			rows = append(rows, t.inspectLocked(detailID == t.id))
		}
		t.mu.Unlock()
	}
	return rows
}

func (s *ShellTool) StopInspected(session, id string) (bool, error) {
	r := s.registryOnce()
	for _, t := range r.sessionTasks(session) {
		if t.id == id && t.summary().managed {
			_, err := r.stopTask(t)
			return true, err
		}
	}
	return false, nil
}

func (t *shellTask) inspectLocked(detail bool) protocol.ShellProcess {
	info := t.summaryLocked()
	row := protocol.ShellProcess{
		ID: t.id, Name: t.name, Actor: t.actor, Command: secrets.Redact(t.cmd),
		StartedAt: t.startedAt, EndedAt: t.endedAt, Duration: info.duration, Status: info.status, ExitCode: info.exitCode,
		RunID: t.identity.RunID, AttemptID: t.identity.AttemptID, CallID: t.callID,
	}
	if detail {
		row.LogTail = string(tailCopy(t.logs, logsReturnBytes))
		row.LogClipped = t.logEnd > uint64(len(row.LogTail))
		row.OutputPath = t.savedOutput.Artifact.Path
	}
	return row
}

func (t *shellTask) manageLocked() {
	if !t.managed {
		t.managed = true
		t.recordLocked(t.status != taskRunning)
	}
}

func (t *shellTask) recordLocked(detail bool) {
	if t.managed && t.record != nil {
		session, _, _ := strings.Cut(t.owner, "\x00")
		t.record(session, t.inspectLocked(detail))
	}
}

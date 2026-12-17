package app

import (
	"errors"
	"sync"

	"nekocode/protocol"
	"nekocode/session"
	"nekocode/tools/shell"
)

// processMonitor combines the stable main shell and live worker shells
// with persisted process history, scoped to the parent session.
type processMonitor struct {
	main    *shell.ShellTool
	workers sync.Map // *processSource keys
	history session.ShellHistory
}

func (m *processMonitor) bindMain(tool *shell.ShellTool) {
	tool.RecordProcess = session.SaveShellProcess
	m.main = tool
}

func (m *processMonitor) track(parent, worker string, tool *shell.ShellTool) func() {
	source := &processSource{parent: parent, worker: worker, shell: tool}
	tool.RecordProcess = func(_ string, row protocol.ShellProcess) { row.Actor = worker; session.SaveShellProcess(parent, row) }
	m.workers.Store(source, struct{}{})
	return func() { m.workers.Delete(source) }
}

type processSource struct {
	parent, worker string
	shell          *shell.ShellTool
}

// Workers retain independent registries. Expose them to the UI only within
// their parent session and only for the lifetime of the worker's toolbox.
func (m *processMonitor) inspect(parent string, visit func(*shell.ShellTool, string, string) bool) {
	if parent == "" {
		return
	}
	if m.main != nil && !visit(m.main, parent, "") {
		return
	}
	m.workers.Range(func(key, _ any) bool {
		src := key.(*processSource)
		return src.parent != parent || visit(src.shell, src.worker, src.worker)
	})
}

func (b *Bot) ShellProcessPage(parent, detailID string, offset, limit int) (protocol.ShellProcessPage, error) {
	var rows []protocol.ShellProcess
	b.processes.inspect(parent, func(tool *shell.ShellTool, session, worker string) bool {
		for _, row := range tool.Inspect(session, detailID) {
			if worker != "" {
				row.Actor = worker
			}
			rows = append(rows, row)
		}
		return true
	})
	return b.processes.history.Page(parent, detailID, offset, limit, rows)
}

func (b *Bot) StopShellProcess(parent, id string) error {
	err := errors.New("process no longer available")
	b.processes.inspect(parent, func(tool *shell.ShellTool, session, worker string) bool {
		if found, stopErr := tool.StopInspected(session, id); found {
			err = stopErr
			return false
		}
		return true
	})
	return err
}

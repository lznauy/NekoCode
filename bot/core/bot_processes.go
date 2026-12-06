package core

import (
	"errors"
	"math"

	"nekocode/bot/extension/tool/builtin/shell"
	"nekocode/protocol"
)

type processSource struct {
	parent, worker string
	shell          *shell.ShellTool
}

// Workers retain independent registries. Expose them to the UI only within
// their parent session and only for the lifetime of the worker's toolbox.
func (b *Bot) inspectProcessSources(parent string, visit func(*shell.ShellTool, string, string) bool) {
	if parent == "" {
		return
	}
	if b.mainShell != nil && !visit(b.mainShell, parent, "") {
		return
	}
	b.workerProcesses.Range(func(key, _ any) bool {
		src := key.(*processSource)
		return src.parent != parent || visit(src.shell, src.worker, src.worker)
	})
}

func (b *Bot) ShellProcessPage(parent, detailID string, offset, limit int) (protocol.ShellProcessPage, error) {
	var rows []protocol.ShellProcess
	b.inspectProcessSources(parent, func(tool *shell.ShellTool, session, worker string) bool {
		for _, row := range tool.Inspect(session, detailID) {
			if worker != "" {
				row.Actor = worker
			}
			rows = append(rows, row)
		}
		return true
	})
	return b.shellHistory.Page(parent, detailID, offset, limit, rows)
}

func (b *Bot) StopShellProcess(parent, id string) error {
	err := errors.New("process no longer available")
	b.inspectProcessSources(parent, func(tool *shell.ShellTool, session, worker string) bool {
		if found, stopErr := tool.StopInspected(session, id); found {
			err = stopErr
			return false
		}
		return true
	})
	return err
}

func (b *Bot) ShellProcesses(parent, detailID string) []protocol.ShellProcess {
	page, err := b.ShellProcessPage(parent, detailID, 0, math.MaxInt)
	if err != nil {
		return nil
	}
	if page.Detail != nil {
		for i := range page.Rows {
			if page.Rows[i].ID == detailID {
				page.Rows[i] = *page.Detail
				break
			}
		}
	}
	return page.Rows
}

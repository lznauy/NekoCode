// tui.go — package tui 入口。
package tui

import (
	"errors"
	"fmt"

	"nekocode/interaction/tui/components/message"
	"nekocode/interaction/tui/internal/clipboard"
	"nekocode/runtime/standard"

	tea "charm.land/bubbletea/v2"
)

// RunClipboardHelper handles the clipboard subprocess before TUI startup.
func RunClipboardHelper() (bool, int) { return clipboard.RunHelper() }

func Run() error { return RunWithRole("") }

func RunWithRole(rolePath string) (err error) {
	message.Warmup()
	rt, err := standard.NewWithRole(rolePath)
	if err != nil {
		return fmt.Errorf("initialize runtime: %w", err)
	}
	defer func() {
		err = errors.Join(err, rt.Close())
	}()
	model, err := NewModel(rt)
	if err != nil {
		return err
	}
	defer model.Input.Clear()
	defer model.clearQueue()
	defer func() {
		if model.manageTaskDraft != nil {
			releaseQueueImages(model.manageTaskDraft, nil)
		}
	}()
	p := tea.NewProgram(model)
	if _, err := p.Run(); err != nil {
		return err
	}
	return nil
}

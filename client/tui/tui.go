// tui.go — package tui 入口。
package tui

import (
	"errors"
	"fmt"

	"nekocode/client/tui/internal/clipboard"
	"nekocode/runtime/standard"

	tea "charm.land/bubbletea/v2"
)

// RunClipboardHelper handles the clipboard subprocess before TUI startup.
func RunClipboardHelper() (bool, int) { return clipboard.RunHelper() }

func RunWithRole(rolePath string) (err error) {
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

	// The first paint and input echo each wait for a renderer tick.
	p := tea.NewProgram(model, tea.WithFPS(120))
	if _, err := p.Run(); err != nil {
		return err
	}
	return nil
}

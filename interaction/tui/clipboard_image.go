package tui

import (
	"context"
	"errors"
	"time"

	tea "charm.land/bubbletea/v2"
	"nekocode/interaction/tui/components"
	"nekocode/interaction/tui/internal/clipboard"
)

type clipboardImageMsg struct {
	scope clipboardScope
	data  []byte
	text  string
	err   error
}

type clipboardScope struct {
	sessionID            string
	sessionGeneration    uint64
	submissionGeneration uint64
	input                *components.Input
	instructions         *components.Input
	draftGeneration      uint64
}

func (m *Model) clipboardScope() clipboardScope {
	scope := clipboardScope{sessionGeneration: m.sessionLoadGeneration, submissionGeneration: m.clipboardGeneration, input: m.Input, draftGeneration: m.Input.DraftGeneration()}
	if p := m.panel; p != nil && p.actions != nil && !p.busy && !p.actions.result && m.state != stateConfirming && m.state != stateQuestioning {
		scope.instructions = p.actions.instructions
	}
	if source, ok := m.Runtime.(interface{ CurrentSessionID() string }); ok {
		scope.sessionID = source.CurrentSessionID()
	}
	return scope
}

func (m *Model) readClipboardImage() tea.Cmd {
	// Capture on the event loop, before the asynchronous command starts.
	scope := m.clipboardScope()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		image, text, err := clipboard.ReadPaste(ctx)
		if errors.Is(err, clipboard.ErrNoData) {
			err = errors.New("剪贴板中没有可读取的图片或文本；请先复制截图，再按 Alt+V")
		}
		return clipboardImageMsg{scope: scope, data: image, text: text, err: err}
	}
}

package tui

import (
	tea "charm.land/bubbletea/v2"
	"context"
	"errors"
	controlruntime "nekocode/runtime"
	"testing"
)

type busyWindowRuntime struct {
	windowSessionRuntime
	busy     bool
	attempts int
}

func (b *busyWindowRuntime) StartRun(ctx context.Context, input controlruntime.Input) (controlruntime.RunID, error) {
	b.attempts++
	if b.busy {
		return "", errors.New("another run is still active")
	}
	return b.tickFakeBot.StartRun(ctx, input)
}

func (b *busyWindowRuntime) StartRunIfCurrent(ctx context.Context, session string, input controlruntime.Input) (controlruntime.RunID, error) {
	if session != b.CurrentSessionID() {
		return "", errors.New("queued session changed")
	}
	return b.StartRun(ctx, input)
}

func TestPendingChatWaitsForRunThatStartsDuringHistoryLoad(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := &busyWindowRuntime{}
	m, err := NewModel(b)
	if err != nil {
		t.Fatal(err)
	}
	cmd := m.loadSessionMessages()
	m.applySessionLoaded(sessionLoadResult(t, cmd))
	cmd = m.requestHistoryPage(true)
	m.applySessionLoaded(sessionLoadResult(t, cmd))
	cmd = m.startChat("queued input", nil)
	loaded := cmd().(sessionLoadedMsg)
	b.busy = true
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.Update(loaded)
	if b.attempts != 0 || len(m.queue.items) != 1 || m.state != stateProcessing || !m.Messages.Processing {
		t.Fatal("history completion submitted queued input into a live run and cleared its display")
	}
	b.busy = false
	m.Update(doneMsg{})
	if b.attempts != 1 || len(b.submitted) != 1 || len(m.queue.items) != 0 {
		t.Fatal("queued input was not resumed after the real completion")
	}
}

func TestFailedHistoryLoadDoesNotSubmitDeferredChat(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := &busyWindowRuntime{}
	m, err := NewModel(b)
	if err != nil {
		t.Fatal(err)
	}
	cmd := m.loadSessionMessages()
	m.applySessionLoaded(sessionLoadResult(t, cmd))
	cmd = m.requestHistoryPage(true)
	m.applySessionLoaded(sessionLoadResult(t, cmd))
	m.startChat("queued input", nil)
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	m.Update(doneMsg{})
	m.applySessionLoaded(sessionLoadedMsg{generation: m.sessionLoadGeneration, err: errors.New("history unavailable")})
	if b.attempts != 0 || len(m.queue.items) != 1 || !m.queue.managing {
		t.Fatal("failed history load should pause the unsent draft for review")
	}
}

func TestHistoryLoadPreservesNextDraft(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := &busyWindowRuntime{}
	m, err := NewModel(b)
	if err != nil {
		t.Fatal(err)
	}
	m.Update(sessionLoadResult(t, m.loadSessionMessages()))
	m.Update(sessionLoadResult(t, m.requestHistoryPage(true)))
	m.Input.SetValue("first")
	_, load := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.Update(tea.PasteMsg{Content: "second"})
	m.Update(sessionLoadResult(t, load))
	if len(b.submitted) != 1 || b.submitted[0] != "first" || m.Input.Value() != "second" {
		t.Fatalf("submitted %v, remaining draft %q", b.submitted, m.Input.Value())
	}
}

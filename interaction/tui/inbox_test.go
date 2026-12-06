package tui

import (
	"context"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	rt "nekocode/runtime"
)

type inboxTestRuntime struct {
	taskPanelRuntime
	session            string
	rows               []rt.BackgroundDemand
	resumed, discarded rt.RunID
}

func (r *inboxTestRuntime) CurrentSessionID() string { return r.session }
func (r *inboxTestRuntime) BackgroundDemands(string) ([]rt.BackgroundDemand, error) {
	return append([]rt.BackgroundDemand(nil), r.rows...), nil
}
func (r *inboxTestRuntime) ResumeBackgroundDemand(_ context.Context, _ string, id rt.RunID) error {
	r.resumed = id
	r.rows[1].Status = "queued"
	return nil
}
func (r *inboxTestRuntime) DiscardBackgroundDemand(_ context.Context, _ string, id rt.RunID) error {
	r.discarded = id
	r.rows[0].Status = "cancelled"
	return nil
}

func TestInboxNavigationKeepsTaskSelectionAndDraft(t *testing.T) {
	m := openedTaskModel(t)
	source := &inboxTestRuntime{session: "parent", rows: []rt.BackgroundDemand{
		{ID: "one", Status: "failed", Input: rt.Input{Text: "First request"}},
		{ID: "two", Status: "pending", Input: rt.Input{Text: "Second request\nwith details"}},
	}}
	m.Runtime = source
	draft, selected := m.Input.Value(), m.tasks.selected
	key := func(code rune) {
		_, cmd := m.Update(tea.KeyPressMsg{Code: code})
		if cmd != nil {
			m.Update(cmd())
		}
		if m.Input.Value() != draft || !m.tasks.open {
			t.Fatal("navigation changed the draft or closed the task list")
		}
	}
	key('i')
	key(tea.KeyDown)
	key(tea.KeyEnter)
	if !strings.Contains(m.panel.content, "Second request\nwith details") || source.resumed != "" {
		t.Fatal("opening a request should only display its text")
	}
	key('r')
	if source.resumed != "two" || m.panel.inbox.rows[1].Status != "queued" {
		t.Fatal("resume did not target the selected request")
	}
	key(tea.KeyEscape)
	key(tea.KeyUp)
	key(tea.KeyEnter)
	source.session = "other"
	key('d')
	if source.discarded != "" || m.panel.inbox.notice == "" {
		t.Fatal("mutation crossed a session change")
	}
	source.session = "parent"
	key('d')
	if source.discarded != "one" || m.panel.inbox.rows[0].Status != "cancelled" {
		t.Fatal("discard did not refresh the original request")
	}
	key(tea.KeyEscape)
	key(tea.KeyEscape)
	if m.panel != nil || m.tasks.selected != selected {
		t.Fatal("Escape lost the parent task selection")
	}
}

func TestInboxCommandAndLateLoad(t *testing.T) {
	m := openedTaskModel(t)
	m.closeTasks()
	m.Runtime = &inboxTestRuntime{session: "parent"}
	handled, cmd := m.tryLocalCommand("/inbox")
	if !handled || cmd == nil || m.panel == nil || m.panel.inbox == nil {
		t.Fatal("slash entry did not open inbox")
	}
	m.handlePanelKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	m.Update(cmd())
	if m.panel != nil {
		t.Fatal("a late read reopened the inbox")
	}
}

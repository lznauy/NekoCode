package tui

import (
	"github.com/charmbracelet/x/ansi"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	controlruntime "nekocode/runtime"
)

func TestCommandResultBelongsToItsRunAndDismissal(t *testing.T) {
	m, _ := NewModel(&statusFakeBot{})
	m.trackCommand("local", "/worktree diff example")
	p := m.panel
	if p == nil || !p.busy {
		t.Fatal("diff missing progress panel")
	}
	send := func(id controlruntime.RunID, text string) {
		m.handleRuntimeEvent(controlruntime.Event{RunID: id, Type: controlruntime.EventSystemMessage, Source: controlruntime.SourceRef{Kind: "bot"}, Payload: controlruntime.MessagePayload{Content: text}})
	}
	send("other", "external notice")
	if m.Messages.Len() != 1 || p.content != "" {
		t.Fatal("unrelated notice routed to panel")
	}
	m.handlePanelKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	m.Input.SetValue("unfinished draft")
	send("local", "patch result")
	m.handleRuntimeEvent(controlruntime.Event{RunID: "local", Type: controlruntime.EventRunDone})
	if m.panel != nil || m.Messages.Len() != 1 || m.Input.Value() != "unfinished draft" || !strings.Contains(m.commandNotice, "patch result") {
		t.Fatal("late command result disturbed chat, panel or draft")
	}
}

func TestAcceptedAgentCommandsKeepTheirOutputInChat(t *testing.T) {
	for _, input := range []string{"/plan inspect", "$review inspect", "/goal inspect"} {
		m, _ := NewModel(&statusFakeBot{})
		m.trackCommand("run", input)
		m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventInputAccepted, RunID: "run", Payload: controlruntime.MessagePayload{Content: input}})
		m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunDone, RunID: "run", Payload: controlruntime.RunResult{Output: "requested result"}})
		if m.panel != nil || m.Messages.Len() != 2 || !strings.Contains(ansi.Strip(m.Messages.Items()[1].Render(80)), "requested result") {
			t.Fatalf("%s lost agent output", input)
		}
	}
}

func TestA2ACheckRestoresAgentRowAndFullDetail(t *testing.T) {
	rt := &commandFakeBot{menus: map[string]controlruntime.CommandMenu{"/a2a": {Items: []controlruntime.CommandMenuItem{{Label: "other"}, {Label: "writer"}}}}}
	m, _ := NewModel(rt)
	m.trackCommand("run", "/a2a check writer")
	m.commandReply("connected\nendpoint details")
	item, ok := m.Suggestions.Selected()
	if !ok || item.Label != "writer" || item.Description != "connected" || m.panel != nil {
		t.Fatal("check did not update selected row")
	}
	m.handleKeyPress(tea.KeyPressMsg{Code: 'v', Text: "v"})
	if m.panel == nil || !strings.Contains(m.panel.content, "endpoint details") || m.Messages.Len() != 0 {
		t.Fatal("missing full check result")
	}
}

func TestAuthNoticeKeepsServerAndClipboardTarget(t *testing.T) {
	m, _ := NewModel(&statusFakeBot{})
	m.showCommandResult("/mcp --if-match=1 login docs", "waiting")
	url := "https://example.invalid/authorize?code=1"
	m.mcpNotice("other", "different server")
	m.mcpNotice("docs", "authorization\n"+url)
	if m.Messages.Len() != 0 || m.panel.copyText != url || !strings.Contains(m.panel.content, url) {
		t.Fatal("asynchronous link was lost")
	}
}

func TestDestructiveCommandsRequireCurrentConfirmation(t *testing.T) {
	for _, input := range []string{"/rewind turn", "/WORKTREE remove task --discard", "/tasks-stop"} {
		m, _ := NewModel(&taskActionRuntime{state: "running"})
		executed := false
		if !m.confirmCommand(input, nil, func() tea.Cmd { executed = true; return nil }) {
			t.Fatal(input)
		}
		m.handlePanelKey(tea.KeyPressMsg{Code: tea.KeyEnter})
		m.handlePanelKey(tea.KeyPressMsg{Code: tea.KeyEscape})
		if executed || m.panel != nil {
			t.Fatalf("%s not cancelled", input)
		}
		m.confirmCommand(input, nil, func() tea.Cmd { executed = true; return nil })
		m.handlePanelKey(tea.KeyPressMsg{Code: 'y', Text: "y"})
		if !executed {
			t.Fatalf("%s confirmation ignored", input)
		}
	}
}

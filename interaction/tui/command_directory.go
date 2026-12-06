package tui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	rt "nekocode/runtime"
)

type stopMenuQuery struct {
	session            string
	started, available bool
}

type stopMenuLoaded struct {
	query     *stopMenuQuery
	available bool
}

func (m *Model) inStopMenu() bool {
	if m.Suggestions.IsMenu() {
		return m.browsePage == "/" || strings.EqualFold(m.browsePage, "/help")
	}
	value := m.Input.UntrimmedValue()
	return strings.HasPrefix(value, "/") && strings.HasPrefix("/tasks-stop", value)
}

func (m *Model) startStopMenuQuery() tea.Cmd {
	q := m.stopMenu
	if q == nil {
		return nil
	}
	if !m.inStopMenu() {
		m.stopMenu = nil
		return nil
	}
	if q.started {
		return nil
	}
	q.started = true
	reader := m.Runtime.(backgroundController)
	return func() tea.Msg {
		work, err := readBatchStopWork(reader, q.session)
		return stopMenuLoaded{q, err == nil && work.available()}
	}
}

func (m *Model) applyStopMenu(msg stopMenuLoaded) {
	q := msg.query
	reader, ok := m.Runtime.(backgroundController)
	if q != m.stopMenu || !ok || q.session != reader.CurrentSessionID() {
		return
	}
	q.available = msg.available
	if !q.available || m.panel != nil || !m.inStopMenu() {
		return
	}
	if m.Suggestions.IsMenu() {
		m.loadCommandMenu(m.browsePage, true)
	} else {
		prev, ok := m.Suggestions.Selected()
		m.refreshSuggestions()
		if ok {
			m.Suggestions.SelectValue(prev.Value)
		}
	}
}

func (m *Model) commandDirectory(runtimeMenu rt.CommandMenu, prefix string) rt.CommandMenu {
	items := slices.Clone(runtimeMenu.Items)
	for i := range items {
		switch items[i].Value {
		case "/new", "/fork", "/context", "/compact", "/export":
			items[i].Submit = true
		}
	}
	add := func(value string, submit bool) {
		desc := commandDescriptions[value]
		items = append(items, rt.CommandMenuItem{Value: value, Label: value, Description: m.language.Text(desc.zh, desc.en), Submit: submit})
	}
	add("/language", false)
	if source, ok := m.Runtime.(activitySource); ok && source.SessionActivityReader() != nil {
		add("/turns", true)
	}
	observer := canObserveTasks(m.Runtime)
	if observer {
		add("/tasks", true)
	}
	// The task browser already provides per-task controls and an interactive inbox.
	if _, ok := m.Runtime.(demandController); ok && !observer {
		add("/inbox", true)
	}
	if bg, ok := m.Runtime.(backgroundController); ok && strings.HasPrefix("/tasks-stop", prefix) {
		session := bg.CurrentSessionID()
		if session != "" && (m.stopMenu == nil || m.stopMenu.session != session) {
			m.stopMenu = &stopMenuQuery{session: session}
		}
		if m.stopMenu != nil && m.stopMenu.session == session && m.stopMenu.available {
			add("/tasks-stop", true)
		}
	}
	runtimeMenu.Items = items
	runtimeMenu.Title = m.language.Text("命令目录", "Commands")
	return runtimeMenu
}

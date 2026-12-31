package taskpanel

import (
	"slices"

	tea "charm.land/bubbletea/v2"

	"nekocode/protocol"
	controlruntime "nekocode/runtime"
	"nekocode/tui/components"
)

type taskOutputWindow struct {
	sequence        int
	request         uint64
	page            controlruntime.SubagentOutputPage
	offsets         []int64
	loading         bool
	loaded          bool
	resume          bool
	endPending      bool
	requestedOffset int64
	err             string
}

type taskOutputMsg struct {
	generation, request uint64
	id                  string
	page                controlruntime.SubagentOutputPage
	err                 error
}

func (m *Model) loadTaskOutput(offset int64) tea.Cmd {
	s, d := m.overlay, m.overlay.detail
	reader, ok := m.Runtime.(controlruntime.SubagentOutputReader)
	if !ok || d == nil || d.output == nil {
		return nil
	}
	out := d.output
	d.outputRequest++
	out.request = d.outputRequest
	out.loading = true
	out.resume = false
	out.requestedOffset = offset
	generation, request, parent, id, sequence := s.generation, out.request, m.taskParentSession(), d.id, out.sequence
	return func() tea.Msg {
		page, err := reader.SubagentToolOutput(parent, id, sequence, offset)
		return taskOutputMsg{generation, request, id, page, err}
	}
}

func (m *Model) handleTaskOutput(response taskOutputMsg) tea.Cmd {
	s := m.overlay
	d := s.detail
	if !s.open || response.generation != s.generation || d == nil || d.id != response.id || d.inspector == nil || d.output == nil || response.request != d.output.request {
		return nil
	}
	out := d.output
	out.loading = false
	if response.err != nil {
		out.err = response.err.Error()
		return nil
	}
	previous := out.page.Offset
	scroll := 0
	if out.loaded && response.page.Offset == previous {
		scroll = d.inspector.ScrollY()
	}
	// A backward seek can land on a page we skipped with End. Keep only
	// earlier offsets so another Page Up cannot jump forward again.
	i, _ := slices.BinarySearch(out.offsets, response.page.Offset)
	out.offsets = append(out.offsets[:i], response.page.Offset)
	out.err = ""
	out.loaded = true
	out.page = response.page
	m.renderTaskInspector()
	if response.page.Offset < previous || d.inspectorFollow {
		d.inspector.ScrollToBottom()
	} else {
		d.inspector.ScrollBy(scroll)
	}
	if out.endPending {
		if out.page.HasMore {
			return m.loadTaskOutput(max(0, out.page.Total-protocol.SubagentOutputPageBytes))
		}
		out.endPending = false
	}
	return nil
}

func (m *Model) renderTaskInspector() {
	d := m.overlay.detail
	if d == nil || d.inspectedEntry == nil {
		return
	}
	entry := d.inspectedEntry
	content := entry.content
	if d.output != nil && d.output.loaded {
		content = d.output.page.Content
	}
	showArgs := d.output == nil || d.output.page.Offset == 0
	paged := d.output != nil && (d.output.page.Offset > 0 || d.output.page.HasMore)
	d.inspector = components.ToolInspectorList(components.ToolInspector{
		Name:                  entry.call.Name,
		ID:                    entry.call.ID,
		Args:                  entry.call.Arguments,
		Content:               content,
		Reasoning:             entry.reasoning,
		ReasoningBeforeOutput: paged,
		Failed:                entry.isError,
		ShowArgs:              showArgs,
		Language:              m.language,
	})
	m.resizeTasks()
}

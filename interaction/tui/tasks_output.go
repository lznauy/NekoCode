package tui

import (
	"bytes"
	"encoding/json"
	"slices"

	"nekocode/interaction/tui/components"
	"nekocode/interaction/tui/components/block"
	"nekocode/interaction/tui/components/message"
	"nekocode/interaction/tui/styles"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"

	tea "charm.land/bubbletea/v2"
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
	id, key             string
	page                controlruntime.SubagentOutputPage
	err                 error
}

func (m *Model) loadTaskOutput(offset int64) tea.Cmd {
	s, d := m.tasks, m.tasks.detail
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
	generation, request, parent, id, key, sequence := s.generation, out.request, m.taskParentSession(), d.id, d.inspectedKey, out.sequence
	return func() tea.Msg {
		page, err := reader.SubagentToolOutput(parent, id, sequence, offset)
		return taskOutputMsg{generation, request, id, key, page, err}
	}
}

func (m *Model) handleTaskOutputMessage(msg tea.Msg) (bool, tea.Cmd) {
	response, ok := msg.(taskOutputMsg)
	if !ok {
		return false, nil
	}
	s := m.tasks
	d := s.detail
	if !s.open || response.generation != s.generation || d == nil || d.id != response.id || d.inspector == nil || d.inspectedKey != response.key || d.output == nil || response.request != d.output.request {
		return true, nil
	}
	out := d.output
	out.loading = false
	if response.err != nil {
		out.err = response.err.Error()
		return true, nil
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
			return true, m.loadTaskOutput(max(0, out.page.Total-protocol.SubagentOutputPageBytes))
		}
		out.endPending = false
	}
	return true, nil
}

func (m *Model) renderTaskInspector() {
	d := m.tasks.detail
	if d == nil || d.inspectedEntry == nil {
		return
	}
	entry := d.inspectedEntry
	content := entry.result.Content
	if d.output != nil && d.output.loaded {
		content = d.output.page.Content
	}
	d.inspector = toolInspectorList(entry.call.Name, entry.call.ID, entry.call.Arguments, content, entry.result.IsError, d.output == nil || d.output.page.Offset == 0, m.language.Text("参数", "Arguments"))
	m.resizeTasks()
}

func toolInspectorList(name, id, args, content string, failed, showArgs bool, argsLabel string) *components.List {
	sty := styles.DefaultStyles()
	var items []components.Item
	if showArgs {
		formatted := args
		var pretty bytes.Buffer
		if json.Indent(&pretty, []byte(args), "", "  ") == nil {
			formatted = pretty.String()
		}
		parameters := message.NewAssistantMessageItem(&sty, "")
		parameters.SetBlocks([]block.ContentBlock{{Type: block.BlockTool, ToolName: argsLabel, Content: formatted, Done: true, FullOutput: true}})
		items = append(items, parameters)
	}
	tool := message.NewAssistantMessageItem(&sty, "")
	toolBlock := block.NewTool(name, id, args)
	toolBlock.Content, toolBlock.Done, toolBlock.IsError, toolBlock.FullOutput = content, true, failed, true
	tool.SetBlocks([]block.ContentBlock{toolBlock})
	list := components.NewList(append(items, tool)...)
	list.SetGap(1)
	return list
}

func (m *Model) refreshTaskInspector() tea.Cmd {
	d := m.tasks.detail
	if d == nil || d.inspector == nil || d.inspectedEntry == nil || d.output != nil {
		return nil
	}
	old := d.inspectedEntry
	next := *old
	found := false
	for _, entry := range d.entries {
		if entry.key == d.inspectedKey {
			next, found = entry, true
			break
		}
	}
	if !found && d.process != nil {
		for _, call := range d.process.calls {
			if call.entry.key == d.inspectedKey {
				next, found = call.entry, true
				break
			}
		}
	}
	if !found && old.call != nil {
		call, result := d.findToolSnapshot(d.visibleRecords(), *old.call)
		next.call, next.result = &call, result
	}
	if old.result.Content != next.result.Content || old.result.IsError != next.result.IsError || old.result.OutputPath != next.result.OutputPath || old.result.Sequence != next.result.Sequence || old.call.Arguments != next.call.Arguments {
		follow := d.inspectorFollow && d.inspector.AtBottom()
		index, line := d.inspector.ViewportAnchor()
		d.inspectedEntry = &next
		m.renderTaskInspector()
		if follow {
			d.inspector.ScrollToBottom()
		} else {
			d.inspector.RestoreViewportAnchor(index, line)
		}
	}
	if next.result.OutputPath != "" && next.result.Sequence > 0 {
		if _, ok := m.Runtime.(controlruntime.SubagentOutputReader); ok {
			d.output = &taskOutputWindow{sequence: next.result.Sequence, offsets: []int64{0}}
			return m.loadTaskOutput(0)
		}
	}
	return nil
}

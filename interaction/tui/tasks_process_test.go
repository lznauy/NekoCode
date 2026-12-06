package tui

import (
	"fmt"
	"nekocode/protocol"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	controlruntime "nekocode/runtime"
)

func processKey(m *Model, key string) tea.Cmd {
	code := map[string]rune{"up": tea.KeyUp, "down": tea.KeyDown, "pgup": tea.KeyPgUp, "pgdown": tea.KeyPgDown, "home": tea.KeyHome, "end": tea.KeyEnd, "enter": tea.KeyEnter, "esc": tea.KeyEscape}[key]
	if code != 0 {
		return m.handleTaskKey(tea.KeyPressMsg{Code: code})
	}
	return m.handleTaskKey(tea.KeyPressMsg{Code: []rune(key)[0], Text: key})
}
func processEvent(m *Model, kind controlruntime.EventType, payload controlruntime.ToolPayload) {
	s := m.tasks
	d := s.detail
	m.handleTaskMessage(taskEventMsg{generation: s.generation, request: s.streamRequest, id: d.id, ok: true, event: controlruntime.Event{Type: kind, Payload: payload}})
	m.handleTaskMessage(taskFrameMsg{generation: s.generation, request: s.streamRequest, id: d.id})
}
func TestTaskProcessIsSeparateSelectablePage(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.tasks.detail
	d.list.ScrollToTop()
	original := d.list
	index, line := d.list.ViewportAnchor()
	entries := len(d.entries)
	processKey(m, "p")
	p := d.process
	if p == nil || p.list == original || len(d.entries) != entries {
		t.Fatal("process replaced the overview")
	}
	if !p.follow || p.selected != "shell-1" {
		t.Fatalf("initial selection=%q follow=%v", p.selected, p.follow)
	}
	view := ansi.Strip(m.taskPanelView(90, 28))
	if !strings.Contains(view, "执行过程") || !strings.Contains(view, "›") || !strings.Contains(view, "↑↓ 选择") {
		t.Fatalf("missing process navigation: %s", view)
	}
	processKey(m, "up")
	if p.follow || p.selected != "read-1" {
		t.Fatal("Up did not select previous call and pause")
	}
	selected := p.selected
	anchor, offset := p.list.ViewportAnchor()
	processKey(m, "enter")
	if d.inspector == nil || d.inspectedEntry.call.ID != selected {
		t.Fatal("Enter opened a different call")
	}
	processKey(m, "esc")
	gotAnchor, gotOffset := p.list.ViewportAnchor()
	if d.inspector != nil || d.process != p || p.selected != selected || anchor != gotAnchor || offset != gotOffset {
		t.Fatal("Esc lost process selection/position")
	}
	processKey(m, "esc")
	gotIndex, gotLine := d.list.ViewportAnchor()
	if d.process != nil || d.showProcess || d.list != original || index != gotIndex || line != gotLine {
		t.Fatal("Esc lost overview position")
	}
}
func TestPausedTaskProcessKeepsSelectionAndUpdatesLiveOutput(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.tasks.detail
	processKey(m, "p")
	p := d.process
	processKey(m, "up")
	selected := p.selected
	processEvent(m, controlruntime.EventToolStarted, controlruntime.ToolPayload{CallID: "new-call", ToolName: "shell", Args: `{"command":"git diff"}`})
	if p.selected != selected || p.follow || p.unread != 1 {
		t.Fatalf("new event stole selection: selected=%q unread=%d", p.selected, p.unread)
	}
	processKey(m, "end")
	if !p.follow || p.selected != "new-call" || p.unread != 0 {
		t.Fatal("End did not resume latest")
	}
	processKey(m, "enter")
	if p.follow || d.inspectedEntry.call.ID != "new-call" {
		t.Fatal("inspection failed to pin selected call")
	}
	processEvent(m, controlruntime.EventToolPreview, controlruntime.ToolPayload{CallID: "new-call", ToolName: "shell", Preview: "LIVE_PROGRESS_SENTINEL"})
	if !strings.Contains(ansi.Strip(d.inspector.Render()), "LIVE_PROGRESS_SENTINEL") {
		t.Fatal("selected inspector stopped updating")
	}
	processEvent(m, controlruntime.EventToolStarted, controlruntime.ToolPayload{CallID: "newer", ToolName: "read", Args: `{"path":"new.go"}`})
	if d.inspectedEntry.call.ID != "new-call" || p.selected != "new-call" {
		t.Fatal("new call stole inspector focus")
	}
	processKey(m, "esc")
	if d.process != p || p.selected != "new-call" || p.unread != 1 {
		t.Fatal("inspector return lost selection or unread count")
	}
}
func TestTaskProcessPagingSelectionAndStableIDs(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.tasks.detail
	d.page.Records = nil
	d.tools = map[string]liveTaskTool{}
	d.liveOrder = nil
	for i := 0; i < 80; i++ {
		d.page.Records = append(d.page.Records, controlruntime.SubagentRecord{Sequence: i + 1, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{{ID: fmt.Sprintf("call-%02d", i), Name: "read", Arguments: `{"path":"fixture.go"}`}}})
	}
	processKey(m, "p")
	p := d.process
	processKey(m, "pgup")
	if p.selected == "call-79" || p.follow {
		t.Fatal("PageUp did not move selection")
	}
	processKey(m, "home")
	if p.selected != "call-00" || p.list.ScrollY() != 0 {
		t.Fatal("Home did not select oldest")
	}
	processKey(m, "pgdown")
	if p.selected == "call-00" || p.follow {
		t.Fatal("PageDown did not move selection")
	}
	selected := p.selected
	processKey(m, "enter")
	processKey(m, "esc")
	if p.selected != selected {
		t.Fatal("selection was tracked by changing index")
	}
	processKey(m, "end")
	if p.selected != "call-79" || !p.follow {
		t.Fatal("End lost newest call")
	}
	for _, size := range [][2]int{{40, 16}, {100, 35}} {
		m.taskPanelView(size[0], size[1])
		if p.selected != "call-79" {
			t.Fatal("resize lost selected ID")
		}
	}
}
func TestProcessInspectorPausesScrollingButKeepsReceivingOutput(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.tasks.detail
	processKey(m, "p")
	processEvent(m, controlruntime.EventToolPreview, controlruntime.ToolPayload{CallID: "shell-1", ToolName: "shell", Preview: strings.Repeat("line of output\n", 100)})
	processKey(m, "enter")
	processKey(m, "end")
	processEvent(m, controlruntime.EventToolPreview, controlruntime.ToolPayload{CallID: "shell-1", ToolName: "shell", Preview: strings.Repeat("line of output\n", 100) + "LATEST_OUTPUT_SENTINEL"})
	if !strings.Contains(ansi.Strip(d.inspector.Render()), "LATEST_OUTPUT_SENTINEL") {
		t.Fatal("End did not follow live output")
	}
	processKey(m, "home")
	index, line := d.inspector.ViewportAnchor()
	processEvent(m, controlruntime.EventToolPreview, controlruntime.ToolPayload{CallID: "shell-1", ToolName: "shell", Preview: strings.Repeat("line of output\n", 150) + "NEW_TAIL"})
	nextIndex, nextLine := d.inspector.ViewportAnchor()
	if index != nextIndex || line != nextLine || d.inspectorFollow {
		t.Fatal("live output interrupted history reading")
	}
	if !strings.Contains(d.inspectedEntry.result.Content, "NEW_TAIL") {
		t.Fatal("paused inspector did not receive new output")
	}
}
func TestTaskProcessHomeLoadsOlderCallsWithoutLosingNewerCalls(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.tasks.detail
	d.page = controlruntime.SubagentHistoryPage{Before: 100, End: 200, Total: 200, HasMore: true, Records: []controlruntime.SubagentRecord{{Sequence: 150, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{{ID: "newer", Name: "read"}}}}}
	d.loadedCursor = 200
	d.cursors = []int{200}
	d.tools = map[string]liveTaskTool{}
	d.liveOrder = nil
	processKey(m, "p")
	p := d.process
	cmd := processKey(m, "home")
	if cmd == nil {
		t.Fatal("Home did not request earlier history")
	}
	reply := cmd().(taskHistoryMsg)
	reply.page = controlruntime.SubagentHistoryPage{Before: 1, End: 99, Total: 200, Records: []controlruntime.SubagentRecord{{Sequence: 1, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{{ID: "oldest", Name: "grep"}}}}}
	m.handleTaskMessage(reply)
	if len(p.calls) != 2 || p.selected != "oldest" || p.unread != 0 || p.seekOldest {
		t.Fatalf("incorrect historical merge: selected=%q calls=%d unread=%d", p.selected, len(p.calls), p.unread)
	}
	processKey(m, "end")
	if p.selected != "newer" {
		t.Fatal("historical read discarded newer calls")
	}
}

func TestTaskProcessHomeAtOldestStillCountsNewCalls(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	processKey(m, "p")
	d := m.tasks.detail
	d.page.HasMore = false
	processKey(m, "home")
	selected := d.process.selected
	processEvent(m, controlruntime.EventToolStarted, controlruntime.ToolPayload{CallID: "after-home", ToolName: "shell", Args: `{}`})
	if d.process.seekOldest || d.process.unread != 1 || d.process.selected != selected {
		t.Fatalf("Home suppressed live notifications: seek=%v unread=%d selected=%q", d.process.seekOldest, d.process.unread, d.process.selected)
	}
}

func TestTaskProcessPreservesLiveExecutionEvidence(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	processKey(m, "p")
	processEvent(m, controlruntime.EventToolStarted, controlruntime.ToolPayload{CallID: "duration-call", ToolName: "shell", Args: `{}`})
	evidence := protocol.ToolEvidence{Schema: 1, Executions: []protocol.ExecutionReceipt{{StartedAt: 1000000000, EndedAt: 2500000000}}}
	processEvent(m, controlruntime.EventToolCompleted, controlruntime.ToolPayload{CallID: "duration-call", ToolName: "shell", Output: "done", Evidence: evidence})
	// Later payloads may omit receipts; they must not erase the final evidence.
	evidence.Executions[0].EndedAt = 99000000000
	processEvent(m, controlruntime.EventToolPreview, controlruntime.ToolPayload{CallID: "duration-call", ToolName: "shell", Preview: "done"})
	for _, c := range m.tasks.detail.process.calls {
		if c.entry.call.ID == "duration-call" {
			if c.duration != "1.5s" {
				t.Fatalf("duration evidence dropped or aliased: %q", c.duration)
			}
			return
		}
	}
	t.Fatal("call absent")
}

func TestTaskProcessCanNavigatePastPageWithoutToolCalls(t *testing.T) {
	for _, key := range []string{"home", "up", "pgup"} {
		t.Run(key, func(t *testing.T) {
			m := openedTaskModel(t)
			openTestDetail(m)
			d := m.tasks.detail
			d.page = controlruntime.SubagentHistoryPage{Before: 100, End: 100, Total: 100, HasMore: true, Records: []controlruntime.SubagentRecord{{Sequence: 100, Role: "assistant", Content: "done"}}}
			d.tools = nil
			d.liveOrder = nil
			processKey(m, "p")
			cmd := processKey(m, key)
			if cmd == nil {
				t.Fatal("no earlier history requested")
			}
			reply := cmd().(taskHistoryMsg)
			if reply.before != 100 {
				t.Fatalf("requested cursor %d, want 100", reply.before)
			}
			reply.page = controlruntime.SubagentHistoryPage{Before: 1, End: 99, Total: 100, Records: []controlruntime.SubagentRecord{{Sequence: 1, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{{ID: "first", Name: "read"}}}}}
			m.handleTaskMessage(reply)
			if d.process.selected != "first" || d.process.follow {
				t.Fatalf("selected=%q follow=%t", d.process.selected, d.process.follow)
			}
		})
	}
}

func TestTaskProcessDownOnOnlyCallDoesNotReadOlderHistory(t *testing.T) {
	for _, key := range []string{"down", "pgdown"} {
		t.Run(key, func(t *testing.T) {
			m := openedTaskModel(t)
			openTestDetail(m)
			d := m.tasks.detail
			d.page = controlruntime.SubagentHistoryPage{Before: 2, End: 2, Total: 2, HasMore: true, Records: []controlruntime.SubagentRecord{
				{Sequence: 2, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{{ID: "only", Name: "read"}}},
			}}
			processKey(m, "p")
			if cmd := processKey(m, key); cmd != nil || d.loading || d.process.selected != "only" {
				t.Fatalf("%s unexpectedly requested history, selected=%q", key, d.process.selected)
			}
		})
	}
}

func TestTaskProcessHomeReplyRespectsSubsequentSelection(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.tasks.detail
	d.page.Before, d.page.HasMore = 2, true
	d.page.Records = d.page.Records[1:]
	d.fullPromptLoaded = true
	processKey(m, "p")
	load := processKey(m, "home")
	if load == nil {
		t.Fatal("expected Home to request earlier history")
	}
	processKey(m, "down")
	selected := d.process.selected
	reply := load().(taskHistoryMsg)
	reply.page = controlruntime.SubagentHistoryPage{Before: 1, End: 1, Total: 4, Records: []controlruntime.SubagentRecord{
		{Sequence: 1, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{{ID: "oldest", Name: "read"}}},
	}}
	m.handleTaskMessage(reply)
	if d.process.selected != selected {
		t.Fatalf("late Home response moved selection from %q to %q", selected, d.process.selected)
	}
}

func TestTaskProcessCrossPageHeaderPrecedesLaterCalls(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.tasks.detail
	d.page = controlruntime.SubagentHistoryPage{Before: 3, End: 4, Total: 4, HasMore: true, Records: append([]controlruntime.SubagentRecord{
		{ContextOnly: true, Role: "assistant", ToolCalls: taskTestHistory().Records[1].ToolCalls},
	}, taskTestHistory().Records[2:]...)}
	processKey(m, "p")
	p := d.process
	if p.calls[0].entry.call.ID != "read-1" || p.selected != "shell-1" {
		t.Fatalf("first=%s latest=%s", p.calls[0].entry.call.ID, p.selected)
	}
}

func TestTaskProcessFullCachePagesInBothDirections(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.tasks.detail
	d.fullPromptLoaded = true
	total := taskProcessCacheLimit + 1
	record := func(seq int) controlruntime.SubagentRecord {
		return controlruntime.SubagentRecord{Sequence: seq, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{{ID: fmt.Sprint(seq), Name: "read"}}}
	}
	d.page = controlruntime.SubagentHistoryPage{Before: total, End: total, Total: total, HasMore: true, Records: []controlruntime.SubagentRecord{record(total)}}
	processKey(m, "p")
	p := d.process
	for seq := total - 1; seq >= 2; seq-- {
		call := record(seq).ToolCalls[0]
		p.calls = append(p.calls, taskProcessCall{entry: taskEntry{key: "process:" + call.ID, call: &call}, sequence: seq})
	}
	d.page = controlruntime.SubagentHistoryPage{Before: 2, End: 2, Total: total, HasMore: true, Records: []controlruntime.SubagentRecord{record(2)}}
	d.cursors = []int{0, 3}
	d.loadedCursor = 3
	m.rebuildTaskProcess()
	p.selected = "2"
	older := processKey(m, "up")
	if older == nil {
		t.Fatal("missing older request")
	}
	reply := older().(taskHistoryMsg)
	reply.page = controlruntime.SubagentHistoryPage{Before: 1, End: 1, Total: total, Records: []controlruntime.SubagentRecord{record(1)}}
	m.handleTaskMessage(reply)
	processKey(m, "up")
	if p.selected != "1" || len(p.calls) != taskProcessCacheLimit {
		t.Fatalf("older selection=%s cache=%d", p.selected, len(p.calls))
	}
	p.selected = fmt.Sprint(total - 1)
	newer := processKey(m, "down")
	if newer == nil {
		t.Fatal("missing request for evicted newer call")
	}
	reply = newer().(taskHistoryMsg)
	if reply.before != 0 {
		t.Fatalf("newer cursor=%d", reply.before)
	}
	reply.page = controlruntime.SubagentHistoryPage{Before: total, End: total, Total: total, HasMore: true, Records: []controlruntime.SubagentRecord{record(total)}}
	m.handleTaskMessage(reply)
	processKey(m, "down")
	if p.selected != fmt.Sprint(total) || len(p.calls) != taskProcessCacheLimit {
		t.Fatalf("newer selection=%s cache=%d", p.selected, len(p.calls))
	}
}

func TestTaskProcessEmptyCompletionReplacesLivePreview(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	processKey(m, "p")
	processEvent(m, controlruntime.EventToolPreview, controlruntime.ToolPayload{CallID: "shell-1", ToolName: "shell", Preview: "working..."})
	processEvent(m, controlruntime.EventToolBlocked, controlruntime.ToolPayload{CallID: "shell-1", ToolName: "shell"})
	p := m.tasks.detail.process
	call := p.calls[len(p.calls)-1]
	if !call.done || !call.entry.result.IsError || call.entry.result.Content != "" {
		t.Fatalf("done=%v error=%v output=%q", call.done, call.entry.result.IsError, call.entry.result.Content)
	}
}

func TestTaskProcessSavedResultSurvivesReplayedCompletion(t *testing.T) {
	for _, pagedAway := range []bool{false, true} {
		t.Run(fmt.Sprintf("pagedAway=%t", pagedAway), func(t *testing.T) {
			m := openedTaskModel(t)
			openTestDetail(m)
			processKey(m, "p")
			d := m.tasks.detail
			if pagedAway {
				page := controlruntime.SubagentHistoryPage{Before: 1, End: 1, Total: 4, Records: taskTestHistory().Records[:1]}
				m.handleTaskMessage(taskHistoryMsg{generation: m.tasks.generation, request: d.request, id: d.id, before: 2, page: page})
			}
			processEvent(m, controlruntime.EventToolCompleted, controlruntime.ToolPayload{CallID: "read-1", ToolName: "read", Output: "event preview", IsError: true})
			for _, c := range d.process.calls {
				if c.entry.call.ID == "read-1" {
					if c.entry.result.IsError || c.entry.result.Content != taskTestHistory().Records[2].Content {
						t.Fatalf("saved result replaced by replay: %+v", c.entry.result)
					}
					return
				}
			}
			t.Fatal("saved call missing")
		})
	}
}

func TestTaskProcessingInspectorOpensDisplayedTool(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.tasks.detail
	d.page.Records[3].ToolCalls = append(d.page.Records[3].ToolCalls, controlruntime.SubagentToolCall{ID: "internal", Name: "nekocode_submit_result"})
	m.rebuildTaskDetail()
	m.inspectVisibleTaskTool()
	if d.inspectedEntry == nil || d.inspectedEntry.call.ID != "shell-1" {
		t.Fatalf("unexpected selected entry: %+v", d.inspectedEntry)
	}
}

func TestToolActivityRowsFitAndAlign(t *testing.T) {
	rows := []taskProcessRow{
		{number: 1, name: "task_submit", args: "检查 Git 改动", status: "已返回", selected: true},
		{number: 102, name: "read", args: "README.md", status: "错误", failed: true},
	}
	for _, width := range []int{24, 53, 54, 90} {
		argCol := -1
		for _, row := range rows {
			view := ansi.Strip(row.Render(width))
			lines := strings.Split(view, "\n")
			if len(lines) != row.Height(width) {
				t.Fatalf("wrong height: %q", view)
			}
			for _, line := range lines {
				if ansi.StringWidth(line) != width {
					t.Fatalf("width %d: %q", width, view)
				}
			}
			if !strings.HasSuffix(lines[0], row.status) {
				t.Fatalf("missing status: %q", view)
			}
			left, _, found := strings.Cut(lines[len(lines)-1], row.args)
			if !found || argCol >= 0 && ansi.StringWidth(left) != argCol {
				t.Fatalf("unaligned arguments at width %d: %q", width, view)
			}
			argCol = ansi.StringWidth(left)
		}
	}
}

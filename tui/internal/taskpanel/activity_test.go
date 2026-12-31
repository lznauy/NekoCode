package taskpanel

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

func processKey(m *Model, key string) tea.Cmd {
	code := map[string]rune{"up": tea.KeyUp, "down": tea.KeyDown, "pgup": tea.KeyPgUp, "pgdown": tea.KeyPgDown, "home": tea.KeyHome, "end": tea.KeyEnd, "enter": tea.KeyEnter, "esc": tea.KeyEscape}[key]
	if code != 0 {
		return m.Key(tea.KeyPressMsg{Code: code})
	}
	return m.Key(tea.KeyPressMsg{Code: []rune(key)[0], Text: key})
}

func processEvent(m *Model, kind controlruntime.EventType, payload controlruntime.ToolPayload) {
	s := m.overlay
	d := s.detail
	m.Update(taskEventMsg{generation: s.generation, request: s.streamRequest, id: d.id, ok: true, event: controlruntime.Event{Type: kind, Payload: payload}})
	m.Update(taskFrameMsg{generation: s.generation, request: s.streamRequest, id: d.id})
}

func TestTaskProcessIsSeparateSelectablePage(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	d.list.ScrollToTop()
	original := d.list
	index, line := d.list.ViewportAnchor()
	entries := len(d.entries)
	processKey(m, "p")
	p := d.process
	if p == nil || d.list != original || len(d.entries) != entries {
		t.Fatal("process replaced the overview")
	}
	if !p.follow || p.selected != "shell-1" {
		t.Fatalf("initial selection=%q follow=%v", p.selected, p.follow)
	}
	view := ansi.Strip(m.View(90, 28))
	if !strings.Contains(view, "执行过程") || !strings.Contains(view, "›") || !strings.Contains(view, "↑↓ 选择") {
		t.Fatalf("missing process navigation: %s", view)
	}
	processKey(m, "up")
	if p.follow || p.selected != "read-1" {
		t.Fatal("Up did not select previous call and pause")
	}
	selected := p.selected
	before := ansi.Strip(m.View(90, 28))
	processKey(m, "enter")
	if d.inspector == nil || d.inspectedEntry.call.ID != selected {
		t.Fatal("Enter opened a different call")
	}
	d.err = "history temporarily unavailable"
	if view := ansi.Strip(m.View(90, 28)); strings.Contains(view, d.err) {
		t.Errorf("history retry prompt replaced the tool inspector status: %s", view)
	}
	processKey(m, "esc")
	if view := ansi.Strip(m.View(90, 28)); !strings.Contains(view, d.err) || !strings.Contains(view, "r 重试") {
		t.Errorf("activity lost the history retry action: %s", view)
	}
	d.err = ""
	after := ansi.Strip(m.View(90, 28))
	if d.inspector != nil || d.process != p || p.selected != selected || before != after {
		t.Fatal("Esc lost process selection/position")
	}
	processKey(m, "esc")
	gotIndex, gotLine := d.list.ViewportAnchor()
	if d.process != nil || d.list != original || index != gotIndex || line != gotLine {
		t.Fatal("Esc lost overview position")
	}
}

func TestPausedTaskProcessKeepsSelectionAndUpdatesLiveOutput(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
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
	d := m.overlay.detail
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
	m.View(80, 24)
	if p.selected != "call-00" || p.first != 0 {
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
	for _, size := range [][2]int{{40, 16}, {100, 35}, {32, 10}} {
		view := ansi.Strip(m.View(size[0], size[1]))
		fields := strings.Join(strings.Fields(view), " ")
		if p.selected != "call-79" || !strings.Contains(fields, "› 80 read") || strings.Count(fields, "›") != 1 {
			t.Fatalf("resize hid the selected call (%v): %s", size, view)
		}
	}
	processKey(m, "up")
	body := ansi.Strip(m.taskProcessBody(d, 48, 8))
	first := p.first
	processEvent(m, controlruntime.EventToolStarted, controlruntime.ToolPayload{CallID: "later", ToolName: "read"})
	if got := ansi.Strip(m.taskProcessBody(d, 48, 8)); first != p.first || got != body || p.unread != 1 {
		t.Fatalf("a new call moved the paused window: first=%d now=%d unread=%d", first, p.first, p.unread)
	}
}

func TestProcessInspectorPausesScrollingButKeepsReceivingOutput(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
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
	if !strings.Contains(d.inspectedEntry.content, "NEW_TAIL") {
		t.Fatal("paused inspector did not receive new output")
	}
}

func TestTaskProcessHomeLoadsOlderCallsWithoutLosingNewerCalls(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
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
	m.Update(reply)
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
	d := m.overlay.detail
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
	// A delayed preview can carry an older copy of the receipt and arguments.
	processEvent(m, controlruntime.EventToolPreview, controlruntime.ToolPayload{CallID: "duration-call", ToolName: "shell", Args: "stale", Preview: "working", Evidence: evidence})
	for _, c := range m.overlay.detail.process.calls {
		if c.call.ID == "duration-call" {
			if c.duration != "1.5s" || c.call.Arguments != "{}" || c.content != "done" {
				t.Fatalf("late preview changed completion: duration=%q args=%q output=%q", c.duration, c.call.Arguments, c.content)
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
			d := m.overlay.detail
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
			m.Update(reply)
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
			d := m.overlay.detail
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
	d := m.overlay.detail
	d.page.Before, d.page.HasMore = 2, true
	d.page.Records = d.page.Records[1:]
	d.fullPrompt = new("")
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
	m.Update(reply)
	if d.process.selected != selected {
		t.Fatalf("late Home response moved selection from %q to %q", selected, d.process.selected)
	}
}

func TestTaskProcessCrossPageHeaderPrecedesLaterCalls(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	d.page = controlruntime.SubagentHistoryPage{Before: 3, End: 4, Total: 4, HasMore: true, Records: append([]controlruntime.SubagentRecord{
		{ContextOnly: true, Role: "assistant", ToolCalls: taskTestHistory().Records[1].ToolCalls},
	}, taskTestHistory().Records[2:]...)}
	processKey(m, "p")
	p := d.process
	if p.calls[0].call.ID != "read-1" || p.selected != "shell-1" {
		t.Fatalf("first=%s latest=%s", p.calls[0].call.ID, p.selected)
	}
}

func TestTaskProcessFullCachePagesInBothDirections(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	d.fullPrompt = new("")
	total := taskProcessCacheLimit + 1
	record := func(seq int) controlruntime.SubagentRecord {
		return controlruntime.SubagentRecord{Sequence: seq, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{{ID: fmt.Sprint(seq), Name: "read"}}}
	}
	d.page = controlruntime.SubagentHistoryPage{Before: total, End: total, Total: total, HasMore: true, Records: []controlruntime.SubagentRecord{record(total)}}
	processKey(m, "p")
	p := d.process
	for seq := total - 1; seq >= 2; seq-- {
		call := record(seq).ToolCalls[0]
		p.calls = append(p.calls, taskProcessCall{liveTaskTool: liveTaskTool{call: call}, sequence: seq})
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
	m.Update(reply)
	processKey(m, "up")
	if p.selected != "1" || len(p.calls) != taskProcessCacheLimit {
		t.Fatalf("older selection=%s cache=%d", p.selected, len(p.calls))
	}
	// Pause at the far end of a full cache. A new live call can be
	// evicted on each frame while older records remain on screen.
	selected := p.selected
	live := controlruntime.ToolPayload{CallID: fmt.Sprint(total + 1), ToolName: "read"}
	for _, kind := range []controlruntime.EventType{controlruntime.EventToolStarted, controlruntime.EventToolPreview, controlruntime.EventToolCompleted} {
		processEvent(m, kind, live)
	}
	if p.unread != 1 || p.selected != selected || len(p.calls) != taskProcessCacheLimit {
		t.Fatalf("one live call changed the paused window: unread=%d selected=%q", p.unread, p.selected)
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
	// The next poll includes the live call and a call missed by the stream.
	reply.page = controlruntime.SubagentHistoryPage{Before: total, End: total + 3, Total: total + 3, HasMore: true, Records: []controlruntime.SubagentRecord{
		record(total), record(total + 1), {Sequence: total + 2, Role: "tool", ToolCallID: live.CallID}, record(total + 3),
	}}
	m.Update(reply)
	m.rebuildTaskProcess()
	if p.unread != 2 {
		t.Fatalf("wanted one live and one polled call, unread=%d", p.unread)
	}
	processKey(m, "down")
	if p.selected != fmt.Sprint(total) || len(p.calls) != taskProcessCacheLimit {
		t.Fatalf("newer selection=%s cache=%d", p.selected, len(p.calls))
	}
}

func TestTaskProcessTrimKeepsSelectionAtEitherEdge(t *testing.T) {
	const extra = 100
	for _, older := range []bool{false, true} {
		p := taskProcessPage{browsingOlder: older, calls: make([]taskProcessCall, taskProcessCacheLimit+extra)}
		for i := range p.calls {
			p.calls[i].call.ID, p.calls[i].sequence = fmt.Sprint(i), i
		}
		pin, edge := extra/2, 0
		if older {
			pin, edge = taskProcessCacheLimit+extra/2, taskProcessCacheLimit-1
		}
		p.selected = p.calls[pin].call.ID
		p.trimCalls()
		if len(p.calls) != taskProcessCacheLimit || p.calls[edge].call.ID != p.selected {
			t.Fatalf("older=%t: lost selected call %s at edge %d", older, p.selected, edge)
		}
		for i := 1; i < len(p.calls); i++ {
			if p.calls[i-1].sequence >= p.calls[i].sequence {
				t.Fatalf("older=%t: duplicate or reordered calls at %d", older, i)
			}
		}
	}
}

func TestTaskProcessEmptyCompletionReplacesLivePreview(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	processKey(m, "p")
	processEvent(m, controlruntime.EventToolPreview, controlruntime.ToolPayload{CallID: "shell-1", ToolName: "shell", Preview: "working..."})
	processEvent(m, controlruntime.EventToolBlocked, controlruntime.ToolPayload{CallID: "shell-1", ToolName: "shell"})
	p := m.overlay.detail.process
	call := p.calls[len(p.calls)-1]
	if !call.done || !call.isError || call.content != "" {
		t.Fatalf("done=%v error=%v output=%q", call.done, call.isError, call.content)
	}
}

func TestTaskProcessSavedResultSurvivesReplayedCompletion(t *testing.T) {
	for _, pagedAway := range []bool{false, true} {
		t.Run(fmt.Sprintf("pagedAway=%t", pagedAway), func(t *testing.T) {
			m := openedTaskModel(t)
			openTestDetail(m)
			processKey(m, "p")
			d := m.overlay.detail
			if pagedAway {
				page := controlruntime.SubagentHistoryPage{Before: 1, End: 1, Total: 4, Records: taskTestHistory().Records[:1]}
				m.Update(taskHistoryMsg{generation: m.overlay.generation, request: d.request, id: d.id, before: 2, page: page})
			}
			processEvent(m, controlruntime.EventToolCompleted, controlruntime.ToolPayload{CallID: "read-1", ToolName: "read", Output: "event preview", IsError: true})
			for _, c := range d.process.calls {
				if c.call.ID == "read-1" {
					if c.isError || c.content != taskTestHistory().Records[2].Content {
						t.Fatalf("saved result replaced by replay: %+v", c)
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
	d := m.overlay.detail
	d.page.Records[3].ToolCalls = append(d.page.Records[3].ToolCalls, controlruntime.SubagentToolCall{ID: "internal", Name: "nekocode_submit_result"})
	m.rebuildTaskDetail()
	processKey(m, "p")
	processKey(m, "enter")
	if d.inspectedEntry == nil || d.inspectedEntry.call.ID != "shell-1" {
		t.Fatalf("unexpected selected entry: %+v", d.inspectedEntry)
	}
}

func TestTaskViewsShareToolResultPrecedence(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	call := controlruntime.SubagentToolCall{ID: "live-result", Name: "shell", Arguments: "{}"}
	d.page.Records = []controlruntime.SubagentRecord{{Sequence: 1, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{call}}}
	processKey(m, "p")
	check := func(content string, done, failed bool) {
		t.Helper()
		m.rebuildTaskProcess()
		records := d.visibleRecords()
		block := m.taskToolBlock(d, call, d.indexToolRecords(records).ByID[call.ID])
		processKey(m, "enter")
		if d.inspectedEntry == nil {
			t.Fatal("no inspector")
		}
		inspected := d.inspectedEntry
		processKey(m, "esc")
		if block.Done != done || block.Content != content || block.IsError != failed || inspected.content != content || inspected.isError != failed {
			t.Fatalf("transcript or inspector disagree for %q: block=%+v inspector=%+v", content, block, inspected)
		}
		for _, row := range d.process.calls {
			if row.call.ID == call.ID {
				if row.done != done || row.content != content || row.isError != failed {
					t.Fatalf("process disagrees for %q: %+v", content, row)
				}
				return
			}
		}
		t.Fatal("missing process row")
	}
	processEvent(m, controlruntime.EventToolPreview, controlruntime.ToolPayload{CallID: call.ID, Preview: "running"})
	check("running", false, false)
	processEvent(m, controlruntime.EventToolBlocked, controlruntime.ToolPayload{CallID: call.ID})
	check("", true, true)
	d.committedResults[call.ID] = controlruntime.SubagentRecord{Sequence: 2, ToolCallID: call.ID, Content: "saved"}
	check("saved", true, false)
	d.page.Records = append(d.page.Records, controlruntime.SubagentRecord{Sequence: 2, Role: "tool", ToolCallID: call.ID, Content: "page"})
	check("page", true, false)
}

func TestTaskInspectorIgnoresSupersededOutputPath(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	// The current page has a complete inline read. Its older cache entry
	// must not take priority over the shell call that still has a file.
	d.committedResults["read-1"] = controlruntime.SubagentRecord{ToolCallID: "read-1", OutputPath: "stale"}
	d.committedResults["shell-1"] = controlruntime.SubagentRecord{ToolCallID: "shell-1", OutputPath: "current"}
	m.rebuildTaskDetail()
	processKey(m, "p")
	if first := d.process.calls[0]; first.call.ID != "read-1" || first.outputPath != "" {
		t.Fatal("saved inline result did not replace the stale output path")
	}
	processKey(m, "enter")
	if d.inspectedEntry == nil || d.inspectedEntry.call.ID != "shell-1" || d.inspectedEntry.outputPath != "current" {
		t.Fatalf("inspector selected stale output: %+v", d.inspectedEntry)
	}
}

// Drive the actual activity picker so inspector tests cannot enter a state
// that is unavailable from the keyboard.
func openProcessTool(t *testing.T, m *Model, id string) tea.Cmd {
	t.Helper()
	processKey(m, "enter")
	d := m.overlay.detail
	if d.process == nil {
		t.Fatal("missing activity page")
	}
	for range d.process.calls {
		if d.process.selected == id {
			cmd := processKey(m, "enter")
			if d.inspectedEntry == nil || d.inspectedEntry.call.ID != id {
				t.Fatalf("did not inspect %q", id)
			}
			return cmd
		}
		processKey(m, "up")
	}
	t.Fatalf("missing call %q", id)
	return nil
}

func TestTaskActivityPagingKeepsOverview(t *testing.T) {
	for _, timing := range []string{"before Esc", "after Esc"} {
		t.Run(timing, func(t *testing.T) {
			m := openedTaskModel(t)
			openTestDetail(m)
			d := m.overlay.detail
			d.info.Status, d.info.Result = "completed", "short preview"
			d.page = controlruntime.SubagentHistoryPage{Before: 3, End: 4, Total: 4, HasMore: true, Records: []controlruntime.SubagentRecord{
				{Sequence: 3, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{{ID: "submit", Name: protocol.SubmitResultTool, Arguments: `{"summary":"complete answer"}`}}},
				{Sequence: 4, Role: "tool", ToolCallID: "submit"},
			}}
			m.rebuildTaskDetail()
			processKey(m, "enter")
			load := processKey(m, "home")
			if load == nil {
				t.Fatal("Home did not request history")
			}
			older := load().(taskHistoryMsg)
			older.page = controlruntime.SubagentHistoryPage{Before: 1, End: 2, Total: 4, Records: taskTestHistory().Records[:2]}
			if timing == "before Esc" {
				m.Update(older)
				if d.loadedCursor != 3 {
					t.Fatal("missing activity history")
				}
			}
			processKey(m, "esc")
			if timing == "after Esc" {
				m.Update(older)
			}
			if d.loading || !d.atLatestTail() || d.page.End != 4 || !strings.Contains(ansi.Strip(m.View(100, 24)), "complete answer") {
				t.Fatalf("activity replaced the overview: loading=%v cursors=%v page end=%d", d.loading, d.cursors, d.page.End)
			}
		})
	}
}

func TestTaskInspectorFollowsFinalStatusWithoutToolResult(t *testing.T) {
	for _, source := range []string{"poll", "stream"} {
		t.Run(source, func(t *testing.T) {
			m := openedTaskModel(t)
			openTestDetail(m)
			s, d := m.overlay, m.overlay.detail
			d.info.TranscriptSeq = 1
			d.page = controlruntime.SubagentHistoryPage{Before: 1, End: 1, Total: 1, Records: []controlruntime.SubagentRecord{
				{Sequence: 1, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{{ID: "pending", Name: "read"}}},
			}}
			openProcessTool(t, m, "pending")
			if !strings.Contains(ansi.Strip(d.inspector.Render()), "执行中") {
				t.Fatal("expected an active tool")
			}
			if source == "poll" {
				page := taskTestPage()
				page.Items[0].Status, page.Items[0].TranscriptSeq = "interrupted", 1
				m.Update(taskListMsg{generation: s.generation, request: s.listRequest, page: page})
			} else {
				m.Update(taskEventMsg{generation: s.generation, request: s.streamRequest, id: d.id, ok: true, event: controlruntime.Event{
					Type: controlruntime.EventSubAgentEnded, Payload: controlruntime.SubAgentPayload{ID: d.id, Status: "interrupted"},
				}})
				m.Update(taskFrameMsg{generation: s.generation, request: s.streamRequest, id: d.id})
			}
			if got := ansi.Strip(d.inspector.Render()); !strings.Contains(got, "未记录到工具结果") || strings.Contains(got, "执行中") {
				t.Fatalf("inspector stayed live after interruption: %s", got)
			}
		})
	}
}

func TestActivityHistoryDoesNotEvictUncommittedResult(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	d.page = controlruntime.SubagentHistoryPage{Before: 3, End: 3, Total: 3, HasMore: true, Records: []controlruntime.SubagentRecord{
		{Sequence: 3, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{{ID: "latest", Name: "read"}}},
	}}
	processKey(m, "enter")
	load := processKey(m, "home")
	if load == nil {
		t.Fatal("Home did not request earlier activity")
	}
	older := load().(taskHistoryMsg)
	processEvent(m, controlruntime.EventToolCompleted, controlruntime.ToolPayload{CallID: "latest", ToolName: "read", Output: "live completion"})
	older.page = controlruntime.SubagentHistoryPage{Before: 1, End: 2, Total: 3, Records: taskTestHistory().Records[:2]}
	m.Update(older)
	processKey(m, "esc")
	blocks := d.processing.Blocks()
	if len(blocks) != 1 || !blocks[0].Done || blocks[0].Content != "live completion" {
		t.Fatalf("reading older history lost a live completion: %+v", blocks)
	}
}

func TestTaskProcessKeepsStableSequenceNumbersAcrossPages(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	lateBefore := 14
	d.page = controlruntime.SubagentHistoryPage{
		Before: 30, End: 31, Total: 31, HasMore: true, ToolsBefore: &lateBefore,
		Records: []controlruntime.SubagentRecord{
			{Sequence: 30, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{
				{ID: "late-1", Name: "write", Arguments: `{"path":"late1.go"}`},
				{ID: "late-2", Name: "edit", Arguments: `{"path":"late2.go"}`},
			}},
			{Sequence: 31, Role: "tool", ToolCallID: "late-1", Content: "ok"},
		},
	}
	processKey(m, "p")
	before := ansi.Strip(m.taskProcessBody(d, 90, 10))
	if !strings.Contains(before, "15│write") || !strings.Contains(before, "16│edit") {
		t.Fatalf("expected global tool ordinals 15 and 16 with parallel bar before paging, got:\n%s", before)
	}
	earlyBefore := 4
	older := controlruntime.SubagentHistoryPage{
		Before: 10, End: 11, Total: 31, HasMore: true, ToolsBefore: &earlyBefore,
		Records: []controlruntime.SubagentRecord{
			{Sequence: 10, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{{ID: "early", Name: "read", Arguments: `{"path":"early.go"}`}}},
			{Sequence: 11, Role: "tool", ToolCallID: "early", Content: "ok"},
		},
	}
	m.Update(taskHistoryMsg{generation: m.overlay.generation, request: d.request, id: d.id, before: 30, page: older})
	after := ansi.Strip(m.taskProcessBody(d, 90, 10))
	if !strings.Contains(after, "5 read") || !strings.Contains(after, "15│write") || !strings.Contains(after, "16│edit") {
		t.Fatalf("expected tool ordinals 5, 15, 16 to stay stable after paging, got:\n%s", after)
	}
	// Inspector header exposes both global tool ordinal and transcript message seq.
	processKey(m, "enter")
	view := ansi.Strip(m.View(90, 28))
	if !strings.Contains(view, "#16 · 消息 #30 · edit") {
		t.Fatalf("expected inspector title with ordinal and message seq, got:\n%s", view)
	}
	processKey(m, "esc")

	// When ToolsBefore is unknown and earlier records exist, render placeholder · instead of guessing.
	d.page = controlruntime.SubagentHistoryPage{
		Before: 50, End: 50, Total: 50, HasMore: true,
		Records: []controlruntime.SubagentRecord{
			{Sequence: 50, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{{ID: "unknown", Name: "shell", Arguments: `{"command":"pwd"}`}}},
		},
	}
	m.rebuildTaskProcess()
	unknownView := ansi.Strip(m.taskProcessBody(d, 90, 10))
	if !strings.Contains(unknownView, "· shell") {
		t.Fatalf("expected placeholder · for unanchored call, got:\n%s", unknownView)
	}
}

func TestTaskDetailAndInspectorReasoningLayout(t *testing.T) {
	m := openedTaskModel(t)
	openTestDetail(m)
	d := m.overlay.detail
	d.info.Status = "completed"
	d.attempt = &controlruntime.SubagentAttemptSummary{ID: "a1", Seq: 1, Status: "completed", Prompt: "inspect repo", TranscriptStart: 1, TranscriptEnd: 4}
	d.page = controlruntime.SubagentHistoryPage{
		Before: 1, End: 4, Total: 4,
		Records: []controlruntime.SubagentRecord{
			{Sequence: 1, Role: "assistant", Reasoning: "check go files first", ToolCalls: []controlruntime.SubagentToolCall{{ID: "c1", Name: "read", Arguments: `{"path":"main.go"}`}}},
			{Sequence: 2, Role: "tool", ToolCallID: "c1", Content: "package main"},
			{Sequence: 3, Role: "assistant", Reasoning: "final handoff reasoning", ToolCalls: []controlruntime.SubagentToolCall{{ID: "s1", Name: protocol.SubmitResultTool, Arguments: `{"summary":"all verified"}`}}},
			{Sequence: 4, Role: "tool", ToolCallID: "s1", Content: "recorded"},
		},
	}
	m.rebuildTaskDetail()
	overview := ansi.Strip(m.View(90, 30))
	summaryIdx := strings.Index(overview, "all verified")
	reasonIdx := strings.Index(overview, "final handoff reasoning")
	if summaryIdx < 0 || reasonIdx <= summaryIdx {
		t.Fatalf("expected subtask overview summary -> reasoning:\n%s", overview)
	}

	// Single-page tool inspector places reasoning below output.
	processKey(m, "p")
	processKey(m, "enter")
	single := ansi.Strip(m.View(90, 30))
	argsIdx := strings.Index(single, "main.go")
	outIdx := strings.Index(single, "package main")
	callReasonIdx := strings.Index(single, "check go files first")
	if argsIdx < 0 || outIdx <= argsIdx || callReasonIdx <= outIdx {
		t.Fatalf("expected single-page inspector args -> output -> reasoning:\n%s", single)
	}

	// Paged output page 0 places reasoning between args and output; page 1 omits it.
	d.output = &taskOutputWindow{
		sequence: 2,
		loaded:   true,
		page:     controlruntime.SubagentOutputPage{Offset: 0, HasMore: true, Content: "page zero body"},
	}
	m.renderTaskInspector()
	page0 := ansi.Strip(m.View(90, 30))
	p0Args := strings.Index(page0, "main.go")
	p0Reason := strings.Index(page0, "check go files first")
	p0Out := strings.Index(page0, "page zero body")
	if p0Args < 0 || p0Reason <= p0Args || p0Out <= p0Reason {
		t.Fatalf("expected paged page-0 inspector args -> reasoning -> output:\n%s", page0)
	}

	d.output.page = controlruntime.SubagentOutputPage{Offset: 4096, HasMore: false, Content: "page one body"}
	m.renderTaskInspector()
	page1 := ansi.Strip(m.View(90, 30))
	if !strings.Contains(page1, "page one body") || strings.Contains(page1, "check go files first") {
		t.Fatalf("expected continuation page to omit repeated reasoning:\n%s", page1)
	}
}

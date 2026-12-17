package taskpanel

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"nekocode/client/tui/components"
	"nekocode/client/tui/styles"
	controlruntime "nekocode/runtime"
)

func newTaskBenchmarkModel(b *testing.B) *Model {
	b.Helper()
	m := openedTaskModel(b)
	openTestDetail(m)
	d := m.overlay.detail
	d.attempt = &controlruntime.SubagentAttemptSummary{ID: "attempt", Seq: 1, Status: "running", Prompt: "检查当前实现", TranscriptStart: 1, TranscriptEnd: 40}
	d.info.LatestAttempt = cloneTaskAttempt(d.attempt)
	d.info.Status = "running"
	d.info.Phase = "Running go test"
	d.info.TranscriptSeq = 40
	d.page.Records = nil
	for i := 1; i <= 20; i++ {
		id := fmt.Sprintf("tool-%d", i)
		d.page.Records = append(d.page.Records,
			controlruntime.SubagentRecord{Sequence: i*2 - 1, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{{ID: id, Name: "shell", Arguments: `{"command":"go test"}`}}},
			controlruntime.SubagentRecord{Sequence: i * 2, Role: "tool", ToolCallID: id, Content: "ok"},
		)
	}
	m.rebuildTaskDetail()
	return m
}

func BenchmarkTaskPanelProcessing(b *testing.B) {
	m := newTaskBenchmarkModel(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = m.View(80, 24)
	}
}

func BenchmarkTaskRebuildProcessing(b *testing.B) {
	m := newTaskBenchmarkModel(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.rebuildTaskDetail()
		_ = m.View(80, 24)
	}
}

func BenchmarkTaskEscapeAndReopen(b *testing.B) {
	m := newTaskBenchmarkModel(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.Key(tea.KeyPressMsg{Code: tea.KeyEscape})
		m.openSelectedTask()
	}
}

func BenchmarkTaskStreamFrame(b *testing.B) {
	m := newTaskBenchmarkModel(b)
	d := m.overlay.detail
	d.page.Total = 40
	m.rebuildTaskDetail()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		d.applyLiveOutput(controlruntime.SubAgentOutput{ID: d.id, AttemptID: "attempt", MessageSeq: 41, Kind: "message", Text: fmt.Sprintf("检查结果 %d", i%2), Reasoning: "核对测试输出"})
		m.Update(taskFrameMsg{generation: m.overlay.generation, request: m.overlay.streamRequest, id: d.id})
		_ = m.View(80, 24)
	}
}

func BenchmarkTaskActivityNavigation(b *testing.B) {
	m := newTaskBenchmarkModel(b)
	d := m.overlay.detail
	d.attempt = nil
	d.info.LatestAttempt = nil
	d.page.Records = nil
	for i := 1; i <= taskProcessCacheLimit; i++ {
		call := controlruntime.SubagentToolCall{ID: fmt.Sprint(i), Name: "shell", Arguments: `{"command":"go test ./client/tui/..."}`}
		d.page.Records = append(d.page.Records, controlruntime.SubagentRecord{Sequence: i, Role: "assistant", ToolCalls: []controlruntime.SubagentToolCall{call}})
	}
	processKey(m, "enter")
	_ = m.View(80, 24)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		processKey(m, [2]string{"up", "down"}[i%2])
		_ = m.View(80, 24)
	}
}

func BenchmarkTaskActivityUpdateAndView(b *testing.B) {
	m := newTaskBenchmarkModel(b)
	d := m.overlay.detail
	d.page.Total, d.page.End = 40, 40
	processKey(m, "enter")
	_ = m.CachedView(func(s string) string { return s })
	ev := taskEventMsg{generation: m.overlay.generation, request: m.overlay.streamRequest, id: d.id, ok: true, event: controlruntime.Event{
		Type: controlruntime.EventSubAgentOutput, Payload: controlruntime.SubAgentOutput{ID: d.id, AttemptID: "attempt", MessageSeq: 41, Kind: "message", Text: "preview"},
	}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ev.event.Sequence = uint64(i + 1)
		m.Update(ev)
		_ = m.CachedView(func(s string) string { return s })
	}
}

func BenchmarkTaskConcurrentStreams(b *testing.B) {
	m := newTaskBenchmarkModel(b)
	sty := styles.DefaultStyles()
	main := components.NewMessages(80, 12, &sty)
	main.SetProcessing(true)
	main.SetRenderingSuspended(true)
	center := func(v string) string { return lipgloss.Place(80, 24, lipgloss.Center, lipgloss.Center, v) }
	main.ProcessStreamText(strings.Repeat("Streaming **main output** with evidence.\n", 200))
	_ = m.CachedView(center)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		main.ProcessStreamText(" delta")
		d := m.overlay.detail
		d.applyLiveOutput(controlruntime.SubAgentOutput{ID: d.id, AttemptID: "attempt", MessageSeq: 41, Kind: "message", Text: fmt.Sprint(i)})
		m.Update(taskFrameMsg{generation: m.overlay.generation, request: m.overlay.streamRequest, id: d.id})
		_ = m.CachedView(center)
	}
}

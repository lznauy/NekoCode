package taskview

import (
	"strings"
	"testing"

	controlruntime "nekocode/runtime"
)

func TestTaskTrackerShowsStructuredTodoCount(t *testing.T) {
	tracker := NewTracker()
	for _, kind := range []controlruntime.EventType{controlruntime.EventToolStarted, controlruntime.EventToolCompleted} {
		tracker.Track(controlruntime.Event{RunID: "run", Type: kind, Payload: controlruntime.ToolPayload{
			ToolName: "todo_write", Args: "todos=[map[content:read status:pending] map[content:test status:pending]]",
			Input: []byte(`{"todos":[{"content":"read","status":"pending"},{"content":"test","status":"pending"}]}`),
		}})
		if tools := tracker.runs["run"].Tools; len(tools) != 1 || tools[0].Brief != "2 items" {
			t.Fatalf("%s tool summary: %+v", kind, tools)
		}
	}
}

func TestTaskTrackerCollectsDiffWithoutPush(t *testing.T) {
	tracker := NewTracker()
	runID := controlruntime.RunID("run_1")

	tracker.Track(controlruntime.Event{
		RunID: runID,
		Type:  controlruntime.EventInputAccepted,
		Source: controlruntime.SourceRef{
			Kind: "telegram",
			ID:   "100",
		},
		Payload: controlruntime.MessagePayload{
			Content: "请修改 README\n并给我 diff",
			Source:  controlruntime.SourceRef{Kind: "telegram", ID: "100"},
			Sender:  controlruntime.SenderRef{Username: "alice"},
		},
	})

	// tool_preview only feeds the run card — no push message is rendered
	// anymore (progress is not pushed; /diff shows the collected diff).
	diff := "[README.md#abc]\n--- a/README.md\n+++ b/README.md\n@@\n-old\n+new\n---\nEDIT_PREVIEW_JSON_B64 abc123"
	tracker.Track(controlruntime.Event{
		RunID: runID,
		Type:  controlruntime.EventToolPreview,
		Payload: controlruntime.ToolPayload{
			ToolName: "edit",
			Args:     `{"path":"README.md"}`,
			Preview:  diff,
		},
	})

	got := tracker.DiffSummary("")
	if !strings.Contains(got, "<b>差异</b>") || !strings.Contains(got, "+new") {
		t.Fatalf("diff summary not captured:\n%s", got)
	}
	if strings.Contains(got, "EDIT_PREVIEW_JSON_B64") || strings.Contains(got, "[README.md#abc]") {
		t.Fatalf("diff summary leaked internal payload:\n%s", got)
	}
}

func TestTaskTrackerEscapesTelegramHTML(t *testing.T) {
	tracker := NewTracker()
	tracker.Track(controlruntime.Event{
		RunID: "run_html",
		Type:  controlruntime.EventInputAccepted,
		Payload: controlruntime.MessagePayload{
			Content: "edit <README> & report",
		},
	})
	tracker.Track(controlruntime.Event{
		RunID: "run_html",
		Type:  controlruntime.EventRunDone,
		Payload: controlruntime.RunResult{
			Output: "edited <README> & report",
		},
	})
	msg := tracker.DoneReply("run_html")
	if strings.Contains(msg, "<README>") || !strings.Contains(msg, "&lt;README&gt; &amp; report") {
		t.Fatalf("message did not escape HTML:\n%s", msg)
	}
}

func TestTaskTrackerDoneReplyShowsResultOnly(t *testing.T) {
	tracker := NewTracker()
	runID := controlruntime.RunID("run_2")
	tracker.Track(controlruntime.Event{
		RunID: runID,
		Type:  controlruntime.EventInputAccepted,
		Payload: controlruntime.MessagePayload{
			Content: "run tests",
		},
	})
	tracker.Track(controlruntime.Event{RunID: runID, Type: controlruntime.EventRunStarted})
	tracker.Track(controlruntime.Event{
		RunID: runID,
		Type:  controlruntime.EventToolStarted,
		Payload: controlruntime.ToolPayload{
			ToolName: "shell",
			Args:     `{"command":"go test ./..."}`,
		},
	})
	tracker.Track(controlruntime.Event{
		RunID: runID,
		Type:  controlruntime.EventRunDone,
		Payload: controlruntime.RunResult{
			Output: "tests passed",
		},
	})
	done := tracker.DoneReply(runID)
	if !strings.Contains(done, "tests passed") {
		t.Fatalf("done reply missing result:\n%s", done)
	}
	if strings.Contains(done, "Done") || strings.Contains(done, "run tests") || strings.Contains(done, "步骤:") {
		t.Fatalf("done reply should not repeat status, user message, or counts:\n%s", done)
	}
}

func TestTaskTrackerSuppressesEmptyDoneReply(t *testing.T) {
	tracker := NewTracker()
	tracker.Track(controlruntime.Event{
		RunID: "run_empty_done",
		Type:  controlruntime.EventRunDone,
		Payload: controlruntime.RunResult{
			Output: "",
		},
	})
	if done := tracker.DoneReply("run_empty_done"); done != "" {
		t.Fatalf("empty done reply should be suppressed, got:\n%s", done)
	}
}

func TestStatusAndLastHaveDistinctScopes(t *testing.T) {
	tracker := NewTracker()
	runID := controlruntime.RunID("run_status")
	tracker.Track(controlruntime.Event{
		RunID: runID,
		Type:  controlruntime.EventInputAccepted,
		Payload: controlruntime.MessagePayload{
			Content: "update docs",
		},
	})
	tracker.Track(controlruntime.Event{RunID: runID, Type: controlruntime.EventRunStarted})
	tracker.Track(controlruntime.Event{
		RunID: runID,
		Type:  controlruntime.EventToolStarted,
		Payload: controlruntime.ToolPayload{
			ToolName: "shell",
			Args:     `{"command":"go test ./..."}`,
		},
	})
	tracker.Track(controlruntime.Event{
		RunID: runID,
		Type:  controlruntime.EventRunDone,
		Payload: controlruntime.RunResult{
			Output: "tests passed",
		},
	})

	status := tracker.Status()
	if !strings.Contains(status, "<b>状态</b>") || !strings.Contains(status, "任务: update docs") {
		t.Fatalf("status missing concise fields:\n%s", status)
	}
	if strings.Contains(status, "结果") || strings.Contains(status, "tests passed") || strings.Contains(status, "<b>工具</b>") {
		t.Fatalf("status should not include last-result details:\n%s", status)
	}

	last := tracker.LastSummary()
	if !strings.Contains(last, "<b>完成</b>") || !strings.Contains(last, "结果") || !strings.Contains(last, "tests passed") {
		t.Fatalf("last should include latest result details:\n%s", last)
	}
}

func TestApprovalMessage(t *testing.T) {
	msg := ApprovalMessage(controlruntime.ApprovalView{
		ID:       "apr_1",
		ToolName: "shell",
		Args: map[string]any{
			"command": "go test ./...",
		},
		Kind:     "permission",
		Approval: (&controlruntime.ApprovalContext{Capabilities: []string{"net.outbound"}, Scope: controlruntime.ApprovalScopeOnce}).WithDecisionOptions("shell"),
	})
	if !strings.Contains(msg, "<b>需要审批</b>") || strings.Contains(msg, "/approve") ||
		!strings.Contains(msg, "<pre>go test ./...</pre>") || !strings.Contains(msg, "出站网络") ||
		!strings.Contains(msg, "仅当前调用") {
		t.Fatalf("approval message missing fields:\n%s", msg)
	}
}

func TestQuestionMessageMultiPart(t *testing.T) {
	msg := QuestionMessage(controlruntime.QuestionView{
		ID: "q_1",
		Questions: []controlruntime.QuestionItem{
			{
				Question: "Proceed?",
				Options:  []controlruntime.QuestionOption{{Label: "Yes"}, {Label: "No"}},
			},
			{
				Question: "Notes?",
				Custom:   true,
			},
		},
	})
	if !strings.Contains(msg, "/answer q_1") || !strings.Contains(msg, "1. Yes") {
		t.Fatalf("question message missing answer instructions:\n%s", msg)
	}
}

func TestQuestionMessageSelectableReliesOnButtons(t *testing.T) {
	msg := QuestionMessage(controlruntime.QuestionView{
		ID: "q_1",
		Questions: []controlruntime.QuestionItem{{
			Question: "Proceed?",
			Options:  []controlruntime.QuestionOption{{Label: "Yes"}, {Label: "No"}},
		}},
	})
	if strings.Contains(msg, "/answer") || strings.Contains(msg, "/dismiss") || strings.Contains(msg, "1. Yes") {
		t.Fatalf("single-choice question should rely on buttons:\n%s", msg)
	}
	if !strings.Contains(msg, "Proceed?") {
		t.Fatalf("question message missing body:\n%s", msg)
	}
}

func TestCompactMessageCountsVisibleTextAndClosesFormatting(t *testing.T) {
	content := strings.Repeat("<&", 1400)
	if got, want := compactMessage(htmlPre(content)), htmlPre(content); got != want {
		t.Fatal("escaped diff was shortened despite fitting in a single message")
	}
	body := strings.Repeat("猫", maxTelegramBody-2) + " & tail"
	got := compactMessage(htmlTitle("A"), "<pre><code>"+HTMLEscape(body)+"</code></pre>")
	want := htmlTitle("A") + "\n<pre><code>" + strings.Repeat("猫", maxTelegramBody-2) + "…</code></pre>"
	if got != want {
		t.Fatal("long task card lost text or ended with incomplete HTML")
	}
}

func TestParallelReadsSettleTheirOwnCardRows(t *testing.T) {
	tracker := NewTracker()
	start := func(child, callID, args string) controlruntime.ToolPayload {
		p := controlruntime.ToolPayload{ToolName: "read", SubAgentID: child, CallID: callID, Args: args}
		tracker.Track(controlruntime.Event{RunID: "run", Type: controlruntime.EventToolStarted, Payload: p})
		return p
	}
	first := start("a", "1", `{"path":"first"}`)
	start("a", "2", `{"path":"second"}`)
	start("b", "1", `{"path":"third"}`)
	first.Args = ""
	tracker.Track(controlruntime.Event{RunID: "run", Type: controlruntime.EventToolBlocked, Payload: first})
	items := tracker.runs["run"].Tools
	if len(items) != 3 || items[0].Brief != "first" || items[0].Status != "blocked" || items[1].Status != "running" || items[2].Status != "running" {
		t.Fatalf("incorrect parallel read status: %+v", items)
	}
}

func TestAcceptedInputPreservesCardLifecycleAndOrigin(t *testing.T) {
	tracker := NewTracker()
	tracker.Track(controlruntime.Event{RunID: "run", Type: controlruntime.EventRunStarted})
	for _, input := range []controlruntime.MessagePayload{{Content: "first"}, {Content: "steer", Steering: true}, {Content: "duplicate"}} {
		tracker.Track(controlruntime.Event{RunID: "run", Type: controlruntime.EventInputAccepted, Payload: input})
		if card := tracker.runs["run"]; card.Title != "first" || card.Status != statusRunning {
			t.Errorf("accepted %q: title %q, status %v", input.Content, card.Title, card.Status)
		}
	}
}

func TestConcurrentWaitsPreserveCardStatus(t *testing.T) {
	tracker := NewTracker()
	track := func(kind controlruntime.EventType, payload any, want cardStatus) {
		t.Helper()
		tracker.Track(controlruntime.Event{RunID: "run", Type: kind, Payload: payload})
		if got := tracker.runs["run"].Status; got != want {
			t.Errorf("%s %+v: got %v, want %v", kind, payload, got, want)
		}
	}
	a, b := controlruntime.ApprovalView{ID: "a"}, controlruntime.ApprovalView{ID: "b"}
	q := controlruntime.QuestionView{ID: "a"}
	track(controlruntime.EventApprovalRequested, a, statusWaitingApproval)
	track(controlruntime.EventQuestionRequested, q, statusWaitingApproval)
	track(controlruntime.EventApprovalRequested, b, statusWaitingApproval)
	track(controlruntime.EventApprovalResolved, a, statusWaitingApproval)
	track(controlruntime.EventApprovalResolved, b, statusWaitingQuestion)
	track(controlruntime.EventQuestionResolved, q, statusRunning)
	track(controlruntime.EventRunDone, controlruntime.RunResult{}, statusDone)
	track(controlruntime.EventQuestionRequested, q, statusDone)
}

func TestSelectableCustomQuestionIncludesReplyCommand(t *testing.T) {
	msg := QuestionMessage(controlruntime.QuestionView{ID: "q_1", Questions: []controlruntime.QuestionItem{{
		Question: "Which color?", Options: []controlruntime.QuestionOption{{Label: "Blue"}}, Custom: true,
	}}})
	if !strings.Contains(msg, "/answer q_1 &lt;answer&gt;") {
		t.Fatalf("custom answer path missing from question card: %s", msg)
	}
}

func TestLongMultipartQuestionRetainsQuestionsAndReplySyntax(t *testing.T) {
	msg := QuestionMessage(controlruntime.QuestionView{ID: "q_8", Questions: []controlruntime.QuestionItem{
		{Question: strings.Repeat("选", 4100), Custom: true}, {Question: "请解释选择", Custom: true},
	}})
	if !strings.Contains(msg, strings.Repeat("选", 4100)) || !strings.Contains(msg, "请解释选择") || !strings.Contains(msg, "/answer q_8") || !strings.Contains(msg, "|") {
		t.Fatalf("long multipart question incomplete; rendered %d runes", len([]rune(msg)))
	}
}

func TestCancelledTaskSummarySettlesPendingTools(t *testing.T) {
	tracker := NewTracker()
	tool := controlruntime.ToolPayload{CallID: "finished", ToolName: "read"}
	emit := func(kind controlruntime.EventType) {
		tracker.Track(controlruntime.Event{RunID: "run", Type: kind, Payload: tool})
	}
	emit(controlruntime.EventToolStarted)
	emit(controlruntime.EventToolCompleted)
	tool.CallID = "pending"
	emit(controlruntime.EventToolStarted)
	tracker.Track(controlruntime.Event{RunID: "run", Type: controlruntime.EventRunCancelled})
	got := tracker.LastSummary()
	if !strings.Contains(got, "read interrupted") || !strings.Contains(got, "read done") || strings.Contains(got, "read running") {
		t.Fatalf("cancelled task shows wrong tool states: %s", got)
	}
	emit(controlruntime.EventToolCompleted)
	if got := tracker.LastSummary(); !strings.Contains(got, "已停止") || strings.Count(got, "read done") != 2 || strings.Contains(got, "interrupted") {
		t.Fatalf("late result should update its original step: %s", got)
	}
}

func TestLateToolCompletionKeepsLatestTask(t *testing.T) {
	tracker := NewTracker()
	tool := controlruntime.ToolPayload{CallID: "old-call", ToolName: "read"}
	tracker.Track(controlruntime.Event{RunID: "old", Type: controlruntime.EventToolStarted, Payload: tool})
	tracker.Track(controlruntime.Event{RunID: "old", Type: controlruntime.EventRunCancelled})
	tracker.Track(controlruntime.Event{RunID: "new", Type: controlruntime.EventInputAccepted, Payload: controlruntime.MessagePayload{Content: "new task"}})
	tracker.Track(controlruntime.Event{RunID: "new", Type: controlruntime.EventToolPreview, Payload: controlruntime.ToolPayload{ToolName: "edit", Preview: "+new change"}})
	tracker.Track(controlruntime.Event{RunID: "old", Type: controlruntime.EventToolCompleted, Payload: tool})

	for _, summary := range []string{tracker.Status(), tracker.LastSummary()} {
		if !strings.Contains(summary, "new task") {
			t.Errorf("latest task missing from summary: %s", summary)
		}
	}
	if got := tracker.DiffSummary(""); !strings.Contains(got, "+new change") {
		t.Errorf("latest diff missing: %s", got)
	}
	if got := tracker.runs["old"].Tools; len(got) != 1 || got[0].Status != "done" {
		t.Errorf("late event did not settle original tool: %+v", got)
	}
}

func TestCustomToolUnifiedDiffPreview(t *testing.T) {
	tracker := NewTracker()
	preview := func(text string) {
		tracker.Track(controlruntime.Event{RunID: "run", Type: controlruntime.EventToolPreview, Payload: controlruntime.ToolPayload{ToolName: "formatter", Preview: text}})
	}
	preview("--- a/file\n+++ b/file\n@@ -1 +1 @@\n-old\n+formatted")
	if got := tracker.DiffSummary(""); !strings.Contains(got, "+formatted") {
		t.Fatalf("missing unified diff: %s", got)
	}
	preview("log\n-----\nsummary\n+++++")
	if got := tracker.DiffSummary(""); !strings.Contains(got, "+formatted") {
		t.Fatalf("log separators replaced the diff: %s", got)
	}
}

func TestDiffSummaryPreservesSourceWhitespace(t *testing.T) {
	for _, newline := range []string{"\n", "\r\n"} {
		tracker := NewTracker()
		preview := strings.Join([]string{"[file.go#abc]", " 1:context", "-2:old", "+2:new  \t", "---", "EDIT_PREVIEW_JSON_B64 abc", ""}, newline)
		tracker.Track(controlruntime.Event{RunID: "run", Type: controlruntime.EventToolPreview, Payload: controlruntime.ToolPayload{ToolName: "edit", Preview: preview}})
		if got := tracker.DiffSummary(""); !strings.Contains(got, "<pre> 1:context\n-2:old\n+2:new  \t</pre>") {
			t.Errorf("diff with %q line endings = %q", newline, got)
		}
	}
}

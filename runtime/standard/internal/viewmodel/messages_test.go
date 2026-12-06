package viewmodel

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/bot/contextmgr"
	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/provider/types"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

func TestDisplayMessagesPreservesAssistantMarkdownWhitespace(t *testing.T) {
	const code = "    first line\n    second line  \n"
	input := []types.Message{{Role: "assistant", Content: code}}
	page, err := DisplayMessagesPage(input, 0, 1)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].Content != code {
		t.Fatalf("history changed indented code: %+v, %v", page, err)
	}
}

func TestDisplayMessagesKeepsPersistentToolBlocks(t *testing.T) {
	msgs := []types.Message{
		{
			Role: "assistant", Content: "I will check both options.", ReasoningContent: "private",
			ToolCalls: []types.ToolCall{
				{ID: "read-call", Function: types.FunctionCall{Name: "read"}},
				{ID: "edit-call", Function: types.FunctionCall{Name: "edit"}},
			},
		},
		{Role: "tool", ToolCallID: "read-call", Content: "read output"},
		{Role: "tool", ToolCallID: "edit-call", Content: "edit output", ToolEvidence: protocol.ToolEvidence{Schema: 1, FileChanged: true}},
	}
	got := DisplayMessages(msgs)
	if len(got) != 1 || got[0].Content != "" || got[0].Reasoning != "" {
		t.Fatalf("display messages = %+v, want one assistant tool block message", got)
	}
	if len(got[0].Blocks) != 1 || got[0].Blocks[0].CallID != "edit-call" || got[0].Blocks[0].ToolName != "edit" || got[0].Blocks[0].Content != "edit output" || !got[0].Blocks[0].FileChanged {
		t.Fatalf("display messages = %+v, want edit block", got)
	}
}

func TestReportPagingCommentaryIsNotPartOfFinalReply(t *testing.T) {
	history := []types.Message{
		{Role: "assistant", Content: "继续读取报告。", ToolCalls: []types.ToolCall{{ID: "page", Function: types.FunctionCall{Name: "task_result"}}}},
		{Role: "tool", ToolCallID: "page", Content: "last page"},
		{Role: "assistant", Content: "更新待办。", ToolCalls: []types.ToolCall{{ID: "todos", Function: types.FunctionCall{Name: "todo_write"}}}},
		{Role: "tool", ToolCallID: "todos", Content: "ok"},
		{Role: "assistant", Content: "按模块汇总如下。"},
	}
	window := DisplayMessagesWindow(history, len(history))
	if len(window) != 1 || window[0].Content != history[4].Content || window[0].Sequence != len(history) {
		t.Fatalf("grouped answer = %+v", window)
	}
	page, err := DisplayMessagesPage(history[:4], 0, 1)
	if err != nil || page.Total != 0 || len(page.Messages) != 0 {
		t.Fatalf("page of progress updates produced a reply: %+v, %v", page, err)
	}
	replay := ReplayMessages(history)
	if len(replay) != 3 || replay[0].Content != history[0].Content || replay[1].Content != history[2].Content || replay[2].Content != history[4].Content {
		t.Fatalf("ordered replay = %+v", replay)
	}
}

func TestDisplayMessagesKeepsPartialTaskDetailsVisible(t *testing.T) {
	msgs := []types.Message{
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "task-call", Function: types.FunctionCall{Name: "task"}}}},
		{Role: "tool", ToolCallID: "task-call", Content: "[Subagent returned a partial result]\ncompleted evidence\nremaining error", IsError: true},
	}
	got := DisplayMessages(msgs)
	if len(got) != 1 || len(got[0].Blocks) != 2 {
		t.Fatalf("partial task display = %+v, want detail and summary", got)
	}
	detail := got[0].Blocks[0]
	if detail.ToolName != "子任务未完成" || !strings.Contains(detail.Content, "completed evidence") || !detail.IsError {
		t.Fatalf("partial task detail = %+v", detail)
	}
	summary := got[0].Blocks[1]
	if summary.ToolName != "子任务" || summary.Content != "未完成 1" || summary.IsError {
		t.Fatalf("partial task summary = %+v", summary)
	}
}

func TestDisplayMessagesHidesImageAttachmentMetadata(t *testing.T) {
	content := controlruntime.InputWithImageAttachments("分析图片 [Image #1]", []controlruntime.ImageAttachment{{
		Label: "[Image #1]", Path: "/tmp/paste.png",
	}}, false)
	msgs := []types.Message{{
		Role:    "user",
		Content: content,
	}}
	got := DisplayMessages(msgs)
	if len(got) != 1 || got[0].Content != "分析图片 [Image #1]" {
		t.Fatalf("display messages = %#v", got)
	}
}

func TestReplayUserAttachments(t *testing.T) {
	history := []types.Message{
		{Role: "user", Content: "caption", Images: []types.MessageImage{{Path: "photo.png", Width: 32, Height: 48}}},
		{Role: "user", Content: "steering", ToolImagePaths: []string{"diagram.jpg"}},
	}
	got := ReplayMessages(history)
	if len(got) != 2 || len(got[0].Images) != 1 || len(got[1].Images) != 1 {
		t.Fatalf("replayed messages = %+v", got)
	}
	if got[0].Images[0] != (controlruntime.ImageRef{Path: "photo.png", Width: 32, Height: 48}) ||
		got[1].Images[0].Path != "diagram.jpg" {
		t.Fatalf("replayed attachments = %+v, %+v", got[0].Images, got[1].Images)
	}
}

func TestDisplayMessagesNormalizesLegacyTerminalOutput(t *testing.T) {
	msgs := []types.Message{
		{
			Role: "assistant",
			ToolCalls: []types.ToolCall{
				{ID: "shell-call", Function: types.FunctionCall{Name: "shell"}},
			},
		},
		{Role: "tool", ToolCallID: "shell-call", Content: "vite\n\rtransforming..."},
	}
	got := DisplayMessages(msgs)
	if len(got) != 1 || len(got[0].Blocks) != 1 {
		t.Fatalf("display messages = %+v, want one shell block", got)
	}
	if content := got[0].Blocks[0].Content; content != "vite\ntransforming..." {
		t.Fatalf("content = %q, want normalized terminal output", content)
	}
}

func TestDisplayMessagesCoalescesAssistantToolTurn(t *testing.T) {
	msgs := []types.Message{
		{Role: "user", Content: "commit README"},
		{
			Role: "assistant",
			ToolCalls: []types.ToolCall{
				{ID: "add-call", Function: types.FunctionCall{Name: "shell", Arguments: `{"command":"git add README.md"}`}},
			},
		},
		{Role: "tool", ToolCallID: "add-call", Content: ""},
		{
			Role: "assistant",
			ToolCalls: []types.ToolCall{
				{ID: "commit-call", Function: types.FunctionCall{Name: "shell", Arguments: `{"command":"git commit -m docs"}`}},
			},
		},
		{Role: "tool", ToolCallID: "commit-call", Content: "Author identity unknown", IsError: true},
		{
			Role: "assistant",
			ToolCalls: []types.ToolCall{
				{ID: "commit-retry-call", Function: types.FunctionCall{Name: "shell", Arguments: `{"command":"git -c user.name=NekoCode commit -m docs"}`}},
			},
		},
		{Role: "tool", ToolCallID: "commit-retry-call", Content: "[master e0e5307] docs"},
		{Role: "assistant", Content: "已提交。e0e5307。"},
	}

	got := DisplayMessages(msgs)
	if len(got) != 2 {
		t.Fatalf("display messages len = %d, want user + one assistant: %+v", len(got), got)
	}
	assistant := got[1]
	if assistant.Role != "assistant" || assistant.Content != "已提交。e0e5307。" {
		t.Fatalf("assistant = %+v, want final content preserved", assistant)
	}
	if len(assistant.Blocks) != 3 {
		t.Fatalf("assistant blocks = %d, want 3: %+v", len(assistant.Blocks), assistant.Blocks)
	}
	if assistant.Blocks[1].ToolName != "shell" || !assistant.Blocks[1].IsError {
		t.Fatalf("second block = %+v, want failed shell block", assistant.Blocks[1])
	}
	if assistant.Blocks[2].Content != "[master e0e5307] docs" {
		t.Fatalf("third block content = %q", assistant.Blocks[2].Content)
	}
}

func TestDisplayMessagesKeepsDiffToolBlock(t *testing.T) {
	msgs := []types.Message{
		{
			Role: "assistant",
			ToolCalls: []types.ToolCall{
				{ID: "diff-call", Function: types.FunctionCall{Name: "diff", Arguments: `{"source":"/tmp/a.go"}`}},
			},
		},
		{Role: "tool", ToolCallID: "diff-call", Content: "[/tmp/a.go#diff]\n-1:old\n+1:new\n"},
	}
	got := DisplayMessages(msgs)
	if len(got) != 1 || len(got[0].Blocks) != 1 {
		t.Fatalf("display messages = %+v, want diff block", got)
	}
	if got[0].Blocks[0].ToolName != "diff" || got[0].Blocks[0].Args != `{"source":"/tmp/a.go"}` {
		t.Fatalf("block = %+v, want diff args preserved", got[0].Blocks[0])
	}
}

func TestDisplayMessagesKeepsProcessToolBlock(t *testing.T) {
	msgs := []types.Message{
		{
			Role: "assistant",
			ToolCalls: []types.ToolCall{
				{ID: "process-call", Function: types.FunctionCall{Name: "process", Arguments: `{"action":"wait","task":"server"}`}},
			},
		},
		{Role: "tool", ToolCallID: "process-call", Content: "status: done\nexit_code: 0"},
	}
	got := DisplayMessages(msgs)
	if len(got) != 1 || len(got[0].Blocks) != 1 {
		t.Fatalf("display messages = %+v, want process block", got)
	}
	if got[0].Blocks[0].ToolName != "process" || got[0].Blocks[0].Args != `{"action":"wait","task":"server"}` {
		t.Fatalf("block = %+v, want process args preserved", got[0].Blocks[0])
	}
}

func TestDisplayMessagesFiltersInternalMessages(t *testing.T) {
	msgs := []types.Message{
		{Role: "user", Source: "hint", Content: "hidden"},
		{Role: "user", Source: types.MessageSourceRuntimeContext, Content: "<runtime_context>hidden</runtime_context>"},
		{Role: "user", Source: types.MessageSourceRuntimeEvent, Content: "<workspace_event>hidden</workspace_event>"},
		{Role: "user", Content: "visible"},
	}
	got := DisplayMessages(msgs)
	if len(got) != 1 || got[0].Content != "visible" {
		t.Fatalf("display messages = %+v, want visible user only", got)
	}
}

func TestDisplayMessagesCarriesToolArgs(t *testing.T) {
	msgs := []types.Message{
		{
			Role: "assistant",
			ToolCalls: []types.ToolCall{
				{ID: "bash-call", Function: types.FunctionCall{Name: "shell", Arguments: `{"command":"ls -la"}`}},
			},
		},
		{Role: "tool", ToolCallID: "bash-call", Content: "file.txt"},
	}
	got := DisplayMessages(msgs)
	if len(got) != 1 || len(got[0].Blocks) != 1 {
		t.Fatalf("display messages = %+v, want one assistant bash block", got)
	}
	b := got[0].Blocks[0]
	if b.ToolName != "shell" || b.Args != `{"command":"ls -la"}` {
		t.Fatalf("block = %+v, want shell command args", b)
	}
}

func TestDisplayMessagesCarriesToolErrorState(t *testing.T) {
	msgs := []types.Message{
		{
			Role: "assistant",
			ToolCalls: []types.ToolCall{
				{ID: "bash-call", Function: types.FunctionCall{Name: "shell", Arguments: `{"command":"false"}`}},
			},
		},
		{Role: "tool", ToolCallID: "bash-call", Content: "command failed: exit status 1", IsError: true},
	}
	got := DisplayMessages(msgs)
	if len(got) != 1 || len(got[0].Blocks) != 1 {
		t.Fatalf("display messages = %+v, want one assistant bash block", got)
	}
	if !got[0].Blocks[0].IsError {
		t.Fatalf("block = %+v, want IsError=true", got[0].Blocks[0])
	}
}

func TestDisplayMessagesHidesPersistedAssistantReasoning(t *testing.T) {
	msgs := []types.Message{
		{Role: "assistant", ReasoningContent: "inspect repository", ToolCalls: []types.ToolCall{{
			ID: "shell-call", Function: types.FunctionCall{Name: "shell"},
		}}},
		{Role: "tool", ToolCallID: "shell-call", Content: "ok"},
		{Role: "assistant", Content: "done", ReasoningContent: "summarize result"},
	}

	got := DisplayMessages(msgs)
	if len(got) != 1 || got[0].Content != "done" || got[0].Reasoning != "" {
		t.Fatalf("display messages = %+v, want content without persisted reasoning", got)
	}
}

func TestDisplayMessagesDropsReasoningOnlyAssistantTurn(t *testing.T) {
	got := DisplayMessages([]types.Message{{Role: "assistant", ReasoningContent: "partial thought"}})
	if len(got) != 0 {
		t.Fatalf("display messages = %+v, want reasoning-only turn hidden", got)
	}
}

func TestTaskHistoryPreservesSummaryFailuresAndResumeIdentity(t *testing.T) {
	msgs := []types.Message{
		{Role: "user", Content: "do work"},
		{Role: "assistant", ToolCalls: []types.ToolCall{
			{ID: "first", Function: types.FunctionCall{Name: "task"}},
			{ID: "failed", Function: types.FunctionCall{Name: "task"}},
		}},
		{Role: "tool", ToolCallID: "first", Content: "[Subagent returned a partial result]\n[Subagent ID: child]\npartial content"},
		{Role: "tool", ToolCallID: "failed", IsError: true, Content: "could not start"},
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "resume", Function: types.FunctionCall{Name: "task", Arguments: `{"resume_id":"child"}`}}}},
		{Role: "tool", ToolCallID: "resume", Content: "[Subagent ID: child]\ncompleted content"},
	}
	got := DisplayMessages(msgs)
	if len(got) != 2 || len(got[1].Blocks) != 3 {
		t.Fatalf("history = %+v", got)
	}
	blocks := got[1].Blocks
	if blocks[0].ToolName != "子任务未完成" || !blocks[0].IsError || !strings.Contains(blocks[0].Content, "partial content") {
		t.Fatalf("partial = %+v", blocks[0])
	}
	if blocks[1].ToolName != "子任务失败" || !blocks[1].IsError || blocks[1].Content != "could not start" {
		t.Fatalf("failure = %+v", blocks[1])
	}
	if blocks[2].ToolName != "子任务" || blocks[2].Content != "完成 1 · 失败 1" {
		t.Fatalf("summary = %+v", blocks[2])
	}
	for offset := 0; offset < 2; offset++ {
		page, err := DisplayMessagesPage(msgs, offset, 1)
		if err != nil || page.Total != 2 || len(page.Messages) != 1 {
			t.Fatalf("page %d = %+v, %v", offset, page, err)
		}
	}
}

func TestDisplayMessagesRestoresBatchResult(t *testing.T) {
	for _, result := range []types.Message{
		{Content: `[{"id":"a","status":"partial"},{"id":"b","status":"completed"}]`},
		{Content: "duplicate output", IsError: true},
		{Content: "compact status list", ToolOutput: protocol.ToolOutputArtifact{Path: "/saved/batch.json"}},
	} {
		result.Role, result.ToolCallID = "tool", "batch"
		history := []types.Message{
			{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "batch", Function: types.FunctionCall{Name: "task_batch"}}}},
			result,
		}
		page, err := DisplayMessagesPage(history, 0, 1)
		if err != nil || page.Total != 1 || len(page.Messages) != 1 || len(page.Messages[0].Blocks) != 1 {
			t.Fatalf("lost batch history: %+v, %v", page, err)
		}
		block := page.Messages[0].Blocks[0]
		if !strings.Contains(block.Content, result.Content) || !strings.Contains(block.Content, result.ToolOutput.Path) || block.IsError != result.IsError {
			t.Fatalf("wrong batch result: %+v", block)
		}
	}
}

func TestBatchTranscriptRendersArtifactReferenceOnce(t *testing.T) {
	store := core.NewOutputStore(t.TempDir())
	path, err := store.PreserveOutput("[]")
	if err != nil {
		t.Fatal(err)
	}
	output := core.ToolOutput{Text: "[]", Artifact: protocol.ToolOutputArtifact{Path: path}}
	m := contextmgr.New(contextmgr.Config{ContextWindow: 64000})
	m.SetOutputStore(store)
	m.AddAssistant(types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "batch", Function: types.FunctionCall{Name: "task_batch"}}}})
	m.AddToolResultsBatch([]contextmgr.ToolResultMsg{{ToolName: "task_batch", Message: types.Message{ToolCallID: "batch", Content: output.Text, ToolOutput: output.Artifact}}})
	history := DisplayMessages(m.Snapshot().Transcript)
	if len(history) != 1 || len(history[0].Blocks) != 1 || history[0].Blocks[0].Content != output.Render() {
		t.Fatalf("restored batch = %+v", history)
	}
}

func TestShellPreviewShowsBodyForLiveAndRestoredOutput(t *testing.T) {
	const body = "607\n M README.md"
	artifact := protocol.ToolOutputArtifact{Path: "/sessions/example/role-results/digest/result-1.txt"}
	for _, incomplete := range []bool{false, true} {
		artifact.Incomplete = incomplete
		call := core.ToolCallResult{Name: "shell", ID: "call", Artifact: artifact, Output: body}
		if incomplete {
			call.Output, call.Error = "", body
		}
		if call.EventOutput() != body {
			t.Fatalf("live output = %q", call.EventOutput())
		}
		msg := types.Message{Role: "tool", ToolCallID: call.ID, ToolOutput: artifact, Content: call.EffectiveOutput(), IsError: incomplete}
		history := []types.Message{{Role: "assistant", ToolCalls: []types.ToolCall{{ID: call.ID, Function: types.FunctionCall{Name: "shell"}}}}, msg}
		for _, display := range []func([]types.Message) []controlruntime.DisplayMessage{DisplayMessages, ReplayMessages} {
			items := display(history)
			if len(items) != 1 || len(items[0].Blocks) != 1 || items[0].Blocks[0].Content != body {
				t.Fatalf("restored preview = %+v", items)
			}
		}
		// A command can print a lookalike header; strip it only with matching metadata.
		msg.ToolOutput.Path = "/a/different/result"
		if ToolResultBody(msg) != msg.Content {
			t.Fatal("literal output was stripped")
		}
	}
}

func TestDisplayMessagesUsesProvenance(t *testing.T) {
	msgs := []types.Message{
		{Role: "user", Content: "What does Current working directory mean?"},
		{Role: "assistant", Content: "Use <skill_content> for the workflow."},
		{Role: "user", Source: "user", Content: "<hints>user-authored example</hints>"},
		{Role: "user", Source: types.MessageSourceSkillWorkflow, Content: "<skill_content name=\"review\">legacy workflow</skill_content>"},
		{Role: "user", Source: types.MessageSourceSkillWorkflow, Content: "workflow with no wrapper"},
		{Role: "system", Source: types.MessageSourceRuntimeEvent, Content: "[Hook: startup] injected"},
	}
	page, err := DisplayMessagesPage(msgs, 0, 10)
	if err != nil || page.Total != 3 {
		t.Fatalf("visible messages = %+v, err = %v", page, err)
	}
	for i, item := range page.Messages {
		if item.Content != msgs[i].Content {
			t.Fatalf("message %d = %q", i, item.Content)
		}
	}
}

func TestIndependentTaskFailuresWithReusedCallID(t *testing.T) {
	call := types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "again", Function: types.FunctionCall{Name: "task"}}}}
	failure := types.Message{Role: "tool", ToolCallID: "again", IsError: true, Content: "could not start"}
	got := DisplayMessages([]types.Message{call, failure, call, failure})
	if len(got) != 1 || len(got[0].Blocks) != 3 || got[0].Blocks[2].Content != "失败 2" {
		t.Fatalf("independent task attempts collapsed: %+v", got)
	}
}

func TestHistoryKeepsToolResultsAcrossRuntimeEvent(t *testing.T) {
	msgs := []types.Message{
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "a", Function: types.FunctionCall{Name: "shell"}}, {ID: "b", Function: types.FunctionCall{Name: "edit"}}}},
		{Role: "tool", ToolCallID: "a", Content: "shell result"},
		{Role: "user", Source: types.MessageSourceRuntimeEvent, Content: "notice"},
		{Role: "tool", ToolCallID: "b", Content: "edit failed", IsError: true},
	}
	got := DisplayMessages(msgs)
	if len(got) != 1 || len(got[0].Blocks) != 2 || !got[0].Blocks[1].IsError {
		t.Fatalf("displayed messages = %+v", got)
	}
	replay := ReplayMessages(msgs)
	if len(replay) != 2 || replay[1].Blocks[0].CallID != "b" {
		t.Fatalf("replayed messages = %+v", replay)
	}
}

func TestFailedTransientToolSurvivesHistoryReload(t *testing.T) {
	history := []types.Message{
		{Role: "user", Content: "inspect"},
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "r", Function: types.FunctionCall{Name: "read"}}}},
		{Role: "tool", ToolCallID: "r", IsError: true, Content: "file not found"},
	}
	first, err := DisplayMessagesPage(history, 0, 1)
	if err != nil || first.Total != 2 || !first.HasMore {
		t.Fatalf("failed read missing from page count: %+v, %v", first, err)
	}
	next, err := DisplayMessagesPage(history, first.NextOffset, 1)
	if err != nil || len(next.Messages) != 1 || len(next.Messages[0].Blocks) != 1 {
		t.Fatalf("failed read missing from page: %+v, %v", next, err)
	}
	block := next.Messages[0].Blocks[0]
	if block.ToolName != "read" || !block.IsError || block.Content != "file not found" {
		t.Fatalf("unexpected restored block: %+v", block)
	}
}

func TestDisplayMessagesRestoresGeneratedWebPOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "result.webp")
	data, err := base64.StdEncoding.DecodeString("UklGRh4AAABXRUJQVlA4TBEAAAAvAkAAAAfQ//73v/+BiOh/AAA=")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	msgs := []types.Message{
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "a", Function: types.FunctionCall{Name: "image_gen"}}, {ID: "b", Function: types.FunctionCall{Name: "image_gen"}}}},
		{Role: "tool", ToolCallID: "a", Content: "=> " + path + "\n" + path},
		{Role: "tool", ToolCallID: "b", Content: path},
	}
	got := DisplayMessages(msgs)
	if len(got) != 1 || len(got[0].Images) != 1 || got[0].Images[0] != (controlruntime.ImageRef{Path: path, Width: 3, Height: 2}) {
		t.Fatalf("images after reopening: %+v", got)
	}
}

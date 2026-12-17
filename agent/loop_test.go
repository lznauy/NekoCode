package agent

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools"
)

func TestSmallContextWindowDoesNotTriggerSyntheticBlocking(t *testing.T) {
	llm := &fakeLLM{tokens: []types.StreamToken{{Content: "done"}}}
	a := New(context.Background(), Config{
		Context: contextmgr.New(contextmgr.Config{
			SystemPrompt:  "test",
			ContextWindow: 1000,
		}),
		Model:  llm,
		Tools:  tools.New(),
		Policy: policy.New(),
	})

	result := a.Run("hello", nil, nil)
	if result.Error != nil {
		t.Fatalf("run error = %v", result.Error)
	}
	if llm.calls != 1 {
		t.Fatalf("model calls = %d, want 1", llm.calls)
	}
}

func TestFinishRunReturnsRecordedAnswerWithMetadata(t *testing.T) {
	a := newTestAgent()
	const finalText = "answer"
	msgCountBefore := a.deps.ctxMgr.Len()
	a.run.stopReason = policy.StopCompleted
	a.turnRunner.recordReasoningText(&reasoningResult{Action: actionChat, ActionInput: finalText, ReasoningContent: "reasoning"}, true)
	result := a.loopRunner.finishRun(nil)

	if result.FinalOutput != finalText {
		t.Fatalf("FinalOutput = %q, want %q", result.FinalOutput, finalText)
	}
	if a.deps.ctxMgr.Len() != msgCountBefore+1 {
		t.Fatalf("expected final answer persisted to context, msgs %d → %d", msgCountBefore, a.deps.ctxMgr.Len())
	}
	messages := a.deps.ctxMgr.Snapshot().Messages
	if messages[len(messages)-1].ReasoningContent != "reasoning" {
		t.Fatal("lost provider metadata")
	}
	last := lastAssistantContent(a.deps.ctxMgr.Build())
	if last != finalText {
		t.Fatalf("persisted assistant content = %q, want %q", last, finalText)
	}
}

// TestFinishRunDoesNotDoublePersistRecordableText ensures that when the final
// text was already recorded by a normal chat turn (recordable), finishRun does
// not append a duplicate assistant message.
func TestFinishRunDoesNotDoublePersistRecordableText(t *testing.T) {
	ctxMgr := contextmgr.New(contextmgr.Config{SystemPrompt: "test", ContextWindow: 128000})
	reg := tools.New()
	a := New(context.Background(), Config{Context: ctxMgr, Tools: reg})

	finalText := "all done"
	a.run.stopReason = policy.StopCompleted
	a.recordAnswer(types.Message{Content: finalText})

	msgCountBefore := a.deps.ctxMgr.Len()
	result := a.loopRunner.finishRun(nil)

	if result.FinalOutput != finalText {
		t.Fatalf("FinalOutput = %q, want %q", result.FinalOutput, finalText)
	}
	if a.deps.ctxMgr.Len() != msgCountBefore {
		t.Fatalf("expected no duplicate persist, msgs %d → %d", msgCountBefore, a.deps.ctxMgr.Len())
	}
}

func TestFinishRunDoesNotPersistNonRecordableText(t *testing.T) {
	ctxMgr := contextmgr.New(contextmgr.Config{SystemPrompt: "test", ContextWindow: 128000})
	reg := tools.New()
	a := New(context.Background(), Config{Context: ctxMgr, Tools: reg})

	a.turnRunner.recordReasoningText(&reasoningResult{
		Action:      actionChat,
		ActionInput: "draft answer from hook-retried turn",
	}, true)
	a.turnRunner.recordReasoningText(&reasoningResult{
		Action:          actionChat,
		ActionInput:     "malformed tool reply",
		GarbledToolCall: true,
	}, false)
	a.run.stopReason = policy.StopCompleted

	msgCountBefore := a.deps.ctxMgr.Len()
	result := a.loopRunner.finishRun(nil)

	if result.FinalOutput != "malformed tool reply" {
		t.Fatalf("FinalOutput = %q, want latest non-recordable text", result.FinalOutput)
	}
	if a.deps.ctxMgr.Len() != msgCountBefore {
		t.Fatalf("expected latest fallback to stay out of context, msgs %d → %d", msgCountBefore, a.deps.ctxMgr.Len())
	}
	last := lastAssistantContent(a.deps.ctxMgr.Build())
	if last != "draft answer from hook-retried turn" {
		t.Fatalf("persisted assistant content = %q, want previous recordable text", last)
	}
}

func TestInterruptedRunWithOutputKeepsFactsAndAppendsMarker(t *testing.T) {
	ctxMgr := contextmgr.New(contextmgr.Config{SystemPrompt: "test", ContextWindow: 128000})
	a := New(context.Background(), Config{Context: ctxMgr, Tools: tools.New()})

	// A completed earlier turn after a tool result stays untouched.
	ctxMgr.AddAssistant(types.Message{Content: "old tool", ToolCalls: []types.ToolCall{{
		ID: "old", Type: "function", Function: types.FunctionCall{Name: "read", Arguments: `{}`},
	}}})
	ctxMgr.AddToolResultsBatch([]contextmgr.ToolResultMsg{{
		Message: types.Message{Content: "old result", ToolCallID: "old"}, ToolName: "read",
	}})
	ctxMgr.Add("user", "follow-up")
	ctxMgr.AddAssistant(types.Message{Content: "completed answer after old tool"})

	before := ctxMgr.Snapshot()
	testutil.Check(t, a.loopRunner.startRun("long task", nil))
	for i := 0; i < 40; i++ {
		id := "call-" + strconv.Itoa(i)
		ctxMgr.AddAssistant(types.Message{Content: "working", ToolCalls: []types.ToolCall{{
			ID: id, Type: "function", Function: types.FunctionCall{Name: "edit", Arguments: `{}`},
		}}})
		ctxMgr.AddToolResultsBatch([]contextmgr.ToolResultMsg{{
			Message: types.Message{Content: "result", ToolCallID: id}, ToolName: "edit",
		}})
	}
	a.run.stopReason = policy.StopInterrupted
	result := a.loopRunner.finishRun(nil)
	a.loopRunner.settleTurnHistory(before, result)
	after := ctxMgr.Snapshot()

	if !result.Interrupted || result.FinalOutput != msgInterrupted {
		t.Fatalf("result = %+v, want interrupted", result)
	}
	// The executed tool calls are facts on disk — they must stay in the
	// context so the next turn knows what was already changed.
	if !containsMessage(after.Messages, "long task") {
		t.Fatalf("interrupted request was dropped from context: %+v", after.Messages)
	}
	if last := lastAssistantContent(a.deps.ctxMgr.Build()); last != "working" {
		t.Fatalf("executed tool turns were rolled back: last assistant = %q", last)
	}
	// The marker states where the turn stopped, so the model does not
	// assume the run completed.
	if !containsMessage(after.Messages, interruptedMarker) {
		t.Fatalf("interruption marker missing: %+v", after.Messages)
	}
}

func containsMessage(messages []types.Message, content string) bool {
	for _, message := range messages {
		if message.Content == content {
			return true
		}
	}
	return false
}

func TestInterruptedRunBeforeFirstToolDropsInputAndPreservesPriorHistory(t *testing.T) {
	ctxMgr := contextmgr.New(contextmgr.Config{SystemPrompt: "test", ContextWindow: 128000})
	a := New(context.Background(), Config{Context: ctxMgr, Tools: tools.New()})
	ctxMgr.Add("user", "previous")
	ctxMgr.AddAssistant(types.Message{Content: "previous answer"})
	before := ctxMgr.Snapshot()
	testutil.Check(t, a.loopRunner.startRun("current request", nil))

	a.run.stopReason = policy.StopInterrupted
	result := a.loopRunner.finishRun(nil)
	a.loopRunner.settleTurnHistory(before, result)

	if after := ctxMgr.Snapshot(); !sameConversation(after, before) {
		t.Fatalf("interruption before first tool changed history: before=%+v after=%+v", before, after)
	}
}

func sameConversation(a, b contextmgr.ManagerSnapshot) bool {
	return a.Archive == b.Archive &&
		reflect.DeepEqual(a.Messages, b.Messages) &&
		reflect.DeepEqual(a.Transcript, b.Transcript)
}

func lastAssistantContent(msgs []types.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" {
			return strings.TrimSpace(msgs[i].Content)
		}
	}
	return ""
}

func TestRunDurationIsFixedBeforeSummary(t *testing.T) {
	a, _ := newTestAgentWithLLM(types.StreamToken{Content: "done"})
	var elapsedAtSummary time.Duration
	result := a.Run("hello", nil, func(event protocol.StepEvent) {
		if event.Action == protocol.StepActionRunSummary {
			elapsedAtSummary = a.life.Duration()
		}
	})
	if result.Error != nil {
		t.Fatal(result.Error)
	}
	if elapsedAtSummary <= 0 || a.life.Duration() != elapsedAtSummary {
		t.Fatalf("summary duration = %v, completed duration = %v", elapsedAtSummary, a.life.Duration())
	}
}

func TestNoPathHint(t *testing.T) {
	a := preservedTestAgent(t, t.TempDir())
	model := &executionLLM{}
	a.deps.llmClient = model
	for step := 0; step < 2; step++ {
		a.run.step = step
		if _, err := a.modelRunner.callLLMForTool(a.getCtx(), "inspect absent.py"); err != nil {
			t.Fatal(err)
		}
		if got := messagesContain(model.messages[step], `User-supplied path: "absent.py"`); got {
			t.Fatalf("step %d: user-supplied path hint present=%v", step, got)
		}
	}
	snapshot := a.deps.ctxMgr.Snapshot()
	if messagesContain(snapshot.Messages, "User-supplied path:") || messagesContain(snapshot.Transcript, "User-supplied path:") {
		t.Fatal("first-turn path hint persisted in history")
	}
}

// A run whose LLM never answers (misconfigured model, dead endpoint) must
// not strand the user message in the context: the next attempt would send
// both copies together.
func TestFailedRunDoesNotStrandUserMessage(t *testing.T) {
	a := newTestAgent()
	llm := &failingLLM{}
	a.deps.llmClient = llm

	result := a.Run("broken question", nil, nil)
	if result.FinalOutput != "" || !errors.Is(result.Error, context.DeadlineExceeded) || result.StopReason != "execution_error" {
		t.Fatalf("model failure reported as completed: %+v", result)
	}
	snapshot := a.deps.ctxMgr.Snapshot()
	for _, m := range snapshot.Messages {
		if m.Role == "user" && m.Content == "broken question" {
			t.Fatal("unanswered user message was left stranded in the context")
		}
	}
	if llm.calls == 0 {
		t.Fatal("the LLM was never called")
	}
}

// A successful run keeps both the user message and the assistant answer.
func TestSuccessfulRunKeepsTurnInContext(t *testing.T) {
	a, _ := newTestAgentWithLLM(types.StreamToken{Content: "hello"})
	result := a.Run("real question", nil, nil)
	if result.Error != nil {
		t.Fatalf("run error: %v", result.Error)
	}
	snapshot := a.deps.ctxMgr.Snapshot()
	var hasUser, hasAssistant bool
	for _, m := range snapshot.Messages {
		if m.Role == "user" && m.Content == "real question" {
			hasUser = true
		}
		if m.Role == "assistant" && m.Content == "hello" {
			hasAssistant = true
		}
	}
	if !hasUser || !hasAssistant {
		t.Fatalf("answered turn was rolled back: user=%v assistant=%v", hasUser, hasAssistant)
	}
}

// The synthesize fallback is not a model response and must not be persisted:
// recording it would mark an unanswered run as answered and strand the user
// message even after the rollback fix.
func TestSynthesizeFallbackIsNotPersisted(t *testing.T) {
	a := newTestAgent()
	llm := &failingLLM{}
	a.deps.llmClient = llm
	before := a.deps.ctxMgr.Len()

	output := a.modelRunner.synthesize()

	if output != fallbackSynthesize {
		t.Fatalf("output = %q, want the fixed fallback", output)
	}
	if got := a.deps.ctxMgr.Len(); got != before {
		t.Fatalf("fallback was persisted: context grew from %d to %d", before, got)
	}
}

func TestFailedRunAfterCompactionRemovesUnansweredInput(t *testing.T) {
	for _, durable := range []bool{false, true} {
		a := newTestAgent()
		summaries := 0
		var m *contextmgr.Manager
		var hooks contextmgr.CompactionHooks
		cursor := 0
		if durable {
			hooks.Backup = func(string) error {
				base, tail, _ := m.TranscriptTail()
				cursor = base + len(tail)
				m.AcknowledgeTranscript(base, cursor)
				return nil
			}
		}
		m = contextmgr.New(contextmgr.Config{Compaction: hooks, ContextWindow: 16384, AutoCompactPercent: 1, Summarizer: func([]types.Message, string) (string, error) {
			summaries++
			return "<summary>Previous work.</summary>", nil
		}})
		a.deps.ctxMgr = m
		a.deps.llmClient = &failingLLM{}
		for range 8 {
			m.Add("user", strings.Repeat("previous ", 30))
			m.Add("assistant", "previous answer")
		}
		result := a.Run("currently unanswered", nil, nil)
		after := m.Snapshot()
		if summaries != 1 || result.Error == nil || containsMessage(after.Messages, "currently unanswered") || containsMessage(after.Transcript, "currently unanswered") || after.TranscriptBase != cursor {
			t.Fatalf("durable=%t summaries=%d result=%+v cursor=%d got=%d unanswered=%t", durable, summaries, result, cursor, after.TranscriptBase, containsMessage(after.Messages, "currently unanswered"))
		}
	}
}

func TestRunPublishesActualSummary(t *testing.T) {
	a, llm := newTestAgentWithLLM(types.StreamToken{Content: "hello"})
	var summaries []protocol.RunSummary
	result := a.Run("hi", nil, func(event protocol.StepEvent) {
		if event.Summary != nil {
			summaries = append(summaries, *event.Summary)
		}
	})
	if result.Error != nil || result.StopReason != "completed" || result.Steps != llm.calls || len(summaries) != 1 {
		t.Fatalf("result=%+v calls=%d summaries=%+v", result, llm.calls, summaries)
	}
	if summaries[0].StepCount != result.Steps || summaries[0].StopReason != result.StopReason {
		t.Fatalf("summary=%+v result=%+v", summaries[0], result)
	}
}

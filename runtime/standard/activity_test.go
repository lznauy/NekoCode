package standard

import (
	"context"
	"os"
	"strings"
	"testing"

	"nekocode/internal/i18n"
	"nekocode/internal/testutil"
	"nekocode/provider/types"
	controlruntime "nekocode/runtime"
	"nekocode/runtime/api"
	backgroundresult "nekocode/runtime/internal/background/result"
	"nekocode/session"
)

func TestSessionTurnsInspectResumedCalls(t *testing.T) {
	call := func(id string) types.ToolCall {
		return types.ToolCall{ID: id, Function: types.FunctionCall{Name: "read", Arguments: `{"path":"a.go"}`}}
	}
	prompt := "First turn\n" + strings.Repeat("长提问", 120)
	messages := []types.Message{
		{Role: "user", Content: prompt},
		{Role: "assistant", ToolCalls: []types.ToolCall{call("same"), call("missing")}, ReasoningContent: "private", Content: "tool commentary"},
		{Role: "user", Source: types.MessageSourceRuntimeEvent, Content: "internal event"},
		{Role: "tool", ToolCallID: "same", Content: "first result"},
		{Role: "assistant", Content: "done"},
		{Role: "user", Content: "Second turn"},
		{Role: "assistant", ToolCalls: []types.ToolCall{call("same")}},
		{Role: "user", Source: "user", Content: "steer current run"},
		{Role: "tool", ToolCallID: "same", Content: "error result", IsError: true},
		{Role: "user", Source: types.MessageSourceRuntimeEvent, Content: "internal wake"},
		{Role: "assistant", Content: "background reply"},
	}
	for i := range messages {
		// First turn illustrates legacy records without run attribution.
		actor := types.MessageActor{}
		if i >= 5 {
			actor.RunID = "second"
		}
		if i >= 9 {
			actor.RunID = "wake"
		}
		messages[i].Actor = actor
	}
	reader, id := activityFixture(t, messages)
	turns, err := reader.SessionTurns(context.Background(), id)
	if err != nil || len(turns) != 3 || !strings.HasPrefix(turns[0].Prompt, "First turn") || turns[1].Prompt != "Second turn" || turns[2].Prompt != "" {
		t.Fatalf("turns = %#v, err = %v", turns, err)
	}
	if len(turns[0].Calls) != 2 || len(turns[1].Calls) != 1 || turns[0].Calls[1].ResultSequence != 0 {
		t.Fatalf("calls = %#v", turns)
	}
	for i, want := range []struct{ prompt, answer string }{{prompt, "done"}, {"Second turn\n\nsteer current run", ""}, {"", "background reply"}} {
		exchange, err := reader.SessionTurnText(id, turns[i])
		if err != nil || exchange.Prompt != want.prompt || exchange.Answer != want.answer {
			t.Fatalf("turn %d: %+v, %v", i, exchange, err)
		}
	}
	if _, err := reader.SessionTurnText("other", turns[0]); err == nil {
		t.Fatal("accepted turn from stale session")
	}
	for i, want := range []string{"first result", "error result"} {
		block, err := reader.SessionCallDetail(id, turns[i].Calls[0])
		if err != nil || block.Args != `{"path":"a.go"}` || block.Content != want || block.IsError != (i == 1) {
			t.Fatalf("detail = %#v, err = %v", block, err)
		}
	}
	if _, err := reader.SessionCallDetail("another-session", turns[0].Calls[0]); err == nil {
		t.Fatal("accepted stale session")
	}
}

func TestSessionCallOwnershipSurvivesReusedIDs(t *testing.T) {
	call := types.ToolCall{ID: "same", Function: types.FunctionCall{Name: "shell", Arguments: `{"command":"echo hello"}`}}
	one, two := types.MessageActor{RunID: "a"}, types.MessageActor{RunID: "b"}
	messages := []types.Message{
		{Role: "user", Actor: one, Content: "ask a"},
		{Role: "assistant", Actor: one, ToolCalls: []types.ToolCall{call}},
		{Role: "tool", Actor: one, ToolCallID: call.ID, Content: "first"},
		{Role: "user", Actor: two, Content: "ask b"},
		{Role: "assistant", Actor: two, ToolCalls: []types.ToolCall{call}},
		{Role: "tool", Actor: one, ToolCallID: call.ID, Content: "late"},
		{Role: "tool", Actor: two, ToolCallID: call.ID, Content: "second"},
	}
	reader, id := activityFixture(t, messages)
	turns, err := reader.SessionTurns(t.Context(), id)
	if err != nil || len(turns) != 2 || len(turns[0].Calls) != 1 || len(turns[1].Calls) != 1 {
		t.Fatalf("turns = %+v, err = %v", turns, err)
	}
	a, b := turns[0].Calls[0], turns[1].Calls[0]
	if got, err := reader.SessionCallDetail(id, b); err != nil || got.Content != "second" {
		t.Fatalf("delayed result displaced current call: %+v %v", got, err)
	}
	stale := a
	stale.Sequence = b.Sequence
	stale.ResultSequence = b.ResultSequence
	if _, err := reader.SessionCallDetail(id, stale); err == nil {
		t.Error("stale selection returned another run's call")
	}
	a.ResultSequence = b.ResultSequence
	if _, err := reader.SessionCallDetail(id, a); err == nil {
		t.Error("tool call paired with another run's result")
	}
}

func TestSessionToolPreviewSummarizesBeforeClipping(t *testing.T) {
	args := `{"prompt":"` + strings.Repeat("长说明", 200) + `","title":"检查工作区"}`
	reader, id := activityFixture(t, []types.Message{
		{Role: "user", Content: "检查改动"},
		{Role: "assistant", ToolCalls: []types.ToolCall{
			{ID: "submit", Function: types.FunctionCall{Name: "task_submit", Arguments: args}},
			{ID: "page", Function: types.FunctionCall{Name: "task_result", Arguments: `{"cursor":"page.123456"}`}},
		}},
	})
	turns, err := reader.SessionTurns(i18n.WithLanguage(t.Context(), i18n.Chinese), id)
	if err != nil || len(turns) != 1 || len(turns[0].Calls) != 2 {
		t.Fatalf("turns = %+v, err = %v", turns, err)
	}
	calls := turns[0].Calls
	if calls[0].ArgsPreview != "检查工作区" || calls[1].ArgsPreview != "读取下一页" {
		t.Fatalf("previews = %+v", calls)
	}
	detail, err := reader.SessionCallDetail(id, calls[0])
	if err != nil || detail.Args != args {
		t.Fatalf("original parameters lost: %+v %v", detail, err)
	}
}

func activityFixture(t *testing.T, messages []types.Message) (api.SessionActivityReader, string) {
	t.Helper()
	rt, id := historyFixture(t, messages)
	return rt.SessionActivityReader(), id
}

func historyFixture(t *testing.T, messages []types.Message) (*controlruntime.Runtime, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	manager := session.New(cwd)
	saved := manager.Current()
	saved.ContextRole = types.RoleIdentity{ID: "builtin/default", Revision: "test"}
	saved.Transcript = messages
	for i := range saved.Transcript {
		saved.Transcript[i].Actor.RoleIdentity = saved.ContextRole
	}
	saved.Messages = types.CloneMessages(saved.Transcript)
	if err := manager.Save(saved); err != nil {
		t.Fatal(err)
	}
	rt, err := New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testutil.Cleanup(t, rt.Close) })
	if err := rt.ResumeSession(saved.ID); err != nil {
		t.Fatal(err)
	}
	return rt, saved.ID
}

func TestCompletionTurnsFollowOriginalDemandAcrossQuestions(t *testing.T) {
	notice := func(id string) string { return backgroundresult.NewNotice(id).Prompt() }
	msg := func(id, role, source, content string) types.Message {
		return types.Message{Actor: types.MessageActor{RunID: id}, Role: role, Source: source, Content: content}
	}
	review := func(id, owner string) types.Message {
		event := msg(id, "user", types.MessageSourceRuntimeEvent, notice(owner))
		if id == "review2" {
			event.ReviewPlanID = owner
			event.Content = notice("B") // Persisted identity takes precedence over rendered text.
		}
		return event
	}
	call := msg("review1", "assistant", "", "")
	call.ToolCalls = []types.ToolCall{{ID: "lookup", Function: types.FunctionCall{Name: "read", Arguments: "{}"}}}
	result := msg("review1", "tool", "", "worker output")
	result.ToolCallID = "lookup"
	events := []types.Message{
		msg("A", "user", "user", "first question"), msg("A", "assistant", "", "delegated"),
		msg("B", "user", "user", notice("A")), msg("B", "assistant", "", "second answer"),
		review("review1", "A"), call, result, msg("review1", "assistant", "", "first review"),
		review("review2", "A"), msg("review2", "assistant", "", "final review"),
		review("review3", "missing"), msg("review3", "assistant", "", "independent result"),
	}
	reader, id := activityFixture(t, events)
	turns, err := reader.SessionTurns(t.Context(), id)
	if err != nil || len(turns) != 3 {
		t.Fatalf("turns = %v, err = %v", turns, err)
	}
	for i, want := range []api.TurnText{
		{Prompt: "first question", Answer: "final review"}, {Prompt: notice("A"), Answer: "second answer"}, {Answer: "independent result"},
	} {
		got, err := reader.SessionTurnText(id, turns[i])
		if err != nil || got != want || turns[i].BackgroundReview != (i == 2) {
			t.Fatalf("turn %d = %+v, err = %v", i, got, err)
		}
	}
	if len(turns[0].Calls) != 1 || len(turns[1].Calls) != 0 {
		t.Fatal("call assigned to wrong question")
	}
	b, err := reader.SessionCallDetail(id, turns[0].Calls[0])
	if err != nil || b.Content != "worker output" {
		t.Fatalf("call detail = %v, err = %v", b, err)
	}
}

func TestCompletionAfterLegacyTurnKeepsUnrelatedAnswer(t *testing.T) {
	wake := types.MessageActor{RunID: "new-review"}
	reader, id := activityFixture(t, []types.Message{
		{Role: "user", Content: "Old question"},
		{Role: "assistant", Content: "Old answer"},
		{Role: "user", Source: types.MessageSourceRuntimeEvent, Actor: wake, Content: backgroundresult.NewNotice("other-plan").Prompt()},
		{Role: "assistant", Actor: wake, Content: "Background result"},
	})
	turns, err := reader.SessionTurns(t.Context(), id)
	if err != nil || len(turns) != 2 || !turns[1].BackgroundReview {
		t.Fatalf("turns = %+v, err = %v", turns, err)
	}
	for i, want := range []api.TurnText{{Prompt: "Old question", Answer: "Old answer"}, {Answer: "Background result"}} {
		if got, err := reader.SessionTurnText(id, turns[i]); err != nil || got != want {
			t.Fatalf("turn %d: got %+v, err %v; want %+v", i, got, err, want)
		}
	}
}

func TestSessionActivityReturnsFullReasoningForTurnsAndCalls(t *testing.T) {
	longCallReasoning := strings.Repeat("步骤分析：", 10000) + "CALL_TAIL_MARKER"
	longAnswerReasoning := strings.Repeat("总结推理：", 10000) + "ANSWER_TAIL_MARKER"
	reader, id := activityFixture(t, []types.Message{
		{Role: "user", Actor: types.MessageActor{RunID: "r1"}, Content: "Turn with answer reasoning"},
		{Role: "assistant", Actor: types.MessageActor{RunID: "r1"}, ReasoningContent: longCallReasoning, ToolCalls: []types.ToolCall{
			{ID: "c1", Function: types.FunctionCall{Name: "read", Arguments: `{"path":"a.go"}`}},
		}},
		{Role: "tool", Actor: types.MessageActor{RunID: "r1"}, ToolCallID: "c1", Content: "file body"},
		{Role: "assistant", Actor: types.MessageActor{RunID: "r1"}, ReasoningContent: longAnswerReasoning, Content: "Final answer"},
		{Role: "user", Actor: types.MessageActor{RunID: "r2"}, Content: "Interrupted turn"},
		{Role: "assistant", Actor: types.MessageActor{RunID: "r2"}, ReasoningContent: "interrupted draft reasoning", ToolCalls: []types.ToolCall{
			{ID: "c2", Function: types.FunctionCall{Name: "shell", Arguments: `{"command":"pwd"}`}},
		}},
		{Role: "user", Actor: types.MessageActor{RunID: "r3"}, Content: "Answer without own reasoning"},
		{Role: "assistant", Actor: types.MessageActor{RunID: "r3"}, ReasoningContent: "tool-only reasoning", ToolCalls: []types.ToolCall{
			{ID: "c3", Function: types.FunctionCall{Name: "read", Arguments: `{"path":"b.go"}`}},
		}},
		{Role: "tool", Actor: types.MessageActor{RunID: "r3"}, ToolCallID: "c3", Content: "ok"},
		{Role: "assistant", Actor: types.MessageActor{RunID: "r3"}, Content: "Plain answer"},
	})

	turns, err := reader.SessionTurns(t.Context(), id)
	if err != nil || len(turns) != 3 {
		t.Fatalf("turns = %+v, err = %v", turns, err)
	}

	// Turn 0: full answer reasoning and full call reasoning (neither truncated past 64KB).
	t0, err := reader.SessionTurnText(id, turns[0])
	if err != nil || t0.Answer != "Final answer" || t0.Reasoning != longAnswerReasoning {
		t.Fatalf("turn 0 reasoning mismatch: err=%v len=%d suffix=%v", err, len(t0.Reasoning), strings.HasSuffix(t0.Reasoning, "ANSWER_TAIL_MARKER"))
	}
	c0, err := reader.SessionCallDetail(id, turns[0].Calls[0])
	if err != nil || c0.Content != "file body" || c0.Reasoning != longCallReasoning {
		t.Fatalf("call 0 reasoning mismatch: err=%v len=%d suffix=%v", err, len(c0.Reasoning), strings.HasSuffix(c0.Reasoning, "CALL_TAIL_MARKER"))
	}

	// Turn 1: no final answer yet -> falls back to latest assistant reasoning in the turn.
	t1, err := reader.SessionTurnText(id, turns[1])
	if err != nil || t1.Answer != "" || t1.Reasoning != "interrupted draft reasoning" {
		t.Fatalf("turn 1 fallback reasoning = %+v, err = %v", t1, err)
	}

	// Turn 2: final answer has no reasoning -> overview does not misattribute earlier tool reasoning.
	t2, err := reader.SessionTurnText(id, turns[2])
	if err != nil || t2.Answer != "Plain answer" || t2.Reasoning != "" {
		t.Fatalf("turn 2 leaked tool reasoning into answer overview: %+v, err = %v", t2, err)
	}
	c2, err := reader.SessionCallDetail(id, turns[2].Calls[0])
	if err != nil || c2.Reasoning != "tool-only reasoning" {
		t.Fatalf("turn 2 call detail reasoning = %+v, err = %v", c2, err)
	}
}

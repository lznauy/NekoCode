package connect

import (
	"nekocode/protocol"
	"strings"
	"testing"

	controlruntime "nekocode/runtime"
)

func TestTranslateDropsProgressEvents(t *testing.T) {
	progress := []controlruntime.EventType{
		controlruntime.EventInputAccepted,
		controlruntime.EventReasoningDelta,
		controlruntime.EventPhaseChanged,
		controlruntime.EventToolStarted,
		controlruntime.EventToolBlocked,
		controlruntime.EventToolPreview,
		controlruntime.EventToolCompleted,
		controlruntime.EventSubAgentStarted,
		controlruntime.EventSubAgentEnded,
		controlruntime.EventTodosUpdated,
		controlruntime.EventRunStarted,
		controlruntime.EventSessionChanged,
		controlruntime.EventConnectorStatus,
		controlruntime.EventMetricsUpdated,
	}
	for _, typ := range progress {
		if got := Translate(controlruntime.Event{Type: typ}); got != nil {
			t.Fatalf("Translate(%s) = %v, want nil (progress events must not reach IM)", typ, got)
		}
	}
}

func TestTranslatePreviewAndResult(t *testing.T) {
	intents := Translate(controlruntime.Event{
		Type:    controlruntime.EventAssistantDelta,
		RunID:   "r1",
		Payload: controlruntime.DeltaPayload{Delta: "hello"},
	})
	if len(intents) != 1 || intents[0].Kind != IntentPreview || intents[0].Text != "hello" || intents[0].RunID != "r1" {
		t.Fatalf("delta intents = %+v", intents)
	}

	intents = Translate(controlruntime.Event{
		Type:    controlruntime.EventRunDone,
		RunID:   "r1",
		Payload: controlruntime.RunResult{Output: "done!"},
	})
	if len(intents) != 1 || intents[0].Kind != IntentResult || intents[0].Text != "done!" {
		t.Fatalf("run_done intents = %+v", intents)
	}

	// A failed run must always produce a message — silence on failure is the
	// worst possible IM behavior.
	intents = Translate(controlruntime.Event{
		Type:    controlruntime.EventRunFailed,
		RunID:   "r1",
		Payload: controlruntime.RunResult{Error: "boom"},
	})
	if len(intents) != 1 || intents[0].Kind != IntentFailed || !strings.Contains(intents[0].Text, "boom") {
		t.Fatalf("run_failed intents = %+v", intents)
	}

	intents = Translate(controlruntime.Event{Type: controlruntime.EventRunCancelled, RunID: "r1"})
	if len(intents) != 1 || intents[0].Kind != IntentStopped {
		t.Fatalf("run_aborted intents = %+v", intents)
	}
}

func TestFailedRunDeliversPartialOutput(t *testing.T) {
	const partial = "Processed 2 of 3 files."
	intents := Translate(controlruntime.Event{
		Type:    controlruntime.EventRunFailed,
		RunID:   "r1",
		Payload: controlruntime.RunResult{Output: partial, Error: "third file unavailable"},
	})
	if len(intents) != 1 || intents[0].Kind != IntentFailed || intents[0].RunID != "r1" ||
		!strings.Contains(intents[0].Text, partial) || !strings.Contains(intents[0].Text, "third file unavailable") {
		t.Fatalf("failure message lost the output or error: %+v", intents)
	}
}

func TestTranslatePreviewReset(t *testing.T) {
	intents := Translate(controlruntime.Event{Type: controlruntime.EventAssistantReset, RunID: "r1"})
	if len(intents) != 1 || intents[0].Kind != "preview_reset" || intents[0].RunID != "r1" {
		t.Fatalf("reset intents = %+v", intents)
	}
	if deliverable(intents[0], Capabilities{}) {
		t.Fatal("preview reset delivered to a channel without editable previews")
	}
}

func TestTranslateSystemMessage(t *testing.T) {
	// Command output (e.g. /connect, /model) must reach the chat as a
	// distinct IntentSystem, not be dropped as a progress event.
	intents := Translate(controlruntime.Event{
		Type:    controlruntime.EventSystemMessage,
		RunID:   "r1",
		Payload: controlruntime.MessagePayload{Content: "Connected devices: none"},
	})
	if len(intents) != 1 || intents[0].Kind != IntentSystem || intents[0].Text != "Connected devices: none" {
		t.Fatalf("system intents = %+v", intents)
	}

	// Empty system messages are dropped.
	if got := Translate(controlruntime.Event{
		Type:    controlruntime.EventSystemMessage,
		Payload: controlruntime.MessagePayload{Content: "   "},
	}); got != nil {
		t.Fatalf("empty system message = %v, want nil", got)
	}
}

func TestTranslateApprovalIntent(t *testing.T) {
	view := controlruntime.ApprovalView{
		Approval: (&controlruntime.ApprovalContext{Scope: controlruntime.ApprovalScopeProject}).WithDecisionOptions("bash"),
		ID:       "a1",
		ToolName: "bash",
		Args:     map[string]any{"command": "rm -rf /tmp/x"},
	}
	intents := Translate(controlruntime.Event{Type: controlruntime.EventApprovalRequested, Payload: view})
	if len(intents) != 1 {
		t.Fatalf("approval intents = %+v", intents)
	}
	in := intents[0]
	if in.Kind != IntentApproval || in.ID != "a1" || in.Approval == nil {
		t.Fatalf("approval intent = %+v", in)
	}
	if !strings.Contains(in.Text, "rm -rf") || !strings.Contains(in.Text, "/approve a1") {
		t.Fatalf("approval text = %q", in.Text)
	}
	var ids []string
	for _, a := range in.Actions {
		ids = append(ids, a.ID)
	}
	want := []string{ActionOnce, ActionAlways, ActionReject}
	if strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Fatalf("action ids = %v, want %v", ids, want)
	}
}

func TestTranslateResolvedIntents(t *testing.T) {
	intents := Translate(controlruntime.Event{
		Type:    controlruntime.EventApprovalResolved,
		Payload: controlruntime.ApprovalView{ID: "a1", Status: controlruntime.ApprovalApproved},
	})
	if len(intents) != 1 || intents[0].Verdict != "已批准" {
		t.Fatalf("approval_resolved intents = %+v", intents)
	}
	intents = Translate(controlruntime.Event{
		Type:    controlruntime.EventQuestionResolved,
		Payload: controlruntime.QuestionView{ID: "q_1"},
	})
	if len(intents) != 1 || intents[0].Kind != IntentQuestionResolved || intents[0].ID != "q_1" {
		t.Fatalf("question_resolved intents = %+v", intents)
	}
}

func TestDeliverableGatesPreviewOnEditMessages(t *testing.T) {
	for _, kind := range []IntentKind{IntentPreview, IntentPreviewReset, IntentPreviewEnd} {
		in := Intent{Kind: kind}
		if deliverable(in, Capabilities{}) || !deliverable(in, Capabilities{EditMessages: true}) {
			t.Errorf("preview event %s must only reach edit-capable channels", kind)
		}
	}
	// Resolved intents go to every channel: text-only channels use them for
	// bookkeeping (clearing pending-question trackers).
	resolved := Intent{Kind: IntentQuestionResolved}
	if !deliverable(resolved, Capabilities{}) {
		t.Fatal("resolved intents must reach every channel")
	}
}

func TestApprovalDecisionAndVerdict(t *testing.T) {
	d, err := ApprovalDecisionFor(ActionAlways)
	if err != nil || !d.Allowed || !d.Remember {
		t.Fatalf("always decision = %+v, %v", d, err)
	}
	if _, err := ApprovalDecisionFor("bogus"); err == nil {
		t.Fatal("unknown action must error")
	}
	if VerdictForAction(ActionAlways) != "已记住并允许" {
		t.Fatalf("always verdict = %q", VerdictForAction(ActionAlways))
	}
	if !IsResolvedErr(errString("runtime: approval a1 already resolved")) {
		t.Fatal("already-resolved error not detected")
	}
	for _, msg := range []string{"runtime: approval a1 expired", "runtime: question q1 expired"} {
		if !IsResolvedErr(errString(msg)) {
			t.Fatalf("expired request misclassified: %s", msg)
		}
	}
	if ApprovalVerdict(controlruntime.ApprovalExpired) != "已过期" {
		t.Fatal("missing expired approval verdict")
	}
	if IsResolvedErr(errString("connection refused")) || IsResolvedErr(errString("auth token expired")) {
		t.Fatal("unrelated error misclassified as resolved")
	}
}

func TestApprovalActionsHideRememberForOnceScope(t *testing.T) {
	actions := ApprovalActions(controlruntime.ApprovalView{Approval: (&controlruntime.ApprovalContext{Scope: controlruntime.ApprovalScopeOnce}).WithDecisionOptions("shell")})
	if len(actions) != 2 || actions[0].ID != ActionOnce || actions[1].ID != ActionReject {
		t.Fatalf("once-scope actions = %+v", actions)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func TestApprovalActionsUseBackendScopes(t *testing.T) {
	for _, tool := range []string{"shell", "workspace"} {
		req := protocol.NewApprovalRequest(tool, nil, protocol.ConfirmKindPermission, &protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject, RememberRules: []protocol.ApprovalRememberRule{{Tool: "shell", Literal: "echo $x", Lifetime: "session"}}})
		view := controlruntime.ApprovalView{ID: "scoped", ToolName: tool, Approval: req.Approval}
		actions := ApprovalActions(view)
		if len(actions) != 3 || actions[1].ID != ActionAlways || actions[1].Label != req.Approval.Options[1].Label {
			t.Fatalf("actions=%+v", actions)
		}
		if tool == "workspace" && actions[0].Label != "本次会话允许" {
			t.Fatalf("workspace=%+v", actions)
		}
		if !strings.Contains(ApprovalText(view), req.Approval.Options[1].Label) {
			t.Fatal("text did not use backend choice")
		}
	}
}

func TestPlainQuestionReplyTargetsItsOwnPendingRequest(t *testing.T) {
	tracker := NewQuestionTracker()
	old := questionView("q_1", false)
	tracker.Add(old)
	tracker.Add(questionView("q_2", false))
	intent := Translate(controlruntime.Event{Type: controlruntime.EventQuestionRequested, Payload: old})[0]
	_, command, found := strings.Cut(intent.Text, "/answer ")
	if !found {
		t.Fatal("missing answer command")
	}
	prefix, _, found := strings.Cut(command, "<回答内容>")
	if !found {
		t.Fatal("missing answer placeholder")
	}
	id, answer := ParseAnswerCommand("/answer " + prefix + "Beta")
	_, resolved, err := tracker.BuildReply(id, answer)
	if err != nil || resolved != old.ID {
		t.Fatalf("answer from first message targets %q, want %q: %v", resolved, old.ID, err)
	}
}

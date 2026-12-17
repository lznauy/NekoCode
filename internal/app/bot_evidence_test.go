package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"nekocode/agent/contextmgr"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/session"
	toolcore "nekocode/tools/core"
	"nekocode/tools/refbridge"
)

func TestEvidenceQuerySurvivesSaveRestoreWithoutReturningPaths(t *testing.T) {
	b := newPersistTestBot(t)
	evidence := protocol.ToolEvidence{Schema: 1, Executions: []protocol.ExecutionReceipt{{ID: uuid.NewString(), Tool: "shell", Status: "error", Execution: protocol.ExecutionIdentity{RunID: "run"}, Artifact: protocol.ToolOutputArtifact{Path: "/private/receipt-path"}}}}
	b.sessions.ctxMgr.AddToolResultsBatch([]contextmgr.ToolResultMsg{{ToolName: "shell", Message: types.Message{ToolCallID: "old-call", Content: "display", ToolEvidence: evidence}}})
	ctx := referenceActorContext(t, b)
	page, err := b.readContextReferences(ctx, refbridge.Query{Kind: refbridge.EvidenceKind, Limit: 20})
	if err != nil || len(page.Evidence) != 1 {
		t.Fatalf("%+v %v", page, err)
	}
	id := page.Evidence[0].ID
	for range 2 {
		if err := b.saveSession(); err != nil {
			t.Fatal(err)
		}
		if err := b.ResumeSession(b.CurrentSessionID()); err != nil {
			t.Fatal(err)
		}
		result := b.ag.Executor().ExecuteBatch(t.Context(), []toolcore.ToolCallItem{{ID: "inspect", Name: "evidence", Args: map[string]any{"action": "inspect", "id": id}}})[0]
		if result.Error != "" || strings.Contains(result.Output, "/private/") {
			t.Fatalf("unsafe evidence output: %+v", result)
		}
		var inspected refbridge.Page
		if err := json.Unmarshal([]byte(result.Output), &inspected); err != nil || inspected.Status != "recorded" || inspected.Evidence[0].ReceiptID != evidence.Executions[0].ID {
			t.Fatalf("wrong restored evidence: %+v %v", inspected, err)
		}
	}
	if _, err := b.NewSession(); err != nil {
		t.Fatal(err)
	}
	inspected, err := b.readContextReferences(referenceActorContext(t, b), refbridge.Query{Kind: refbridge.EvidenceKind, Limit: 20, ID: id})
	if err != nil || inspected.Status != "missing" || len(inspected.Evidence) != 0 {
		t.Fatal("old session evidence resolved")
	}
}

func TestParentEvidenceQueryPinsTaskAttemptAndHandoffAssociations(t *testing.T) {
	b := newPersistTestBot(t)
	child, err := session.OpenSubagent(b.CurrentSessionID(), "child", b.cwd, false)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, child.Close)
	makeRecord := func(attempt string) types.Message {
		return types.Message{Role: "tool", ToolCallID: "same-call", Content: "returned", ToolEvidence: protocol.ToolEvidence{Schema: 1, Executions: []protocol.ExecutionReceipt{{ID: uuid.NewString(), Tool: "shell", Status: "error", Execution: protocol.ExecutionIdentity{TaskID: "child", AttemptID: attempt}, Artifact: protocol.ToolOutputArtifact{Path: "/private/child-artifact"}}}}}
	}
	child.SetDelegator(types.MessageActor{RoleIdentity: b.TaskRoleScope().Role})
	if err := child.Begin("explore", "first", nil); err != nil {
		t.Fatal(err)
	}
	firstAttempt := child.Snapshot().Subagent.CurrentAttempt().ID
	if err := child.Checkpoint(contextmgr.ManagerSnapshot{Transcript: []types.Message{makeRecord(firstAttempt)}}, "completed", "done"); err != nil {
		t.Fatal(err)
	}
	ctx := referenceActorContext(t, b)
	q := refbridge.Query{Kind: refbridge.EvidenceKind, TaskID: "child", AttemptID: firstAttempt, Limit: 20}
	page, err := b.readContextReferences(ctx, q)
	if err != nil || len(page.Evidence) != 1 {
		t.Fatalf("first=%+v %v", page, err)
	}
	firstID := page.Evidence[0].ID
	if err := child.Begin("explore", "second", nil); err != nil {
		t.Fatal(err)
	}
	secondAttempt := child.Snapshot().Subagent.CurrentAttempt().ID
	if err := child.Checkpoint(contextmgr.ManagerSnapshot{TranscriptBase: 1, TranscriptLazy: true, Transcript: []types.Message{makeRecord(secondAttempt)}}, "completed", "done again"); err != nil {
		t.Fatal(err)
	}
	q.AttemptID = secondAttempt
	page, err = b.readContextReferences(ctx, q)
	if err != nil || len(page.Evidence) != 1 || page.Evidence[0].Sequence != 2 || page.HasMore {
		t.Fatalf("second escaped range=%+v %v", page, err)
	}
	secondID := page.Evidence[0].ID
	q.ID = firstID
	wrong, err := b.readContextReferences(ctx, q)
	if err != nil || wrong.Status != "wrong_scope" {
		t.Fatalf("cross attempt=%+v %v", wrong, err)
	}
	q.ID = secondID
	inspected, err := b.readContextReferences(ctx, q)
	if err != nil || inspected.Status != "recorded" {
		t.Fatalf("own attempt=%+v %v", inspected, err)
	}
	data, _ := json.Marshal(inspected)
	if strings.Contains(string(data), "/private/") {
		t.Fatal("parent query exposed child artifact path")
	}
	unknownID := "evidence.2." + strings.Repeat("a", 64)
	associations := b.handoffEvidence(ctx, b.CurrentSessionID(), "child", secondAttempt, []string{secondID, firstID, unknownID})
	for _, want := range []string{`"status":"resolved"`, `"execution_status":"error"`, `"status":"wrong_scope"`, `"status":"unknown"`} {
		if !strings.Contains(associations, want) {
			t.Fatalf("missing %s in %s", want, associations)
		}
	}
	if text := b.handoffEvidence(ctx, b.CurrentSessionID(), "child", "unknown-attempt", []string{secondID}); !strings.Contains(text, `"status":"error"`) {
		t.Fatal("unavailable source not surfaced")
	}
	childCtx := protocol.WithExecutionIdentity(ctx, protocol.ExecutionIdentity{TaskID: "other-child", AttemptID: "a"})
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	for name, denied := range map[string]context.Context{"child": childCtx, "cancelled": cancelled, "missing store": t.Context()} {
		output := b.handoffEvidence(denied, b.CurrentSessionID(), "child", secondAttempt, []string{secondID, firstID})
		if strings.Count(output, `"status":"error"`) != 2 || strings.Contains(output, "receipt_id") {
			t.Errorf("%s association exposed evidence: %s", name, output)
		}
	}
	if _, err := b.readContextReferences(childCtx, q); err == nil {
		t.Fatal("child selected sibling scope")
	}
	badStore := toolcore.WithOutputStore(ctx, toolcore.NewOutputStore(t.TempDir()))
	if _, err := b.readContextReferences(badStore, q); err == nil {
		t.Fatal("foreign executor selected child")
	}
	q.TaskID = "../child"
	if _, err := b.readContextReferences(ctx, q); err == nil || strings.Contains(err.Error(), b.cwd) {
		t.Fatal("path selector accepted or leaked", err)
	}
	parentBeforeSwitch := b.CurrentSessionID()
	if _, err := b.NewSession(); err != nil {
		t.Fatal(err)
	}
	if output := b.handoffEvidence(referenceActorContext(t, b), parentBeforeSwitch, "child", secondAttempt, []string{secondID}); !strings.Contains(output, `"status":"error"`) {
		t.Fatal("association did not retain its original parent scope")
	}
	q.TaskID = "child"
	if _, err := b.readContextReferences(referenceActorContext(t, b), q); err == nil {
		t.Fatal("parent switch retained child authority")
	}
}

func TestModelEvidenceReferencesRestoreAndActorIsolation(t *testing.T) {
	b := newPersistTestBot(t)
	receipt := protocol.ExecutionReceipt{ID: uuid.NewString(), Tool: "shell", Status: "error"}
	b.sessions.ctxMgr.AddToolResultsBatch([]contextmgr.ToolResultMsg{{ToolName: "shell", Message: types.Message{ToolCallID: "receipt-call", Content: "visible", ToolEvidence: protocol.ToolEvidence{Schema: 1, Executions: []protocol.ExecutionReceipt{receipt}}}}})
	scope := b.CurrentSessionID()
	page, err := b.readContextReferences(referenceActorContext(t, b), refbridge.Query{Limit: 20, Kind: refbridge.EvidenceKind})
	if err != nil {
		t.Fatal(err)
	}
	if page.Unavailable || len(page.Evidence) != 1 {
		t.Fatalf("pending metadata: %+v", page)
	}
	id := page.Evidence[0].ID
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	if err := b.ResumeSession(scope); err != nil {
		t.Fatal(err)
	}
	page, err = b.readContextReferences(referenceActorContext(t, b), refbridge.Query{Limit: 20, Kind: refbridge.EvidenceKind})
	if err != nil {
		t.Fatal(err)
	}
	if page.Unavailable || len(page.Evidence) != 1 || page.Evidence[0].ID != id {
		t.Fatalf("restored metadata: %+v", page)
	}
	messages, err := b.sessions.ctxMgr.PrepareRequest(t.Context(), contextmgr.ModelRequest{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, msg := range messages {
		if strings.Contains(msg.Content, `"kind":"evidence_references"`) && strings.Contains(msg.Content, id) {
			found = true
		}
	}
	if found {
		t.Fatal("model received unsolicited restored evidence reference")
	}
	wrongStore := toolcore.WithOutputStore(t.Context(), toolcore.NewOutputStore(t.TempDir()))
	child := protocol.WithExecutionIdentity(t.Context(), protocol.ExecutionIdentity{TaskID: "child", AttemptID: "attempt"})
	for _, ctx := range []context.Context{wrongStore, child} {
		if rejected, err := b.contextReferences(ctx, scope, refbridge.Query{Kind: refbridge.EvidenceKind, Limit: 20}); err == nil || len(rejected.Evidence) != 0 {
			t.Fatal("foreign actor received main evidence")
		}
	}
	if _, err := b.contextReferences(referenceActorContext(t, b), "other-session", refbridge.Query{Kind: refbridge.EvidenceKind, Limit: 20}); err == nil {
		t.Fatal("foreign session received evidence")
	}
}

func TestEvidenceAfterLocalPermissionUpgrade(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	b.EnsureSessionIdentity()
	old, err := b.prepareRoleHistory(t.Context(), "original")
	if err != nil {
		t.Fatal(err)
	}
	const reason = "approval context changed; command was not executed; do not retry automatically"
	receipt := protocol.ExecutionReceipt{ID: uuid.NewString(), Tool: "shell", Status: "error", CallID: "call", Execution: protocol.ExecutionIdentity{RunID: "original"}, ErrorHash: toolcore.EvidenceHash([]byte(reason)), Artifact: protocol.ToolOutputArtifact{Path: "/private/file"}}
	b.sessions.ctxMgr.AddAssistant(types.Message{ToolCalls: []types.ToolCall{{ID: "call", Function: types.FunctionCall{Name: "shell", Arguments: "{}"}}}})
	b.sessions.ctxMgr.AddToolResultsBatch([]contextmgr.ToolResultMsg{{ToolName: "shell", Message: types.Message{IsError: true, ToolCallID: "call", Content: reason, ToolEvidence: protocol.ToolEvidence{Schema: 1, Executions: []protocol.ExecutionReceipt{receipt}}}}})
	b.SetFullAccess(true)
	scope, err := b.prepareRoleHistory(t.Context(), "next")
	if err != nil || !scope.Mixed || !scope.AllowsApprovalUpgrade(old.Role) {
		t.Fatal(err, scope)
	}
	q := refbridge.Query{Kind: refbridge.EvidenceKind, Limit: 20, ID: receipt.ID, Sequence: 2}
	ctx := referenceActorContext(t, b)
	got, err := b.readContextReferences(protocol.WithTaskRole(ctx, scope), q)
	if err != nil || len(got.Evidence) != 1 || got.Evidence[0].Detail != nil || got.Evidence[0].Failure != "approval context changed" {
		t.Fatal(got, err)
	}
	for _, other := range []protocol.TaskRoleScope{old, {}, {Role: scope.Role, Mixed: true}} {
		page, err := b.readContextReferences(protocol.WithTaskRole(ctx, other), q)
		if err != nil || len(page.Evidence) > 0 {
			t.Fatal("role isolation lost", page, err)
		}
	}
}

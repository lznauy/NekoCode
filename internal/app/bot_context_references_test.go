package app

import (
	"context"
	"os"
	"strings"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/protocol"
	"nekocode/provider/types"
	toolcore "nekocode/tools/core"
	"nekocode/tools/refbridge"
	"nekocode/tools/workspace"
)

func addReferenceOutput(t *testing.T, b *Bot, call string, incomplete bool) string {
	t.Helper()
	store := b.ag.Executor().ExecutionState().OutputStore
	path, err := store.PreserveOutput("original output " + call)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.toolbox.Workspace().AddSessionRoot(path, workspace.AccessReadOnly); err != nil {
		t.Fatal(err)
	}
	b.sessions.ctxMgr.AddAssistant(types.Message{ToolCalls: []types.ToolCall{{ID: call, Function: types.FunctionCall{Name: "shell", Arguments: "{}"}}}})
	b.sessions.ctxMgr.AddToolResultsBatch([]ctxmgr.ToolResultMsg{{ToolName: "shell", Message: types.Message{ToolCallID: call, Content: "preview", ToolOutput: protocol.ToolOutputArtifact{Path: path, Incomplete: incomplete}}}})
	return path
}

func referenceActorContext(t *testing.T, b *Bot) context.Context {
	t.Helper()
	return workspace.WithManager(toolcore.WithOutputStore(t.Context(), b.ag.Executor().ExecutionState().OutputStore), b.toolbox.Workspace())
}

func TestContextReferencesSurvivePendingDurableAndRestore(t *testing.T) {
	b := newPersistTestBot(t)
	path := addReferenceOutput(t, b, "saved", true)
	scope := b.CurrentSessionID()
	q := refbridge.Query{Limit: 1}
	first, err := b.contextReferences(t.Context(), scope, q)
	if err != nil || len(first.Items) != 1 || first.Items[0].Sequence != 2 || !first.Items[0].Incomplete || first.Scanned != 1 {
		t.Fatalf("pending page=%+v err=%v", first, err)
	}
	id := first.Items[0].ID
	for range 2 {
		if err := b.saveSession(); err != nil {
			t.Fatal(err)
		}
		if err := b.ResumeSession(scope); err != nil {
			t.Fatal(err)
		}
		// Replay-only assistant headers must not shift source sequence numbers.
		page, err := b.contextReferences(t.Context(), scope, q)
		if err != nil || len(page.Items) != 1 || page.Items[0].ID != id || page.Scanned != 1 {
			t.Fatalf("restored page=%+v err=%v", page, err)
		}
	}
	inspected, err := b.contextReferences(referenceActorContext(t, b), scope, refbridge.Query{ID: id, Limit: 1})
	if err != nil || inspected.Status != "available" || inspected.Path != path {
		t.Fatalf("inspect=%+v err=%v", inspected, err)
	}
	for range 25 {
		b.sessions.ctxMgr.Add("user", "later question")
	}
	recent, err := b.readContextReferences(referenceActorContext(t, b), refbridge.Query{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if recent.HasMore || len(recent.Items) != 1 || recent.Items[0].ID != id {
		t.Fatalf("unrelated history displaced old reference: %+v", recent)
	}
	older, err := b.contextReferences(t.Context(), scope, refbridge.Query{Before: recent.Before, Limit: 20})
	if err != nil || len(older.Items) != 0 {
		t.Fatalf("old reference lost: %+v %v", older, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	inspected, err = b.contextReferences(referenceActorContext(t, b), scope, refbridge.Query{ID: id, Limit: 1})
	if err != nil || inspected.Status != "missing" || inspected.Path != "" {
		t.Fatalf("deleted artifact=%+v %v", inspected, err)
	}
}

func TestContextReferenceInspectionChecksScopeActorAndWorkspace(t *testing.T) {
	b := newPersistTestBot(t)
	path := addReferenceOutput(t, b, "private", false)
	scope := b.CurrentSessionID()
	page, err := b.contextReferences(t.Context(), scope, refbridge.Query{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	id := page.Items[0].ID
	if strings.Contains(id, path) {
		t.Fatal("ID contains raw path")
	}
	unavailable, err := b.contextReferences(t.Context(), scope, refbridge.Query{ID: id, Limit: 1})
	if err != nil || unavailable.Status != "unavailable" || unavailable.Path != "" {
		t.Fatal("inspection bypassed actor binding")
	}
	deniedWorkspace := workspace.New(t.TempDir(), nil)
	ctx := workspace.WithManager(toolcore.WithOutputStore(t.Context(), b.ag.Executor().ExecutionState().OutputStore), deniedWorkspace)
	unavailable, err = b.contextReferences(ctx, scope, refbridge.Query{ID: id, Limit: 1})
	if err != nil || unavailable.Status != "unavailable" || unavailable.Path != "" {
		t.Fatal("inspection bypassed directory authority")
	}
	child := protocol.WithExecutionIdentity(referenceActorContext(t, b), protocol.ExecutionIdentity{TaskID: "child"})
	if _, err := b.contextReferences(child, scope, refbridge.Query{Limit: 20}); err == nil {
		t.Fatal("child saw main actor references")
	}
	wrongStore := toolcore.WithOutputStore(referenceActorContext(t, b), toolcore.NewOutputStore(t.TempDir()))
	unavailable, err = b.contextReferences(wrongStore, scope, refbridge.Query{ID: id, Limit: 1})
	if err == nil || unavailable.Path != "" {
		t.Fatal("inspection bypassed output actor ownership")
	}
	if _, err := b.contextReferences(wrongStore, scope, refbridge.Query{Limit: 20}); err == nil {
		t.Fatal("actor with no TaskID saw main references")
	}
	if _, err := b.readContextReferences(t.Context(), refbridge.Query{Limit: 20}); err == nil {
		t.Fatal("unbound tool saw main references")
	}
	results := b.ag.Executor().ExecuteBatch(t.Context(), []toolcore.ToolCallItem{{ID: "refs", Name: "context_refs", Args: map[string]any{"action": "inspect", "id": id}}})
	if len(results) != 1 || results[0].Error != "" || !strings.Contains(results[0].Output, `"status":"available"`) {
		t.Fatalf("executor reference lookup failed: %+v", results)
	}
	if _, err := b.NewSession(); err != nil {
		t.Fatal(err)
	}
	if _, err := b.contextReferences(t.Context(), scope, refbridge.Query{Limit: 20}); err == nil {
		t.Fatal("old scope accepted after switch")
	}
	addReferenceOutput(t, b, "other", false)
	unavailable, err = b.contextReferences(referenceActorContext(t, b), b.CurrentSessionID(), refbridge.Query{ID: id, Limit: 1})
	if err != nil || unavailable.Status != "changed" || unavailable.Path != "" {
		t.Fatal("cross-session reference resolved")
	}
}

func TestContextReferenceCursorExcludesNewerAppends(t *testing.T) {
	b := newPersistTestBot(t)
	addReferenceOutput(t, b, "one", false)
	addReferenceOutput(t, b, "two", false)
	scope := b.CurrentSessionID()
	first, err := b.contextReferences(t.Context(), scope, refbridge.Query{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	addReferenceOutput(t, b, "three", false)
	next, err := b.contextReferences(t.Context(), scope, refbridge.Query{Before: first.Before, Limit: 1})
	if err != nil || len(first.Items) != 1 || len(next.Items) != 1 || next.Items[0].Sequence != 2 || first.Items[0].Sequence != 4 {
		t.Fatalf("cursor shifted: %+v %+v %v", first, next, err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := b.contextReferences(canceled, scope, refbridge.Query{Limit: 20}); err == nil {
		t.Fatal("ignored cancellation")
	}
	for _, id := range []string{"/tmp/result.txt", "artifact.01." + strings.Repeat("a", 64), "artifact.-1." + strings.Repeat("a", 64)} {
		if _, err := refbridge.Sequence(id); err == nil {
			t.Fatal("accepted malformed ID")
		}
	}
}

func TestHistorySearchAfterResume(t *testing.T) {
	b := newPersistTestBot(t)
	b.sessions.ctxMgr.AddUser("release-71", nil)
	b.sessions.ctxMgr.AddAssistant(types.Message{Content: "recorded release-71", ReasoningContent: "private"})
	b.sessions.ctxMgr.Add("user", "internal release-71", types.MessageSourceHint)
	scope := b.CurrentSessionID()
	q := refbridge.Query{Kind: refbridge.HistoryKind, Limit: 20, Search: "release-71"}
	for _, saved := range []bool{false, true} {
		if saved {
			if err := b.saveSession(); err != nil {
				t.Fatal(err)
			}
			if err := b.ResumeSession(scope); err != nil {
				t.Fatal(err)
			}
		}
		page, err := b.readContextReferences(referenceActorContext(t, b), q)
		if err != nil || len(page.Items) != 2 || page.Items[0].Preview != "recorded release-71" || page.Items[1].Preview != "release-71" {
			t.Fatalf("saved=%v %+v err=%v", saved, page, err)
		}
	}
}

func TestHistoryAcrossRepeatedCompactionAndColdResume(t *testing.T) {
	b := newPersistTestBot(t)
	b.sessions.ctxMgr = ctxmgr.New(ctxmgr.Config{ContextWindow: 32000, Summarizer: func([]types.Message, string) (string, error) {
		return "<summary>Older work omitted from the active conversation.</summary>", nil
	}})
	scope := b.CurrentSessionID()
	b.sessions.ctxMgr.SetRole(types.MessageActor{RoleIdentity: b.historyRole()}, nil)
	original := strings.Repeat("原始记录", 320) + " release-71"
	b.sessions.ctxMgr.AddUser(original, nil)
	b.sessions.ctxMgr.AddAssistant(types.Message{Content: "noted", ReasoningContent: "release-71 private"})
	for range 3 {
		for range 7 {
			b.sessions.ctxMgr.AddUser("next step", nil)
			b.sessions.ctxMgr.AddAssistant(types.Message{Content: strings.Repeat("later result ", 50)})
		}
		if applied, err := b.sessions.ctxMgr.Summarize(t.Context()); err != nil || !applied {
			t.Fatalf("summarize=%v err=%v", applied, err)
		}
		if err := b.saveSession(); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.ResumeSession(scope); err != nil {
		t.Fatal(err)
	}
	for _, msg := range b.sessions.ctxMgr.Snapshot().Messages {
		if strings.Contains(msg.Content, "release-71") {
			t.Fatal("fixture retained target in active messages")
		}
	}
	ctx := referenceActorContext(t, b)
	q := refbridge.Query{Kind: refbridge.HistoryKind, Limit: 10, Search: "release-71"}
	var ids []string
	for {
		page, err := b.readContextReferences(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			ids = append(ids, item.ID)
		}
		if !page.HasMore {
			break
		}
		if page.Before <= 0 || q.Before > 0 && page.Before >= q.Before {
			t.Fatal("nonadvancing history cursor")
		}
		q.Before = page.Before
	}
	if len(ids) != 1 || ids[0] != "message.1" {
		t.Fatalf("unexpected public matches: %v", ids)
	}
	q = refbridge.Query{Kind: refbridge.HistoryKind, ID: ids[0], Limit: 1}
	var got strings.Builder
	for {
		page, err := b.readContextReferences(ctx, q)
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("page=%+v err=%v", page, err)
		}
		item := page.Items[0]
		got.WriteString(item.Preview)
		if item.NextOffset == 0 {
			break
		}
		if item.NextOffset <= q.Offset {
			t.Fatal("nonadvancing offset")
		}
		q.Offset = item.NextOffset
	}
	if got.String() != original {
		t.Fatal("original text not recoverable")
	}
}

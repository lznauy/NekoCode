package delegation

import (
	"context"
	"strings"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/session"
	"nekocode/tools/taskbridge"
)

func TestSharedResultReaderOnlyAllowsExplicitPinnedInputs(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	refs := []string{}
	for _, id := range []string{"a", "b"} {
		child, err := session.OpenSubagent("parent", id, "/project", false)
		if err != nil {
			t.Fatal(err)
		}
		if err := child.Begin("builtin/executor", "produce", nil); err != nil {
			t.Fatal(err)
		}
		if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", "result "+id); err != nil {
			t.Fatal(err)
		}
		testutil.Cleanup(t, child.Close)
		page, err := session.ReadSynchronousSubagentResult(t.Context(), "parent", taskbridge.ResultQuery{ID: id, Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, page.Ref)
	}
	captured, reader, prompt, err := CaptureInputs(t.Context(), "parent", refs[:1])
	if err != nil {
		t.Fatal(err)
	}
	if len(captured) != 1 || !strings.Contains(prompt, refs[0]) || strings.Contains(prompt, refs[1]) {
		t.Fatal("wrong shared evidence context")
	}
	if _, err := reader(t.Context(), taskbridge.ResultQuery{Ref: refs[0], Limit: 20}); err != nil {
		t.Fatal(err)
	}
	if _, err := reader(t.Context(), taskbridge.ResultQuery{Ref: refs[1], Limit: 20}); err == nil {
		t.Fatal("unshared sibling result exposed")
	}
	if _, err := reader(t.Context(), taskbridge.ResultQuery{ID: "a", Limit: 20}); err == nil {
		t.Fatal("unpinned sibling lookup exposed")
	}
	if _, _, _, err := CaptureInputs(t.Context(), "other", refs[:1]); err == nil {
		t.Fatal("foreign-parent result shared")
	}
	if _, _, _, err := CaptureInputs(t.Context(), "parent", []string{refs[0], refs[0]}); err == nil {
		t.Fatal("duplicate inputs accepted")
	}
}

func TestAlreadyRenderedForkSourceIsAuthorizedButNotInjectedTwice(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := session.OpenSubagent("parent", "source", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Begin("builtin/executor", "produce", nil); err != nil {
		t.Fatal(err)
	}
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", "decisive-source-evidence"); err != nil {
		t.Fatal(err)
	}
	testutil.Cleanup(t, child.Close)
	page, err := session.ReadSynchronousSubagentResult(t.Context(), "parent", taskbridge.ResultQuery{ID: "source", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	captured, read, text, err := CaptureInputs(t.Context(), "parent", []string{page.Ref}, page.Ref)
	if err != nil || len(captured) != 1 || text != "" || read == nil {
		t.Fatalf("source duplicated or lost: %q %v", text, err)
	}
	if _, err := read(t.Context(), taskbridge.ResultQuery{Ref: page.Ref, Limit: 100}); err != nil {
		t.Fatal("deduplication removed explicit source access", err)
	}
	if _, _, _, err := CaptureInputs(t.Context(), "foreign-parent", []string{page.Ref}, page.Ref); err == nil {
		t.Fatal("rendered source bypassed parent validation")
	}
}

type missingRuntimeResultReader struct{}

func (missingRuntimeResultReader) ReadBackgroundResult(context.Context, string, protocol.ResultQuery) (protocol.ResultPage, error) {
	return protocol.ResultPage{}, protocol.ErrBackgroundResultNotFound
}

func TestRuntimeOwnedAttemptCannotFallBackAfterReceiptEviction(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := session.OpenSubagent("parent", "worker", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, child.Close)
	if err := child.BeginBackground("runtime-attempt", "builtin/executor", "produce", nil); err != nil {
		t.Fatal(err)
	}
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", "completed child transcript before runtime commit failed"); err != nil {
		t.Fatal(err)
	}
	ctx := protocol.WithBackgroundResultReader(t.Context(), missingRuntimeResultReader{})
	for _, q := range []taskbridge.ResultQuery{{ID: "worker", Limit: 20}, {ID: "worker", AttemptID: "runtime-attempt", Limit: 20}} {
		if _, err := ReadResult(ctx, "parent", q); err == nil || !strings.Contains(err.Error(), "owned by runtime") {
			t.Fatalf("missing canonical report replaced with child success: %v", err)
		}
	}
}

func TestRoleOwnedResultOnlyTransfersThroughAdmittedShare(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	role := protocol.RoleIdentity{ID: "project/r", Revision: "one"}
	owner := protocol.WithTaskRole(t.Context(), protocol.TaskRoleScope{Role: role, Mixed: true})
	other := protocol.WithTaskRole(t.Context(), protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "project/other", Revision: "two"}, Mixed: true})
	child, err := session.OpenSubagent("parent", "task", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, child.Close)
	child.SetDelegator(types.MessageActor{RoleIdentity: role, RunID: "first"})
	if err := child.Begin("builtin/executor", "produce", nil); err != nil {
		t.Fatal(err)
	}
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", "private review"); err != nil {
		t.Fatal(err)
	}
	page, err := ReadResult(owner, "parent", taskbridge.ResultQuery{ID: "task", Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []taskbridge.ResultQuery{{ID: "task", Limit: 3}, {Ref: page.Ref, Offset: 3, Limit: 20}} {
		if _, err := ReadResult(other, "parent", query); err == nil {
			t.Fatal("foreign result readable")
		}
	}
	if _, _, _, err := CaptureInputs(other, "parent", []string{page.Ref}); err == nil {
		t.Fatal("foreign parent could share")
	}
	_, reader, _, err := CaptureInputs(owner, "parent", []string{page.Ref})
	if err != nil {
		t.Fatal(err)
	}
	got, err := reader(other, taskbridge.ResultQuery{Ref: page.Ref, Offset: 3, Limit: 20})
	if err != nil || got.Content != "vate review" {
		t.Fatalf("shared page %+v %v", got, err)
	}
	if _, err := reader(other, taskbridge.ResultQuery{ID: "task", Limit: 20}); err == nil {
		t.Fatal("share expanded to parent task namespace")
	}
}

func TestHandoffPinsPriorAttemptWithoutImportingHistory(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := session.OpenSubagent("parent", "source", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	if err = child.SetToolCeiling([]string{"read", "shell"}); err != nil {
		t.Fatal(err)
	}
	if err = child.Begin("builtin/executor", "investigate original issue", nil); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = CaptureHandoff(t.Context(), "parent", "source"); err == nil {
		t.Fatal("active source forked")
	}
	result := "counterevidence: cleanup retry works. " + strings.Repeat("evidence ", 500)
	if err = child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", result); err != nil {
		t.Fatal(err)
	}
	if err = child.Close(); err != nil {
		t.Fatal(err)
	}
	_, pinned, handoff, err := CaptureHandoff(t.Context(), "parent", "source")
	if err != nil {
		t.Fatal(err)
	}
	if !pinned.HasMore || len([]rune(pinned.Content)) != 1500 || !strings.Contains(handoff, "counterevidence") || !strings.Contains(handoff, "OLD workspace/version") {
		t.Fatalf("bad bounded handoff: %+v", pinned)
	}
	child, err = session.OpenSubagent("parent", "source", "/project", true)
	if err != nil {
		t.Fatal(err)
	}
	if err = child.Begin("builtin/executor", "second attempt", nil); err != nil {
		t.Fatal(err)
	}
	if err = child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", "different result"); err != nil {
		t.Fatal(err)
	}
	if err = child.Close(); err != nil {
		t.Fatal(err)
	}
	_, _, nextHandoff, err := CaptureHandoff(t.Context(), "parent", "source")
	if err != nil || !strings.Contains(nextHandoff, `"previous_goal":"second attempt"`) {
		t.Fatalf("handoff paired new result with stale goal: %s, %v", nextHandoff, err)
	}
	page, err := session.ReadSynchronousSubagentResult(t.Context(), "parent", taskbridge.ResultQuery{Ref: pinned.Ref, Limit: 50})
	if err != nil || !strings.HasPrefix(page.Content, "counterevidence") {
		t.Fatalf("handoff drifted to later attempt: %+v, %v", page, err)
	}
	if _, _, _, err = CaptureHandoff(t.Context(), "other-parent", "source"); err == nil {
		t.Fatal("foreign session evidence exposed")
	}
}

type recordingResults struct{ calls []protocol.ResultQuery }

func (r *recordingResults) ReadBackgroundResult(_ context.Context, _ string, q protocol.ResultQuery) (protocol.ResultPage, error) {
	r.calls = append(r.calls, q)
	ref := q.Ref
	if q.ID != "" {
		ref = "ref-" + q.ID
	}
	return protocol.ResultPage{Ref: ref, Content: "preview-" + ref}, nil
}

func TestCaptureDependenciesReadsEachInputOnce(t *testing.T) {
	r := &recordingResults{}
	ctx := protocol.WithBackgroundResultReader(t.Context(), r)
	spec := taskbridge.TaskSpec{InputRefs: []string{"ref-a"}, After: []string{"b"}}
	refs, read, prompt, err := CaptureDependencies(ctx, "parent", spec)
	if err != nil || len(r.calls) != 2 || r.calls[0].Ref != "ref-a" || r.calls[1].ID != "b" || strings.Join(refs, ",") != "ref-a,ref-b" || strings.Count(prompt, "preview-ref-b") != 1 {
		t.Fatalf("refs %v calls %+v prompt %q err %v", refs, r.calls, prompt, err)
	}
	if _, err := read(ctx, protocol.ResultQuery{Ref: "other"}); err == nil || len(r.calls) != 2 {
		t.Fatal("unshared reference reached reader")
	}
	spec.After = []string{"a"}
	if _, _, _, err := CaptureDependencies(ctx, "parent", spec); err == nil {
		t.Fatal("accepted duplicate explicit and dependency result")
	}
}

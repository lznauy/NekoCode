package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"nekocode/internal/config"
	"nekocode/internal/fs"
	"nekocode/internal/testutil"
	"nekocode/internal/worktree"
	"nekocode/protocol"
	"nekocode/session"
	"nekocode/session/checkpoint"
	"nekocode/tools/permission"
	"nekocode/tools/taskbridge"
)

func TestWorktreeReviewAfterRenamingTaskDirectory(t *testing.T) {
	b := newWorktreeTestBot(t)
	ctx := t.Context()
	sid := b.EnsureSessionIdentity()
	const id = "rename-package"
	sub := filepath.Join(b.cwd, "module")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "main.go"), []byte("package module\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "add", "module").CombinedOutput(); err != nil {
		t.Fatalf("stage module: %v %s", err, out)
	}
	lease, err := worktree.Acquire(sid, id)
	if err != nil {
		t.Fatal(err)
	}
	info, err := lease.OpenSnapshot(ctx, sub, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(info.Cwd, filepath.Join(info.Path, "renamed")); err != nil {
		t.Fatal(err)
	}
	if _, err := lease.Load(ctx, sub, id); err == nil {
		t.Fatal("worker resume accepted a missing working directory")
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	q := protocol.WorktreeRequest{Action: "diff", SessionID: sid, TaskID: id}
	diff, err := b.Worktree(ctx, q)
	if err != nil || !strings.Contains(diff.Patch, "rename to renamed/main.go") {
		t.Fatalf("review: %+v %v", diff, err)
	}
	q.Action = "verify"
	if r, err := b.Worktree(ctx, q); err != nil || r.Verification == nil || !r.Verification.Forward {
		t.Fatalf("verify: %+v %v", r, err)
	}
	q.Action, q.PatchID = "apply", diff.PatchID
	if r, err := b.Worktree(ctx, q); err != nil || r.Applied == nil || !*r.Applied {
		t.Fatalf("apply: %+v %v", r, err)
	}
	if got, err := os.ReadFile("renamed/main.go"); err != nil || string(got) != "package module\n" {
		t.Fatalf("renamed output: %q %v", got, err)
	}
}

func TestWorktreeApplyCheckpointDoesNotOwnFailedBegin(t *testing.T) {
	manager := checkpoint.New(t.TempDir())
	const sessionID = "session"
	if _, err := manager.BeginMessage(sessionID, "existing turn"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Finish(sessionID) })
	cp := worktreeApplyCheckpoint{Manager: manager, session: sessionID, message: "worktree apply"}
	if err := cp.Begin(); err == nil {
		t.Fatal("concurrent checkpoint begin succeeded")
	}
	if cp.begun {
		t.Fatal("failed begin was marked as owned by worktree apply")
	}
	if _, err := manager.BeginMessage(sessionID, "another turn"); err == nil {
		t.Fatal("existing checkpoint turn was unexpectedly finished")
	}
}

func TestDelegatedWorktreeIsolationAndResume(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("HOME", t.TempDir())
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("git: %s %v", out, e)
		}
	}
	git("init")
	git("config", "user.name", "Fixture")
	git("config", "user.email", "fixture@example.invalid")
	if e := os.WriteFile(filepath.Join(root, "same.txt"), []byte("base\n"), 0600); e != nil {
		t.Fatal(e)
	}
	git("add", ".")
	git("commit", "-m", "base")
	var mu sync.Mutex
	counts := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		if e := json.NewDecoder(r.Body).Decode(&req); e != nil {
			t.Error(e)
			return
		}
		data, _ := json.Marshal(req.Messages)
		body := string(data)
		id := "first"
		if strings.Contains(body, "task-second") {
			id = "second"
		}
		if !strings.Contains(body, "/worktrees/") {
			t.Error("runtime prompt did not switch workspace")
		}
		if before, _, ok := strings.Cut(body, "task-"+id); !ok || !strings.Contains(before, "[Worktree isolation]") || !strings.Contains(before, "This checkout starts at ") {
			t.Error("missing checkout location or baseline before the task prompt")
		}
		mu.Lock()
		step := counts[id]
		counts[id]++
		mu.Unlock()
		name := "nekocode_submit_result"
		args := map[string]any{"outcome": "complete", "summary": "done", "files": []string{"same.txt"}}
		switch step {
		case 0:
			name = "read"
			args = map[string]any{"path": "same.txt", "startLine": 1, "endLine": 1}
		case 1:
			name = "write"
			args = map[string]any{"path": "same.txt", "content": id + "\n"}
		}
		encoded, _ := json.Marshal(args)
		delta := map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": fmt.Sprintf("%s-%d", id, step), "type": "function", "function": map[string]any{"name": name, "arguments": string(encoded)}}}}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, choice := range []any{map[string]any{"index": 0, "delta": delta}, map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}} {
			b, _ := json.Marshal(map[string]any{"choices": []any{choice}})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	cfg := config.Config{Active: "openai/main", Providers: []config.ProviderConfig{{Name: "openai", APIKey: "fixture", BaseURL: server.URL + "/v1", Protocol: "openai", Models: []config.ModelDefinition{{Name: "main", Model: "fixture", ContextWindow: 64000}}}}}
	if e := config.Save(cfg); e != nil {
		t.Fatal(e)
	}
	b, e := New()
	if e != nil {
		t.Fatal(e)
	}
	defer testutil.Cleanup(t, b.Close)
	b.SetFullAccess(true)
	task, e := b.toolbox.Registry.Get("task")
	if e != nil {
		t.Fatal(e)
	}
	var wg sync.WaitGroup
	for _, id := range []string{"first", "second"} {
		wg.Go(func() {
			out, e := task.Execute(taskbridge.WithTaskID(t.Context(), id), map[string]any{"profile": "coder", "isolation": "worktree", "prompt": "task-" + id})
			if e != nil || !strings.Contains(out.Text, "Worktree retained") {
				t.Errorf("%s: %s %v", id, out.Text, e)
			}
		})
	}
	wg.Wait()
	items, err := worktreeItems(b.sessions.store.CurrentID())
	if err != nil || len(items) != 2 {
		t.Fatalf("task worktrees: %+v %v", items, err)
	}
	for _, item := range items {
		if item.Status != "completed" || item.Summary.State != "changed" || item.AppliedPatchID != "" {
			t.Fatalf("task completion and checkout delta: %+v", item)
		}
	}
	main, _ := os.ReadFile(filepath.Join(root, "same.txt"))
	if string(main) != "base\n" {
		t.Fatalf("parent overwritten: %s", main)
	}
	for _, id := range []string{"first", "second"} {
		meta, e := session.ReadSubagentMetadata(b.sessions.store.CurrentID(), id)
		if e != nil || meta.Isolation != "worktree" {
			t.Fatalf("metadata: %+v %v", meta, e)
		}
		l, e := worktree.Acquire(b.sessions.store.CurrentID(), id)
		if e != nil {
			t.Fatal(e)
		}
		info, e := l.Load(t.Context(), root, id)
		testutil.Cleanup(t, l.Close)
		if e != nil {
			t.Fatal(e)
		}
		content, _ := os.ReadFile(filepath.Join(info.Path, "same.txt"))
		if string(content) != id+"\n" {
			t.Fatalf("%s isolation lost: %q", id, content)
		}
	}
	if _, e := task.Execute(t.Context(), map[string]any{"resume_id": "first", "isolation": "shared", "prompt": "task-first"}); e == nil {
		t.Fatal("changed isolation on resume")
	}
	preserveForegroundOutput(t, b)
	if _, e := task.Execute(t.Context(), map[string]any{"resume_id": "first", "prompt": "task-first"}); e != nil {
		t.Fatal(e)
	}
	b.SetFullAccess(false)
	if _, err := task.Execute(t.Context(), map[string]any{"resume_id": "first", "prompt": "task-first"}); err == nil || !strings.Contains(err.Error(), "scope changed") {
		t.Fatalf("changed child permission mode could resume: %v", err)
	}
	b.SetFullAccess(true)
	parser := b.cmd.Parser
	runCommand := func(input string) string {
		t.Helper()
		response, cmdErr := b.ExecuteCommand(t.Context(), input, nil)
		if cmdErr != nil || response.Action != protocol.CommandHandled {
			t.Fatalf("command unhandled: %s", input)
		}
		return response.Output
	}
	for _, args := range []string{
		"list --other", "list --all extra", "apply", "apply first --discard", "apply first second",
		"verify first --discard", "diff first extra", "remove first --discard extra", "REMOVE first --discard",
	} {
		if text := runCommand("/worktree " + args); !strings.HasPrefix(text, "Usage: /worktree") {
			t.Errorf("unexpected response to malformed %q: %q", args, text)
		}
	}
	if data, err := os.ReadFile(filepath.Join(root, "same.txt")); err != nil || string(data) != "base\n" {
		t.Fatalf("invalid command touched the working copy: %q, %v", data, err)
	}
	for _, action := range []string{"diff", "verify", "apply", "remove"} {
		id := "missing-" + action
		if text := runCommand("/worktree " + action + " " + id); !strings.Contains(text, id) {
			t.Fatalf("unexpected missing task response: %q", text)
		}
		checkout, err := fs.WorktreeCheckoutPath(b.sessions.store.CurrentID(), id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Dir(checkout)); !os.IsNotExist(err) {
			t.Fatalf("%s created a worktree task directory: %v", action, err)
		}
	}
	for _, action := range []string{"diff", "verify"} {
		if !parser.Parse("/worktree " + action + " first").Local() {
			t.Fatal(action)
		}
	}
	if parser.Parse("/worktree apply first").Local() {
		t.Fatal("application command allowed during active run")
	}
	if text := runCommand("/worktree list"); !strings.Contains(text, "first") || !strings.Contains(text, "second") {
		t.Fatal(text)
	}
	if text := runCommand("/worktree diff first"); !strings.Contains(text, "+first") {
		t.Fatal(text)
	}
	verify := func(id, expected string) {
		t.Helper()
		if text := runCommand("/worktree verify " + id); !strings.Contains(text, expected) {
			t.Fatal(text)
		}
	}
	verify("first", "Patch can be applied")
	lease, e := worktree.Acquire(b.sessions.store.CurrentID(), "first")
	if e != nil {
		t.Fatal(e)
	}
	if text := runCommand("/worktree remove first --discard"); !strings.Contains(text, "active") {
		t.Fatal(text)
	}
	testutil.Cleanup(t, lease.Close)
	b.sessions.ctxMgr.Add("user", "apply first", "user")
	if text := runCommand("/worktree apply first"); !strings.Contains(text, "Applied worktree changes") || !strings.Contains(text, "/rewind") {
		t.Fatal(text)
	}
	verify("first", "Reverse patch check passed")
	verify("second", "Neither direction")
	points, e := b.Checkpoints()
	if e != nil || len(points) != 1 || points[0].Label != "/worktree apply first" {
		t.Fatalf("apply checkpoints = %+v, %v", points, e)
	}
	saved, err := b.sessions.store.Load(b.CurrentSessionID())
	if err != nil || len(saved.CheckpointTurns) != 1 || saved.CheckpointTurns[0] != points[0].ID {
		t.Fatalf("worktree apply missing persisted recovery point: %v", err)
	}
	b.sessions.ctxMgr.Add("user", "unsaved input", "user")
	if text := runCommand("/worktree apply second"); !strings.Contains(text, "failed") {
		t.Fatal("missed application conflict: ", text)
	}
	unchanged, err := b.sessions.store.Load(b.CurrentSessionID())
	if err != nil || unchanged.TranscriptSeq != saved.TranscriptSeq {
		t.Fatalf("rejected apply published pending history: %v", err)
	}
	afterConflict, e := b.Checkpoints()
	if e != nil || len(afterConflict) != 1 || afterConflict[0].ID != points[0].ID {
		t.Fatalf("conflict created a checkpoint: %+v, %v", afterConflict, e)
	}
	if text := runCommand("/rewind " + points[0].ID); strings.Contains(text, "failed") {
		t.Fatal(text)
	}
	if data, readErr := os.ReadFile(filepath.Join(root, "same.txt")); readErr != nil || string(data) != "base\n" {
		t.Fatalf("apply rewind restored %q, %v", data, readErr)
	}
	verify("first", "Patch can be applied")
	for _, name := range []string{"worktree_diff", "worktree_apply", "worktree_verify", "worktree_remove"} {
		entry, err := b.toolbox.Registry.Lookup(name)
		if err != nil || entry.DelegationAllowed || !entry.CoordinatorAllowed || entry.PlanAllowed != (name == "worktree_diff" || name == "worktree_verify") {
			t.Fatalf("wrong access for %s: %+v %v", name, entry, err)
		}
	}
	call := func(name string, args map[string]any) (string, error) {
		t.Helper()
		tool, err := b.toolbox.Registry.Get("worktree_" + name)
		if err != nil {
			t.Fatal(err)
		}
		out, err := tool.Execute(t.Context(), args)
		return out.Text, err
	}
	args := map[string]any{"task_id": "first"}
	review, err := call("diff", args)
	if err != nil || !strings.Contains(review, "+first") {
		t.Fatalf("diff %q: %v", review, err)
	}
	header, _, _ := strings.Cut(review, "\n")
	apply := map[string]any{"task_id": "first", "patch_id": "stale"}
	if _, err := call("apply", apply); err == nil || !strings.Contains(err.Error(), "patch changed") || !strings.Contains(err.Error(), `worktree_diff(task_id="first")`) {
		t.Fatalf("stale patch: %v", err)
	}
	apply["patch_id"] = strings.TrimPrefix(header, "patch_id=")
	sid := b.CurrentSessionID()
	if _, err := b.sessions.checkpoints.BeginMessage(sid, "integrate"); err != nil {
		t.Fatal(err)
	}
	if _, err := call("apply", apply); err != nil {
		t.Fatal(err)
	}
	second, err := call("diff", map[string]any{"task_id": "second"})
	if err != nil {
		t.Fatal(err)
	}
	digest, _, _ := strings.Cut(second, "\n")
	if _, err := call("apply", map[string]any{"task_id": "second", "patch_id": strings.TrimPrefix(digest, "patch_id=")}); !errors.Is(err, worktree.ErrApplyCheck) || !strings.Contains(err.Error(), "No files from this patch") || !strings.Contains(err.Error(), "edit/write with paths relative to the parent workspace") {
		t.Fatalf("missing conflict recovery guidance: %v", err)
	}
	if err := b.sessions.checkpoints.Finish(sid); err != nil {
		t.Fatal(err)
	}
	if text, err := call("verify", args); err != nil || !strings.Contains(text, "Reverse patch check passed") {
		t.Fatalf("verify %q: %v", text, err)
	}
	if _, err := call("remove", args); err == nil {
		t.Fatal("agent discarded modified checkout")
	}
	if points, err := b.Checkpoints(); err != nil || len(points) == 0 || points[len(points)-1].Label != "integrate" {
		t.Fatalf("missing turn checkpoint: %+v %v", points, err)
	}
	if text := runCommand("/worktree remove first"); !strings.Contains(text, "contains") {
		t.Fatal("silently discarded changes: ", text)
	}
	if text := runCommand("/worktree remove first --discard"); !strings.Contains(text, "Worktree removed") {
		t.Fatal(text)
	}
	if _, e := task.Execute(t.Context(), map[string]any{"resume_id": "first", "prompt": "task-first"}); e == nil {
		t.Fatal("resumed removed task")
	}
	clean, err := worktree.Acquire(sid, "unchanged")
	if err != nil {
		t.Fatal(err)
	}
	info, err := clean.OpenSnapshot(t.Context(), root, "unchanged")
	if err != nil {
		t.Fatal(err)
	}
	testutil.Cleanup(t, clean.Close)
	if err := b.DeleteSession(sid); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"unchanged", "first"} {
		dir := filepath.Join(filepath.Dir(filepath.Dir(info.Path)), id)
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Fatalf("task directory left after session deletion: %s %v", dir, err)
		}
	}
	if text := runCommand("/worktree prune"); !strings.Contains(text, "retained") || !strings.Contains(text, sid+"/second") {
		t.Fatalf("missing retained worktree: %s", text)
	}
	if text := runCommand("/worktree prune --discard " + sid + "/second"); !strings.Contains(text, "removed") {
		t.Fatalf("explicit orphan removal: %s", text)
	}

}

func TestBatchReviewBindsOrderAndAppliesIndependentPatches(t *testing.T) {
	b := newWorktreeTestBot(t)
	sid := b.EnsureSessionIdentity()
	ctx := t.Context()
	trees := map[string]string{}
	for _, id := range []string{"first", "overlap", "last"} {
		l, err := worktree.Acquire(sid, id)
		if err != nil {
			t.Fatal(err)
		}
		info, err := l.OpenSnapshot(ctx, b.cwd, id)
		testutil.Cleanup(t, l.Close)
		if err != nil {
			t.Fatal(err)
		}
		name := "shared.txt"
		if id == "last" {
			name = "independent.txt"
		}
		trees[id] = filepath.Join(info.Path, name)
		if err := os.WriteFile(trees[id], []byte(id+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	diff := worktreeTool{bot: b, name: "worktree_diff"}
	apply := worktreeTool{bot: b, name: "worktree_apply"}
	for _, args := range []map[string]any{
		{"task_ids": []any{}}, {"task_ids": []any{"first", "first"}},
		{"task_id": "first", "task_ids": []any{"last"}}, {"task_ids": []any{"first", 42}},
	} {
		if _, err := diff.Execute(ctx, args); err == nil {
			t.Fatalf("accepted invalid selection %v", args)
		}
	}
	ids := []any{"first", "overlap", "last"}
	review := func() string {
		t.Helper()
		out, err := diff.Execute(ctx, map[string]any{"task_ids": ids})
		if err != nil || !strings.HasPrefix(out.Text, "patch_id=") || !strings.Contains(out.Text, "task_id=last bytes=") {
			t.Fatalf("review=%q err=%v", out.Text, err)
		}
		header, _, _ := strings.Cut(out.Text, "\n")
		return strings.TrimPrefix(header, "patch_id=")
	}
	digest := review()
	cp := b.sessions.checkpoints
	turn, err := cp.BeginMessage(sid, "batch")
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{
		{"task_ids": ids}, {"task_ids": ids, "patch_id": 42},
		{"task_ids": []any{"first"}, "patch_id": digest},
		{"task_ids": []any{"last", "overlap", "first"}, "patch_id": digest},
	} {
		if _, err := apply.Execute(ctx, args); err == nil {
			t.Fatalf("accepted invalid review %v", args)
		}
	}
	if err := os.WriteFile(trees["last"], []byte("updated\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := apply.Execute(ctx, map[string]any{"task_ids": ids, "patch_id": digest}); err == nil {
		t.Fatal("stale final patch accepted")
	}
	if _, err := os.Stat("shared.txt"); !os.IsNotExist(err) {
		t.Fatal("an earlier patch was applied before validating the whole batch")
	}
	out, err := apply.Execute(ctx, map[string]any{"task_ids": ids, "patch_id": review()})
	if !out.WorkspaceChanged || !errors.Is(err, worktree.ErrApplyCheck) || !strings.Contains(err.Error(), "first applied") || !strings.Contains(err.Error(), "overlap skipped") || !strings.Contains(err.Error(), "last applied") {
		t.Fatalf("partial result: %v", err)
	}
	if err := cp.Finish(sid); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"shared.txt": "first\n", "independent.txt": "updated\n"} {
		if data, err := os.ReadFile(name); err != nil || string(data) != want {
			t.Fatalf("%s: %q err=%v", name, data, err)
		}
	}
	if _, err := cp.Rewind(sid, turn); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"shared.txt", "independent.txt"} {
		if _, err := os.Stat(file); !os.IsNotExist(err) {
			t.Fatalf("%s not rewound: %v", file, err)
		}
	}
}

func TestWorktreePatchPages(t *testing.T) {
	patch := strings.Repeat("文件", 4000)
	first, err := patchPage([]byte(patch), "")
	if err != nil {
		t.Fatal(err)
	}
	header, a, _ := strings.Cut(first.Text, "\n")
	cursor := strings.TrimPrefix(header, "next_cursor=")
	prefix, _, _ := strings.Cut(cursor, ".")
	if prefix == worktree.PatchID([]byte(patch)) {
		t.Fatal("first page exposed the application digest")
	}
	if _, err := patchPage([]byte(patch), fmt.Sprintf("%s.%d", prefix, len(patch)-1)); err == nil {
		t.Fatal("cursor allowed jumping to the end")
	}
	if _, err := patchPage([]byte(patch+"changed"), cursor); err == nil {
		t.Fatal("continued review after modification")
	}
	last, err := patchPage([]byte(patch), cursor)
	h, b, _ := strings.Cut(last.Text, "\n")
	if err != nil || a+b != patch || h != "patch_id="+worktree.PatchID([]byte(patch)) {
		t.Fatalf("bad patch page: %q %v", h, err)
	}
}

func TestSnapshotRewindPreservesNewlyIgnoredDraft(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("HOME", t.TempDir())
	initBackgroundRepo(t)
	draft := filepath.Join(root, "draft.local")
	if err := os.WriteFile(draft, []byte("before\n"), 0600); err != nil {
		t.Fatal(err)
	}
	l, err := worktree.Acquire("parent", "ignore")
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, l.Close)
	info, err := l.OpenSnapshot(t.Context(), root, "ignore")
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{".gitignore": "*.local\n", "draft.local": "after\n"} {
		if err := os.WriteFile(filepath.Join(info.Path, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cp := &worktreeApplyCheckpoint{Manager: checkpoint.New(t.TempDir()), session: "parent", message: "integrate"}
	if changed, err := l.Apply(t.Context(), cp); !changed || err != nil {
		t.Fatalf("apply %v %v", changed, err)
	}
	if err := cp.Finish("parent"); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(draft); err != nil || string(got) != "after\n" {
		t.Fatalf("applied: %q %v", got, err)
	}
	if _, err := cp.Rewind("parent", ""); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(draft); err != nil || string(got) != "before\n" {
		t.Fatalf("rewound: %q %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".gitignore")); !os.IsNotExist(err) {
		t.Fatalf("ignore rule survived rewind: %v", err)
	}
}

func createReviewTask(t *testing.T, b *Bot, id, name string) {
	t.Helper()
	lease, err := worktree.Acquire(b.EnsureSessionIdentity(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, lease.Close)
	info, err := lease.OpenSnapshot(t.Context(), b.cwd, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(info.Path, name), []byte("change\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestWorktreeApplyEnforcesWorkspaceForEveryCaller(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	initBackgroundRepo(t)
	if err := os.Mkdir("app", 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(root, "app"))
	b := newPersistTestBot(t)
	b.SetFullAccess(false)
	createReviewTask(t, b, "outside", "sibling.txt")
	ctx := t.Context()
	q := protocol.WorktreeRequest{Action: "diff", SessionID: b.CurrentSessionID(), TaskID: "outside"}
	diff, err := b.Worktree(ctx, q)
	if err != nil || diff.PatchID == "" {
		t.Fatalf("diff: %+v %v", diff, err)
	}
	q.Action, q.PatchID = "apply", diff.PatchID
	if _, err := b.Worktree(ctx, q); err == nil || !strings.Contains(err.Error(), "writable workspace") {
		t.Fatalf("API: %v", err)
	}
	if r, err := b.ExecuteCommand(ctx, "/worktree apply outside", nil); err != nil || !strings.Contains(r.Output, "writable workspace") {
		t.Fatalf("command: %q %v", r.Output, err)
	}
	apply := worktreeTool{bot: b, name: "worktree_apply"}
	if out, err := apply.Execute(ctx, map[string]any{"task_id": q.TaskID, "patch_id": q.PatchID}); err == nil || !strings.Contains(err.Error(), "writable workspace") || out.WorkspaceChanged {
		t.Fatalf("tool: %+v %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(root, "sibling.txt")); !os.IsNotExist(err) {
		t.Fatalf("outside file: %v", err)
	}
	if cp, err := b.Checkpoints(); err != nil || len(cp) != 0 {
		t.Fatalf("denied write created a checkpoint: %+v %v", cp, err)
	}
}

func TestWorktreeBatchStopsBeforeUnauthorizedWriteOrAfterFatalCheck(t *testing.T) {
	b := newWorktreeTestBot(t)
	createReviewTask(t, b, "first", "first.txt")
	createReviewTask(t, b, "last", "last.txt")
	ctx := t.Context()
	args := map[string]any{"task_ids": []any{"first", "last"}}
	diff := worktreeTool{bot: b, name: "worktree_diff"}
	apply := worktreeTool{bot: b, name: "worktree_apply"}
	page, err := diff.Execute(ctx, args)
	if err != nil {
		t.Fatal(err)
	}
	header, _, _ := strings.Cut(page.Text, "\n")
	args["patch_id"] = strings.TrimPrefix(header, "patch_id=")
	sid := b.CurrentSessionID()
	if _, err := b.sessions.checkpoints.BeginMessage(sid, "batch"); err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, func() error { return b.sessions.checkpoints.Finish(sid) })
	check := func(reason string) {
		t.Helper()
		out, err := apply.Execute(ctx, args)
		if err == nil || !strings.Contains(err.Error(), reason) || errors.Is(err, worktree.ErrApplyCheck) || out.WorkspaceChanged {
			t.Fatalf("expected batch stop for %s, got %+v %v", reason, out, err)
		}
		for _, name := range []string{"first.txt", "last.txt"} {
			if _, err := os.Stat(name); !os.IsNotExist(err) {
				t.Fatalf("unexpected write to %s: %v", name, err)
			}
		}
	}
	e := b.getAgent().Executor()
	b.SetFullAccess(true)
	e.SetPermissionPolicy(permission.PermissionsDecl{Deny: []string{"write(/last.txt)"}}, b.cwd, b.home)
	check("denied by rule")
	b.SetFullAccess(false)
	e.SetPermissionPolicy(permission.PermissionsDecl{Ask: []string{"edit(/last.txt)"}}, b.cwd, b.home)
	check("requires edit approval")
	e.SetPermissionPolicy(permission.PermissionsDecl{}, b.cwd, b.home)
	if runtime.GOOS == "windows" {
		return
	}
	// Simulate a fatal Git failure on just the first check. A conflict would
	// allow the second task to write, even though the first check never ran.
	bin := t.TempDir()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("REAL_GIT", git)
	t.Setenv("CHECK_MARKER", filepath.Join(bin, "failed"))
	stub := `#!/bin/sh
case " $* " in
  *" apply --check "*)
    if [ ! -e "$CHECK_MARKER" ]; then
      : > "$CHECK_MARKER"
      echo "fatal: simulated I/O error" >&2
      exit 128
    fi ;;
esac
exec "$REAL_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	check("simulated I/O error")
}

func TestWorktreeAgentAppliesIndependentFilesAndRewinds(t *testing.T) {
	for _, batch := range []bool{false, true} {
		t.Run(fmt.Sprintf("batch=%v", batch), func(t *testing.T) {
			b := newWorktreeTestBot(t)
			ctx := t.Context()
			sid := b.EnsureSessionIdentity()
			write := func(path, data string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write("registry", "local\n")
			ids := []any{"east"}
			if batch {
				ids = append(ids, "west", "north")
			}
			for _, arg := range ids {
				id := arg.(string)
				lease, err := worktree.Acquire(sid, id)
				if err != nil {
					t.Fatal(err)
				}
				info, err := lease.OpenSnapshot(ctx, b.cwd, id)
				if err != nil {
					t.Fatal(err)
				}
				write(filepath.Join(info.Path, "registry"), "local "+id+"\n")
				write(filepath.Join(info.Path, id), id)
				if err := lease.Close(); err != nil {
					t.Fatal(err)
				}
			}
			args := map[string]any{"task_id": "east"}
			wantBefore := "updated after snapshot\n"
			wantAfter := wantBefore
			if batch {
				args = map[string]any{"task_ids": ids}
				wantBefore = "local\n"
				wantAfter = "local east\n"
			}
			write("registry", wantBefore)
			diff := worktreeTool{bot: b, name: "worktree_diff"}
			apply := worktreeTool{bot: b, name: "worktree_apply"}
			review, err := diff.Execute(ctx, args)
			if err != nil {
				t.Fatal(err)
			}
			header, _, _ := strings.Cut(review.Text, "\n")
			args["patch_id"] = strings.TrimPrefix(header, "patch_id=")
			if !batch {
				q := protocol.WorktreeRequest{Action: "apply", SessionID: sid, TaskID: "east", PatchID: args["patch_id"].(string)}
				if r, err := b.Worktree(ctx, q); !errors.Is(err, worktree.ErrApplyCheck) || r.Applied == nil || *r.Applied {
					t.Fatalf("unexpected host write: %+v %v", r, err)
				}
				if _, err := os.Stat("east"); !os.IsNotExist(err) {
					t.Fatal("host partially applied a conflicting patch")
				}
			}
			cp := b.sessions.checkpoints
			turn, err := cp.BeginMessage(sid, "merge")
			if err != nil {
				t.Fatal(err)
			}
			out, err := apply.Execute(ctx, args)
			if !out.WorkspaceChanged || !errors.Is(err, worktree.ErrApplyCheck) || !strings.Contains(err.Error(), "registry") || !strings.Contains(strings.ToLower(err.Error()), "partially applied") || strings.Contains(err.Error(), "saving integration") {
				t.Fatalf("partial result: %+v %v", out, err)
			}
			if batch && (!strings.Contains(err.Error(), "east applied") || !strings.Contains(err.Error(), "west partially applied") || !strings.Contains(err.Error(), "north partially applied")) {
				t.Fatal(err)
			}
			if err := cp.Finish(sid); err != nil {
				t.Fatal(err)
			}
			for _, arg := range ids {
				id := arg.(string)
				if got, err := os.ReadFile(id); err != nil || string(got) != id {
					t.Fatalf("%s: %q %v", id, got, err)
				}
			}
			if got, err := os.ReadFile("registry"); err != nil || string(got) != wantAfter {
				t.Fatalf("registry: %q %v", got, err)
			}
			if _, err := cp.Rewind(sid, turn); err != nil {
				t.Fatal(err)
			}
			if got, err := os.ReadFile("registry"); err != nil || string(got) != wantBefore {
				t.Fatalf("rewind registry: %q %v", got, err)
			}
			for _, arg := range ids {
				if _, err := os.Stat(arg.(string)); !os.IsNotExist(err) {
					t.Fatalf("rewind %v: %v", arg, err)
				}
			}
		})
	}
}

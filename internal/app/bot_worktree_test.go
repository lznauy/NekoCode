package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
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
	"nekocode/tools/taskbridge"
)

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
	if text := runCommand("/worktree remove first"); !strings.Contains(text, "contains") {
		t.Fatal("silently discarded changes: ", text)
	}
	if text := runCommand("/worktree remove first --discard"); !strings.Contains(text, "Worktree removed") {
		t.Fatal(text)
	}
	if _, e := task.Execute(t.Context(), map[string]any{"resume_id": "first", "prompt": "task-first"}); e == nil {
		t.Fatal("resumed removed task")
	}
}

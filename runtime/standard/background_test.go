package standard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nekocode/agent/mode"
	core "nekocode/internal/app"
	"nekocode/internal/config"
	"nekocode/internal/testutil"
	"nekocode/internal/worktree"
	controlruntime "nekocode/runtime"
)

func TestSuperAgentBackgroundRealBotAndAutomaticReview(t *testing.T) {
	for _, tc := range []struct {
		name, scope string
		dirty       bool
	}{
		{"read_tools", "read_tools_only", false},
		{"inspect_current_changes", "inspect", true},
		{"general_worktrees", "general", false},
		{"general_dirty_snapshots", "general", true},
	} {
		t.Run(tc.name, func(t *testing.T) { testSuperAgentBackgroundRealBot(t, tc.scope, tc.dirty, false) })
	}
}

func TestDispatchReadsCompletedReportBeforeReview(t *testing.T) {
	testSuperAgentBackgroundRealBot(t, "inspect", false, true)
}

func testSuperAgentBackgroundRealBot(t *testing.T, scope string, dirty, earlyRead bool) {
	general := scope == "general"
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("HOME", t.TempDir())
	path := filepath.Join(root, "evidence.txt")
	if err := os.WriteFile(path, []byte("real worker evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	if general || dirty {
		for _, args := range [][]string{{"init"}, {"config", "user.name", "Fixture"}, {"config", "user.email", "fixture@example.invalid"}, {"add", "."}, {"commit", "-m", "baseline"}} {
			if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("git: %s %v", out, err)
			}
		}
	}
	parentContent := "real worker evidence"
	if dirty {
		parentContent += " with uncommitted changes"
		if err := os.WriteFile(path, []byte(parentContent), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "new.txt"), []byte("parent untracked file"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	submission := func(marker string) map[string]any {
		if scope == "inspect" {
			return map[string]any{"tool_scope": scope}
		}
		return map[string]any{"tool_scope": scope, "required_tools": []string{"read"}, "title": marker, "prompt": "WORK_" + marker + " read " + path}
	}
	releaseA, releaseB := make(chan struct{}), make(chan struct{})
	startedA, startedB := make(chan struct{}), make(chan struct{})
	reviews := make(chan string, 4)
	reportID := make(chan string, 1)
	var mainCalls, workerA, workerB atomic.Int32
	toolCall := func(name string, args any) map[string]any {
		data, _ := json.Marshal(args)
		return map[string]any{"index": 0, "id": fmt.Sprint(name, time.Now().UnixNano()), "type": "function", "function": map[string]any{"name": name, "arguments": string(data)}}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages json.RawMessage `json:"messages"`
			Tools    []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		child := false
		for _, tool := range req.Tools {
			if tool.Function.Name == "nekocode_submit_result" {
				child = true
			}
		}
		var delta map[string]any
		finish := "stop"
		if child {
			for _, tool := range req.Tools {
				name := tool.Function.Name
				if strings.HasPrefix(name, "worktree_") {
					t.Errorf("worker exposed parent tool %s", name)
				}
				if !general && (name == "write" || name == "edit" || name == "capability") || scope == "read_tools_only" && name == "shell" {
					t.Errorf("read-only executor exposed %s", tool.Function.Name)
				}
			}
			if general && !strings.Contains(string(req.Messages), "/worktrees/") {
				t.Error("general executor did not receive isolated workspace")
			}
			marker := "A"
			counter, started, release := &workerA, startedA, releaseA
			if strings.Contains(string(req.Messages), "WORK_B") {
				marker = "B"
				counter, started, release = &workerB, startedB, releaseB
			}
			step := counter.Add(1)
			if step == 1 {
				close(started)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				delta = map[string]any{"tool_calls": []any{toolCall("read", map[string]any{"path": "evidence.txt", "startLine": 1, "endLine": 1})}}
			} else if general && step == 2 {
				delta = map[string]any{"tool_calls": []any{toolCall("write", map[string]any{"path": "evidence.txt", "content": "modified " + marker + "\n"})}}
			} else {
				if dirty && !strings.Contains(string(req.Messages), parentContent) {
					t.Error("worker read old committed code")
				}
				if !strings.Contains(string(req.Messages), "real worker evidence") {
					t.Error("worker did not execute the real read tool")
				}
				delta = map[string]any{"tool_calls": []any{toolCall("nekocode_submit_result", map[string]any{"outcome": "complete", "summary": "VERIFIED_" + marker})}}
			}
			finish = "tool_calls"
		} else {
			integrationTools := 0
			for _, tool := range req.Tools {
				switch tool.Function.Name {
				case "worktree_diff", "worktree_verify", "worktree_apply", "worktree_remove":
					integrationTools++
				case "read", "edit", "write", "shell", "task_result", "task_submit", "task_cancel", "task_list", "agent_profiles", "question", "todo_create", "todo_update":
				default:
					t.Errorf("coordinator exposed execution tool %q", tool.Function.Name)
				}
			}
			if integrationTools != 4 {
				t.Errorf("expected four worktree tools, got %d", integrationTools)
			}
			turn := mainCalls.Add(1)
			if turn == 2 || turn == 4 {
				// Both requests share the session. Earlier acceptance receipts
				// must not accumulate instructions for the next dispatch.
				if got := strings.Count(string(req.Messages), "end this turn with brief progress"); got != 1 {
					t.Errorf("expected one yield instruction on turn %d, got %d", turn, got)
				}
			}
			switch turn {
			case 1:
				delta = map[string]any{"tool_calls": []any{toolCall("task_submit", submission("A"))}}
				finish = "tool_calls"
			case 2:
				if !strings.Contains(string(req.Messages), "[Background task accepted] plan_id=") {
					t.Error("task_submit did not return acceptance receipt")
				}
				delta = map[string]any{"content": "A dispatched"}
			case 3:
				delta = map[string]any{"tool_calls": []any{toolCall("task_submit", submission("B"))}}
				finish = "tool_calls"
			case 4:
				if earlyRead {
					select {
					case id := <-reportID:
						delta = map[string]any{"tool_calls": []any{toolCall("task_result", map[string]any{"id": id})}}
						finish = "tool_calls"
					case <-r.Context().Done():
						return
					}
				} else {
					delta = map[string]any{"content": "B dispatched"}
				}
			default:
				marker := "A"
				if strings.Contains(string(req.Messages), "VERIFIED_B") && workerA.Load() < 2 {
					marker = "B"
				}
				reviews <- marker
				if !strings.Contains(string(req.Messages), "[Background task results]") {
					t.Error("review was not activated by a completion notification")
				}
				delta = map[string]any{"content": "Reviewed " + marker}
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, choice := range []any{map[string]any{"index": 0, "delta": delta}, map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}} {
			data, _ := json.Marshal(map[string]any{"choices": []any{choice}})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	if err := config.Save(config.Config{Active: "local/test", Providers: []config.ProviderConfig{{Name: "local", APIKey: "test-only", BaseURL: server.URL + "/v1", Protocol: "openai", Models: []config.ModelDefinition{{Name: "test", Model: "test"}}}}}); err != nil {
		t.Fatal(err)
	}
	bot, err := core.New()
	if err != nil {
		t.Fatal(err)
	}
	assertFixtureModel(t, bot, "local/test", server.URL+"/v1")
	if err := bot.SetInteractionMode(mode.SuperAgent); err != nil {
		t.Fatal(err)
	}
	if general {
		bot.SetFullAccess(true)
	}
	rt := FromBot(bot)
	defer testutil.Cleanup(t, rt.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	await := func(ch <-chan struct{}) {
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatalf("worker did not start: main=%d; %s", mainCalls.Load(), runtimeTestDiagnostic(rt))
		}
	}
	a, err := rt.StartRun(ctx, controlruntime.Input{Text: "Investigate WORK_A"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitRun(ctx, a); err != nil {
		t.Fatal(err)
	}
	await(startedA)
	if current, ok := rt.CurrentRun(); !ok || current.ID != a {
		t.Fatalf("background events replaced current foreground run: %+v", current)
	}
	b, err := rt.StartRun(ctx, controlruntime.Input{Text: "Investigate WORK_B independently"})
	if err != nil {
		t.Fatal(err)
	}
	if !earlyRead {
		if err := rt.WaitRun(ctx, b); err != nil {
			t.Fatal(err)
		}
	}
	await(startedB)
	tasks, err := rt.BackgroundTasks("")
	if err != nil || len(tasks) != 2 {
		t.Fatalf("missing tasks: %+v %v", tasks, err)
	}
	for _, task := range tasks {
		if task.Status != "running" || task.ReviewPolicy != "batch" {
			t.Fatalf("expected overlapping tasks with batch review: %+v", tasks)
		}
		if general && task.Isolation != "worktree" || !general && task.Isolation != "shared" {
			t.Fatalf("unexpected isolation for %s: %+v", scope, task)
		}
	}
	if scope == "inspect" {
		prompts := []string{tasks[0].Prompt, tasks[1].Prompt}
		if !slices.Contains(prompts, "Investigate WORK_A") || !slices.Contains(prompts, "Investigate WORK_B independently") {
			t.Fatalf("inspection did not forward both requests: %q", prompts)
		}
	}
	close(releaseB)
	if earlyRead {
		// Hold the dispatch response until B has a real, unclaimed receipt.
		for {
			items, err := rt.BackgroundTasks("")
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(items, func(task controlruntime.BackgroundTask) bool {
				return task.GroupID == string(b) && task.Status == "completed"
			})
			if i >= 0 {
				reportID <- items[i].ID
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("missing B receipt")
			case <-time.After(5 * time.Millisecond):
			}
		}
		if err := rt.WaitRun(ctx, b); err != nil {
			t.Fatal(err)
		}
		if run, ok := rt.LookupRun(b); !ok || run.Output != "后台任务已派发，正在等待完成通知。" {
			t.Fatalf("premature dispatch answer: %+v", run)
		}
	}
	select {
	case marker := <-reviews:
		if marker != "B" {
			t.Fatalf("wrong review %s", marker)
		}
	case <-ctx.Done():
		t.Fatal("B did not activate coordinator")
	}
	close(releaseA)
	select {
	case marker := <-reviews:
		if marker != "A" {
			t.Fatalf("wrong review %s", marker)
		}
	case <-ctx.Done():
		t.Fatal("A did not activate coordinator")
	}
	if mainCalls.Load() != 6 {
		t.Fatalf("unexpected parent turn count %d", mainCalls.Load())
	}
	if general {
		content, err := os.ReadFile(path)
		if err != nil || string(content) != parentContent {
			t.Fatalf("worker changed parent workspace: %q %v", content, err)
		}
		items, err := worktree.List(bot.CurrentSessionID())
		if err != nil || len(items) != 2 {
			t.Fatalf("worktrees not retained: %+v %v", items, err)
		}
		tasks, err := rt.BackgroundTasks(bot.CurrentSessionID())
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, item := range items {
			i := slices.IndexFunc(tasks, func(task controlruntime.BackgroundTask) bool { return task.ID == item.TaskID })
			if i < 0 || tasks[i].Review == nil || tasks[i].Review.WorkspaceBase != item.Base || tasks[i].Review.SourceHead != item.SourceHead || tasks[i].ResultRef == "" {
				t.Fatalf("background result missing workspace baseline for %s: %+v", item.TaskID, tasks)
			}
			if stats := tasks[i].Review.WorktreeChanges; stats.State != "changed" || stats.Files != 1 || stats != item.Changes {
				t.Fatalf("handoff %+v item %+v", stats, item)
			}
			if item.Snapshot != dirty {
				t.Fatalf("wrong snapshot mode: %+v", item)
			}
			if dirty {
				if content, err := os.ReadFile(filepath.Join(item.Path, "new.txt")); err != nil || string(content) != "parent untracked file" {
					t.Fatalf("snapshot omitted new file: %q %v", content, err)
				}
			}
			content, err := os.ReadFile(filepath.Join(item.Path, "evidence.txt"))
			if err != nil {
				t.Fatal(err)
			}
			seen[string(content)] = true
		}
		if !seen["modified A\n"] || !seen["modified B\n"] {
			t.Fatalf("parallel edits were not isolated: %v", seen)
		}
		if run, ok := rt.CurrentRun(); ok {
			if err := rt.WaitRun(ctx, run.ID); err != nil {
				t.Fatal(err)
			}
		}
		testWorktreeManagement(t, rt, items[0], path)

	}
}

func testWorktreeManagement(t *testing.T, rt *controlruntime.Runtime, item worktree.Info, path string) {
	t.Helper()
	ctx := t.Context()
	list, err := rt.Worktree(ctx, controlruntime.WorktreeRequest{Action: "list"})
	if err != nil || len(list.Items) != 2 || list.Items[0].Summary.Files != 1 || list.SessionID == "" {
		t.Fatalf("list %+v %v", list, err)
	}
	q := controlruntime.WorktreeRequest{Action: "diff", SessionID: list.SessionID, TaskID: item.TaskID}
	diff, err := rt.Worktree(ctx, q)
	if err != nil || diff.PatchID == "" || !strings.Contains(diff.Patch, "+modified") || strings.Contains(diff.Patch, "parent untracked file") {
		t.Fatalf("diff %+v %v", diff, err)
	}
	q.Action = "apply"
	q.PatchID = strings.Repeat("0", 64)
	if _, err := rt.Worktree(ctx, q); err == nil {
		t.Fatal("stale patch accepted")
	}
	q.PatchID = diff.PatchID
	applied, err := rt.Worktree(ctx, q)
	if err != nil || applied.Applied == nil || !*applied.Applied {
		t.Fatalf("apply %+v %v", applied, err)
	}
	if content, err := os.ReadFile(path); err != nil || !strings.HasPrefix(string(content), "modified ") {
		t.Fatalf("parent %s %v", content, err)
	}
	list, err = rt.Worktree(ctx, controlruntime.WorktreeRequest{Action: "list"})
	if err != nil || len(list.Items) != 2 || list.Items[0].AppliedPatchID != diff.PatchID || list.Items[0].Summary.State != "applied" {
		t.Fatalf("application record %+v %v", list, err)
	}
	q.Action, q.PatchID = "verify", ""
	v, err := rt.Worktree(ctx, q)
	if err != nil || v.Verification == nil || !v.Verification.Reverse || v.Verification.Forward {
		t.Fatalf("verify %+v %v", v, err)
	}
	q.Action = "remove"
	if _, err := rt.Worktree(ctx, q); err == nil {
		t.Fatal("dirty worktree removed without discard")
	}
	if item.Snapshot {
		if err := rt.DeleteSubagent(ctx, list.SessionID, item.TaskID); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(item.Path); err != nil {
			t.Fatalf("applied snapshot lost after task deletion: %v", err)
		}
		return
	}
	q.Discard = true
	if removed, err := rt.Worktree(ctx, q); err != nil || !removed.Removed {
		t.Fatalf("remove %+v %v", removed, err)
	}
}

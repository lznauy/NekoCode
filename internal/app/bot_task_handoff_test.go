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
	"sync/atomic"
	"testing"

	"nekocode/agent/contextmgr"
	"nekocode/agent/mode"
	"nekocode/internal/config"
	"nekocode/internal/worktree"
	"nekocode/protocol"
	"nekocode/session"
	"nekocode/tools/taskbridge"
)

func TestForkUsesCurrentParentSnapshotAndKeepsSourceWorkspace(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	b := newPersistTestBot(t)
	b.EnsureSessionIdentity()
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git: %s %v", out, err)
		}
	}
	git("init")
	git("config", "user.name", "Fixture")
	git("config", "user.email", "fixture@example.invalid")
	if err := os.WriteFile(filepath.Join(root, "version.txt"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-m", "baseline")
	parent := b.CurrentSessionID()
	lease, err := worktree.Acquire(parent, "source")
	if err != nil {
		t.Fatal(err)
	}
	old, err := lease.Open(t.Context(), root, "source", false)
	if err != nil {
		t.Fatal(err)
	}
	if err = lease.Close(); err != nil {
		t.Fatal(err)
	}
	child, err := session.OpenSubagent(parent, "source", root, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []func() error{
		func() error { return child.SetIsolation("worktree") },
		func() error { return child.SetGroupID("original-plan") },
		func() error { return child.SetWorkspaceKind("head") },
		func() error { return child.SetWorkspaceBaseline(old.Base, old.SourceHead) },
		func() error { return child.SetToolCeiling([]string{"read", "shell"}) },
		func() error { return child.Begin("builtin/executor", "original investigation", nil) },
		func() error {
			return child.Checkpoint(contextmgr.ManagerSnapshot{}, "completed", "source finding: retry works")
		},
		child.Close,
	} {
		if err := action(); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.WriteFile(filepath.Join(root, "version.txt"), []byte("fixed"), 0600); err != nil {
		t.Fatal(err)
	}
	host := &isolationCaptureHost{}
	definition, _ := mode.Resolve(mode.SuperAgent)
	ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), host)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var request struct {
			Messages json.RawMessage `json:"messages"`
			Tools    []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			http.Error(w, "bad request", 400)
			return
		}
		if !strings.Contains(string(request.Messages), "source finding: retry works") || !strings.Contains(string(request.Messages), "OLD workspace/version") {
			t.Error("prior finding or version warning missing from worker context")
		}
		for _, tool := range request.Tools {
			switch tool.Function.Name {
			case "read", "shell", "task_result", "nekocode_submit_result":
			default:
				t.Errorf("fork expanded execution ceiling: %s", tool.Function.Name)
			}
		}
		path := filepath.Join(os.Getenv("HOME"), ".nekocode", "worktrees", parent, host.work.ID, "tree", "version.txt")
		if data, err := os.ReadFile(path); err != nil || string(data) != "fixed" {
			t.Errorf("worker saw stale parent code: %q, %v", data, err)
		}
		args, _ := json.Marshal(map[string]any{"outcome": "complete", "summary": "fixture handoff checked", "verification_checks": []any{map[string]any{"name": "fixture", "status": "passed", "evidence": "source evidence and new snapshot"}}})
		delta := map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "finish", "type": "function", "function": map[string]any{"name": "nekocode_submit_result", "arguments": string(args)}}}}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, choice := range []any{map[string]any{"index": 0, "delta": delta}, map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}} {
			data, _ := json.Marshal(map[string]any{"choices": []any{choice}})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	model := config.ModelConfig{Name: "fixture", Model: "fixture", BaseURL: server.URL + "/v1", Protocol: "openai", APIKey: "fixture", ContextWindow: 64000}
	spec := taskbridge.TaskSpec{ForkID: "source", Isolation: "snapshot", Prompt: "verify the parent fixes", RequiredTools: []string{"shell"}, MaxSteps: 3}
	result, err := b.submitBackgroundTask(ctx, spec, b.testTaskParent(model))
	if err != nil {
		t.Fatal(err)
	}
	if result.ID == "source" || host.work.GroupID != "original-plan" {
		t.Fatalf("fork overwrote source or lost demand ownership: %+v", host.work)
	}
	worker := &isolationTestWorker{}
	submitted, err := host.work.Run(protocol.WithExecutionIdentity(t.Context(), protocol.ExecutionIdentity{AttemptID: "runtime-attempt"}), worker)
	if err != nil {
		t.Fatal(err)
	}
	if submitted.Review == nil || submitted.Review.WorkspacePath == "" || submitted.Review.WorkspaceBase == "" || submitted.Review.SourceHead == "" {
		t.Fatalf("workspace baseline missing: %+v", submitted.Review)
	}
	if submitted.Review.Summary != "fixture handoff checked" || len(submitted.Review.Checks) != 1 || submitted.Review.Checks[0].Name != "fixture" || submitted.Review.Checks[0].Evidence != "source evidence and new snapshot" || submitted.Review.Checks[0].Status != "passed" {
		t.Fatalf("structured handoff lost: %+v", submitted.Review)
	}
	if requests.Load() != 1 {
		t.Fatalf("worker requests = %d, want 1", requests.Load())
	}
	if data, err := os.ReadFile(filepath.Join(old.Path, "version.txt")); err != nil || string(data) != "old" {
		t.Fatalf("source workspace changed: %q, %v", data, err)
	}
	metadata, err := session.ReadSubagentMetadata(parent, "source")
	if err != nil || metadata.RunCount != 1 {
		t.Fatalf("source attempt changed: %+v, %v", metadata, err)
	}
	host.work = protocol.BackgroundWork{}
	spec.RequiredTools = []string{"edit"}
	if _, err = b.submitBackgroundTask(ctx, spec, b.testTaskParent(model)); err == nil || host.work.ID != "" {
		t.Fatal("expanded tool ceiling admitted")
	}
}

package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"nekocode/bot/config"
	tools "nekocode/bot/extension/tool"
	toolcore "nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/extension/tool/runtime/taskbridge"
	"nekocode/bot/extension/tool/runtime/workspace"
	"nekocode/bot/session"
)

func TestPackagedWorkerResumeChecksResolvedBindingBeforeModelUse(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("HOME", t.TempDir())
	role := filepath.Join(root, ".nekocode", "roles", "reviewer")
	manifest := "schema_version: 2\nid: reviewer\ninstructions: Inspect the request.\ntools: [builtin/read, builtin/context_refs, builtin/evidence]\nskills: [{use: self/extra}]\nmcp: [{use: project/manual, tools: [lookup]}]\n"
	workflow := "---\nname: extra\ndescription: Checks\n---\nReview procedure."
	writeRoleFixture(t, filepath.Join(role, "role.yaml"), manifest)
	skillPath := filepath.Join(role, "skills", "extra", "SKILL.md")
	writeRoleFixture(t, skillPath, workflow)
	service := serveRoleTestMCPWithOutput(t, strings.Repeat("handbook ", 3000))
	setService := func(url string) {
		writeRoleFixture(t, filepath.Join(root, ".nekocode", ".mcp.json"), fmt.Sprintf(`{"mcpServers":{"manual":{"url":%q}}}`, url))
	}
	setService(service.url)

	extra := filepath.Join(t.TempDir(), "reference.txt")
	writeRoleFixture(t, extra, "approved external project reference")
	var requests atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Messages json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		n := requests.Add(1)
		data := string(req.Messages)
		tool := "nekocode_submit_result"
		args := `{"outcome":"complete","summary":"finished","evidence":["checked"],"files":[],"verification":"reviewed","unfinished":[],"risks":[]}`
		switch n {
		case 1:
			tool, args = "capability", `{"action":"call","server":"project/manual","tool":"lookup","args":{}}`
		case 2:
			tool, args = "read", `{"path":"ordinary.txt"}`
			fallthrough
		case 3, 4:
			if !strings.Contains(data, "handbook") || !strings.Contains(data, "initial worker request") {
				t.Errorf("authorized request %d lost its prior workflow or tool output", n)
			}
		case 5:
			tool, args = "read", fmt.Sprintf(`{"path":%q}`, extra)
			fallthrough
		case 6, 7:
			if strings.Contains(data, "handbook") || strings.Contains(data, "initial worker request") {
				t.Error("fresh task received the previous worker's private context")
			}
		default:
			t.Errorf("unexpected worker request #%d", n)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c%d\",\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":%q}}]}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n", n, tool, args)
	}))
	defer model.Close()
	if err := config.Save(config.Config{Active: "local/worker", Providers: []config.ProviderConfig{{Name: "local", APIKey: "fixture", BaseURL: model.URL, Protocol: "openai", Models: []config.ModelDefinition{{Name: "worker", Model: "worker"}}}}}); err != nil {
		t.Fatal(err)
	}
	b, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	b.SetFullAccess(true)
	granted := t.TempDir()
	if _, err := b.toolbox.Workspace().AddSessionRoot(granted, workspace.AccessReadOnly); err != nil {
		t.Fatal(err)
	}
	writeRoleFixture(t, filepath.Join(root, "ordinary.txt"), "public project fixture")
	builtinRead, err := b.toolbox.Registry.Get("read")
	if err != nil {
		t.Fatal(err)
	}
	var observed atomic.Bool
	b.toolbox.Registry.RegisterWithOptions(observedWorkspaceRead{builtinRead, func(ctx context.Context) {
		w, ok := workspace.FromContext(ctx)
		if !ok || w == b.toolbox.Workspace() {
			t.Error("shared worker received the parent workspace")
			return
		}
		scope := w.PrivateFiles()
		parentDir, err := b.ag.ToolExecutionState().OutputStore.Directory()
		if err != nil {
			t.Error(err)
			return
		}
		want := filepath.Join(parentDir, "subagents", taskbridge.TaskIDFromCtx(ctx))
		if scope.Output != want || !slices.ContainsFunc(w.Snapshot(), func(r workspace.Root) bool { return r.Path == granted && r.Access == workspace.AccessReadOnly }) {
			t.Errorf("worker workspace roots: %v", w.Snapshot())
		}
		for _, path := range []string{parentDir, filepath.Join(parentDir, "subagents", "other"), filepath.Join(os.Getenv("HOME"), ".nekocode", "tmp", "images", "another")} {
			if _, _, allowed, _ := w.CheckRead(path); allowed {
				t.Errorf("private directory %s is among worker grants", path)
			}
		}
		if _, _, ok, err := w.CheckWrite(filepath.Join(root, "new.txt")); err != nil || !ok {
			t.Errorf("shared project write: %t %v", ok, err)
		}
		if _, _, ok, err := w.CheckRead(want); err != nil || !ok {
			t.Errorf("own outputs: %t %v", ok, err)
		}
		observed.Store(true)
	}}, tools.RegistrationOptions{DelegationAllowed: true, PlanAllowed: true})
	task, err := b.toolbox.Registry.Get("task")
	if err != nil {
		t.Fatal(err)
	}
	run := func(id, prompt string, resume bool) error {
		args := map[string]any{"prompt": prompt}
		if resume {
			args["resume_id"] = id
		} else {
			args["profile"] = "project/reviewer"
		}
		_, err := task.Execute(taskbridge.WithTaskID(t.Context(), id), args)
		return err
	}
	if err := run("private", "initial worker request", false); err != nil {
		t.Fatal(err)
	}
	if !observed.Load() {
		t.Fatal("real worker did not receive the scoped file tool")
	}
	dir, err := b.ag.ToolExecutionState().OutputStore.Child("subagents").Child("private").Directory()
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "result-*.txt"))
	if err != nil || len(files) == 0 {
		t.Fatalf("large tool output was not externalized: %v %v", files, err)
	}
	if service.methodCalls.Load() != 1 {
		t.Fatal("worker did not use its private tool")
	}
	if err := run("private", "continue", true); err != nil {
		t.Fatal(err)
	}
	assertBlocked := func() {
		t.Helper()
		err := run("private", "continue", true)
		if err == nil || !strings.Contains(err.Error(), "scope changed") || requests.Load() != 4 {
			t.Fatalf("changed binding reached the worker, requests=%d err=%v", requests.Load(), err)
		}
		info, err := session.ReadSubagentMetadata(b.CurrentSessionID(), "private")
		if err != nil || info.RunCount != 2 || info.Status != "completed" {
			t.Fatalf("rejection changed the saved task: %+v %v", info, err)
		}
	}
	manager := b.toolbox.Workspace()
	manager.DropSession(b.CurrentSessionID())
	manager.SetSession(b.CurrentSessionID())
	assertBlocked()
	if _, err := manager.AddSessionRoot(granted, workspace.AccessReadOnly); err != nil {
		t.Fatal(err)
	}
	writeRoleFixture(t, skillPath, workflow+" Updated.")
	assertBlocked()
	writeRoleFixture(t, skillPath, workflow)
	setService(serveRoleTestMCP(t).url)
	assertBlocked()
	setService(service.url)
	narrower := strings.Split(manifest, "mcp:")[0]
	writeRoleFixture(t, filepath.Join(role, "role.yaml"), narrower)
	assertBlocked()
	if err := run("fresh", "start fresh", false); err != nil {
		t.Fatal(err)
	}
	if err := run("fresh", "resume after one-time access", true); err == nil || !strings.Contains(err.Error(), "scope changed") || requests.Load() != 6 {
		t.Fatalf("prior one-attempt project grant restored without current authority: requests=%d err=%v", requests.Load(), err)
	}
	if _, err := manager.AddSessionRoot(filepath.Dir(extra), workspace.AccessReadOnly); err != nil {
		t.Fatal(err)
	}
	if err := run("fresh", "resume with explicit project access", true); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 7 {
		t.Errorf("fresh worker was not started: %d requests", requests.Load())
	}
}

type observedWorkspaceRead struct {
	toolcore.Tool
	observe func(context.Context)
}

func (r observedWorkspaceRead) Execute(ctx context.Context, args map[string]any) (toolcore.ToolOutput, error) {
	r.observe(ctx)
	return r.Tool.Execute(ctx, args)
}

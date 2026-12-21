package app

import (
	"context"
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
	"time"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/contextmgr"
	"nekocode/agent/mode"
	"nekocode/agent/subagent"
	"nekocode/extension/roles"
	"nekocode/internal/app/delegation"
	"nekocode/internal/config"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/session"
	toolcore "nekocode/tools/core"
	"nekocode/tools/permission"
	"nekocode/tools/taskbridge"
	"nekocode/tools/workspace"
)

type isolationCaptureHost struct {
	work protocol.BackgroundWork
	err  error
}

func (h *isolationCaptureHost) SubmitBackground(_ context.Context, work protocol.BackgroundWork) (protocol.BackgroundReceipt, error) {
	h.work = work
	if work.Release != nil {
		work.Release()
	}
	return protocol.BackgroundReceipt{ID: work.ID, GroupID: work.GroupID, Status: "queued"}, h.err
}
func (*isolationCaptureHost) CancelBackground(context.Context, string) error { return nil }

type isolationTestWorker struct{}

func (isolationTestWorker) Step(protocol.StepEvent) {}
func (isolationTestWorker) Confirm(protocol.ConfirmRequest) protocol.ConfirmReply {
	return protocol.ConfirmReply{}
}
func (isolationTestWorker) Ask(protocol.QuestionRequest) protocol.QuestionReply {
	return protocol.QuestionReply{}
}

type approvalRecordingWorker struct {
	isolationTestWorker
	asked []string
}

func (w *approvalRecordingWorker) Confirm(req protocol.ConfirmRequest) protocol.ConfirmReply {
	w.asked = append(w.asked, req.CallID)
	return protocol.ConfirmReply{}
}

func TestWorkerSeesOwnAssignmentWithSharedRequest(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	b.EnsureSessionIdentity()
	host := &isolationCaptureHost{}
	definition, _ := mode.Resolve(mode.SuperAgent)
	ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), host)
	const prompt = "Create one output per site."
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct{ Role, Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		want := fmt.Sprintf("Own site %d", requests.Add(1))
		found := false
		for _, m := range body.Messages {
			if m.Role == "user" && strings.Contains(m.Content, want) && strings.Contains(m.Content, prompt) {
				found = true
			}
		}
		if !found {
			t.Errorf("missing worker assignment %q alongside shared request", want)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"finish\",\"type\":\"function\",\"function\":{\"name\":\"nekocode_submit_result\",\"arguments\":\"{\\\"outcome\\\":\\\"complete\\\",\\\"summary\\\":\\\"done\\\"}\"}}]}}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	model := config.ModelConfig{Model: "fixture", Protocol: "openai", BaseURL: server.URL, APIKey: "fixture"}
	for _, title := range []string{"Own site 1", "Own site 2"} {
		spec := taskbridge.TaskSpec{Title: title, Prompt: prompt, Isolation: "shared"}
		if _, err := b.submitBackgroundTask(ctx, spec, b.testTaskParent(model)); err != nil {
			t.Fatal(err)
		}
		if _, err := host.work.Run(protocol.WithExecutionIdentity(ctx, protocol.ExecutionIdentity{AttemptID: host.work.ID}), isolationTestWorker{}); err != nil {
			t.Fatal(err)
		}
	}
	if requests.Load() != 2 {
		t.Fatalf("worker requests: %d", requests.Load())
	}
}

func TestRunningBackgroundWorkerFollowsSessionApprovalChanges(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	b.EnsureSessionIdentity()
	host := &isolationCaptureHost{}
	definition, _ := mode.Resolve(mode.SuperAgent)
	ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), host)
	step := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		step++
		name := "shell"
		args := `{"command":"printf %s \"$(pwd)\""}`
		switch step {
		case 1:
			b.SetFullAccess(true)
		case 2:
			b.SetFullAccess(false)
		default:
			name = "nekocode_submit_result"
			args = `{"outcome":"complete","summary":"Checked modes"}`
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call-%d\",\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":%q}}]}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n", step, name, args)
	}))
	defer server.Close()
	model := config.ModelConfig{Model: "fixture", Protocol: "openai", BaseURL: server.URL, APIKey: "fixture"}
	result, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{Prompt: "check approval changes", Isolation: "shared", RequiredTools: []string{"shell"}}, b.testTaskParent(model))
	if err != nil {
		t.Fatal(err)
	}
	worker := &approvalRecordingWorker{}
	runCtx := protocol.WithExecutionIdentity(t.Context(), protocol.ExecutionIdentity{AttemptID: "mode-change"})
	if _, err := host.work.Run(runCtx, worker); err != nil {
		t.Fatal(err)
	}
	if len(worker.asked) != 1 || worker.asked[0] != "call-2" {
		t.Fatalf("approval requests = %v, want only call-2 after switching back to manual", worker.asked)
	}
	resume := taskbridge.TaskSpec{ResumeID: result.ID, Prompt: "continue"}
	if _, err := b.submitBackgroundTask(ctx, resume, b.testTaskParent(model)); err == nil || !strings.Contains(err.Error(), "scope changed") {
		t.Fatalf("manual session could reopen history collected with full access: %v", err)
	}
	b.SetFullAccess(true)
	if _, err := b.submitBackgroundTask(ctx, resume, b.testTaskParent(model)); err != nil {
		t.Fatal(err)
	}
}

// These fixtures have a deliberately narrow saved worker. Their scope is part
// of the canonical record just as it would be after a real first submission.
func bindShellExecutorFixture(t *testing.T, b *Bot, child *session.SubagentSession, model config.ModelConfig) {
	t.Helper()
	profile, err := b.ext.AgentProfile("executor")
	if err != nil {
		t.Fatal(err)
	}
	profile.Tools = []string{"shell"}
	settings := b.Configuration()
	models, err := delegation.ResolveWorkerModels(&settings, model, "")
	if err != nil {
		t.Fatal(err)
	}
	binding := models.ExecutionBinding(subagent.RunConfig{Profile: profile}, b.toolbox.Registry, nil)
	access := b.getAgent().Executor().AccessObservation()
	access.WorkspaceHash = workspace.New(b.cwd, nil).ConfigurationHash()
	if err := child.BindExecution("worker-workspace/v2:"+delegation.WorkerScope(binding, access, nil), protocol.TaskRoleScope{}, nil); err != nil {
		t.Fatal(err)
	}
}

func preserveForegroundOutput(t *testing.T, b *Bot) string {
	t.Helper()
	ag := b.getAgent()
	output, err := ag.ToolExecutionState().OutputStore.BoundOutput(toolcore.ToolOutput{Text: strings.Repeat("x", toolcore.MaxOutputBytes+1)}, toolcore.MaxOutputBytes)
	if err != nil || output.Artifact.Path == "" {
		t.Fatalf("expected saved foreground output, got %q, %v", output.Artifact.Path, err)
	}
	if err := ag.Executor().AllowOutputFile(output.Artifact.Path); err != nil {
		t.Fatal(err)
	}
	return output.Artifact.Path
}

func initBackgroundRepo(t *testing.T) {
	t.Helper()
	for _, args := range [][]string{{"init"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "base"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s: %v", args, out, err)
		}
	}
}

func TestBackgroundIsolationRejectedBeforeAdmission(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	b := newPersistTestBot(t)
	b.EnsureSessionIdentity()
	definition, _ := mode.Resolve(mode.SuperAgent)
	for _, state := range []string{"outside Git", "no commit"} {
		if state == "no commit" {
			if out, err := exec.Command("git", "init").CombinedOutput(); err != nil {
				t.Fatalf("init: %s %v", out, err)
			}
		}
		for _, isolation := range []string{"snapshot", "worktree", "shared", ""} {
			host := &isolationCaptureHost{}
			ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), host)
			res, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{Prompt: "inspect", Inspect: true, Isolation: isolation}, b.testTaskParent(config.ModelConfig{}))
			if isolation == "" || isolation == "shared" {
				if err != nil || host.work.Isolation != "shared" {
					t.Errorf("%s %q: expected shared, got %q err=%v", state, isolation, host.work.Isolation, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "Git") || !strings.Contains(err.Error(), isolation) || host.work.ID != "" || res != nil {
				t.Errorf("%s %q: submitted=%q err=%v", state, isolation, host.work.ID, err)
			}
		}
		spec := taskbridge.TaskSpec{Inspect: true}
		if _, err := planBackgroundCheckout(t.Context(), root, "", "worktree", &spec); err == nil {
			t.Errorf("%s: mandatory worktree admitted", state)
		}
	}
}

func TestInspectionWorkspaceDefaults(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	initBackgroundRepo(t)
	for _, tc := range []struct {
		requested, role, want string
	}{
		{"", "", "shared"},
		{"", "worktree", "worktree"},
		{"worktree", "", "worktree"},
		{"snapshot", "", "worktree"},
		{"shared", "worktree", ""},
	} {
		spec := taskbridge.TaskSpec{Inspect: true, Isolation: tc.requested}
		plan, err := planBackgroundCheckout(t.Context(), root, tc.requested, tc.role, &spec)
		if tc.want == "" {
			if err == nil {
				t.Fatal("explicit shared bypassed mandatory worktree")
			}
			continue
		}
		if err != nil || spec.Isolation != tc.want || plan.snapshot != (tc.requested == "snapshot") || plan.preflight != nil {
			t.Fatalf("inspection %+v: isolation=%q plan=%+v err=%v", tc, spec.Isolation, plan, err)
		}
	}
}

func TestBackgroundAutomaticIsolationAndSavedWorkspace(t *testing.T) {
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
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-m", "base")
	definition, _ := mode.Resolve(mode.SuperAgent)
	host := &isolationCaptureHost{}
	ctx := protocol.WithCoordination(protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), host), protocol.Coordination{GroupID: "isolation-demand"})
	submit := func(spec taskbridge.TaskSpec) *taskbridge.TaskResult {
		t.Helper()
		r, err := b.submitBackgroundTask(ctx, spec, b.testTaskParent(config.ModelConfig{}))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	submit(taskbridge.TaskSpec{Prompt: "inspect git", Inspect: true, RequiredTools: []string{"shell", "read"}})
	if !host.work.ReadOnly || host.work.Workspace != root {
		t.Fatalf("inspection scope: %+v", host.work)
	}
	for _, tool := range []string{"write", "edit", "web_fetch", "lsp_hover", "capability"} {
		if _, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{Prompt: "inspect", Inspect: true, RequiredTools: []string{tool}}, b.testTaskParent(config.ModelConfig{})); err == nil || !strings.Contains(err.Error(), "unavailable") {
			t.Fatalf("inspection accepted %s: %v", tool, err)
		}
	}
	spec := taskbridge.TaskSpec{Prompt: "inspect", RequiredTools: []string{"shell"}}
	result := submit(spec)
	if host.work.Isolation != "worktree" || host.work.Workspace != filepath.Join(b.home, ".nekocode", "worktrees", host.work.SessionID, host.work.ID, "tree") || !strings.Contains(result.Content, "Isolation: worktree") {
		t.Fatalf("clean repository remained shared: %+v %s", host.work, result.Content)
	}
	automatic := host.work
	spec.Isolation = "shared"
	submit(spec)
	if host.work.Isolation != "shared" || host.work.Workspace != root {
		t.Fatalf("explicit shared ignored: %+v", host.work)
	}
	// Changes arriving while queued must fail preflight, rather than inspect stale HEAD.
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := automatic.Run(t.Context(), isolationTestWorker{}); err == nil || !strings.Contains(err.Error(), "preflight changed: uncommitted_changes") {
		t.Fatalf("stale automatic baseline accepted: %v", err)
	}
	// A failure before the first worker attempt is not a legacy task. The
	// unchanged task cannot be resumed; diagnose setup rather than a migration.
	_, resumeErr := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{ResumeID: automatic.ID, Prompt: "continue setup"}, b.testTaskParent(config.ModelConfig{}))
	if resumeErr == nil || !strings.Contains(resumeErr.Error(), "before its first execution attempt") || strings.Contains(resumeErr.Error(), "legacy") {
		t.Fatalf("preflight failure produced misleading recovery: %v", resumeErr)
	}
	spec.Isolation = ""
	result = submit(spec)
	if host.work.Isolation != "worktree" || host.work.SchedulingNote != "workspace_snapshot" || !strings.Contains(result.Content, "snapshot") {
		t.Fatalf("dirty checkout lost scope: %+v", host.work)
	}
	child, err := session.OpenSubagent(b.CurrentSessionID(), "saved-shared", root, false)
	if err != nil {
		t.Fatal(err)
	}
	bindShellExecutorFixture(t, b, child, config.ModelConfig{})
	if err = child.SetIsolation("shared"); err != nil {
		t.Fatal(err)
	}
	if err = child.SetToolCeiling([]string{"shell"}); err != nil {
		t.Fatal(err)
	}
	if err = child.Begin("builtin/executor", "previous", nil); err != nil {
		t.Fatal(err)
	}
	if err = child.Checkpoint(contextmgr.ManagerSnapshot{}, "completed", "previous result"); err != nil {
		t.Fatal(err)
	}
	if err = child.Close(); err != nil {
		t.Fatal(err)
	}
	git("checkout", "--", "file.txt")
	spec.ResumeID = "saved-shared"
	submit(spec)
	if host.work.Isolation != "shared" {
		t.Fatal("resume moved saved task into a new workspace")
	}
}

func TestBackgroundDependenciesRequireExplicitWorkspace(t *testing.T) {
	b := newPersistTestBot(t)
	b.EnsureSessionIdentity()
	definition, _ := mode.Resolve(mode.SuperAgent)
	for _, spec := range []taskbridge.TaskSpec{
		{Prompt: "verify upstream changes", RequiredTools: []string{"shell"}, After: []string{"upstream"}},
		{Prompt: "inspect shared report", ReadOnly: true, InputRefs: []string{"report-ref"}},
		{Prompt: "inspect upstream", Inspect: true, After: []string{"upstream"}},
	} {
		host := &isolationCaptureHost{}
		ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), host)
		_, err := b.submitBackgroundTask(ctx, spec, b.testTaskParent(config.ModelConfig{}))
		if err == nil || !strings.Contains(err.Error(), "share reports only") {
			t.Errorf("ambiguous workspace was not rejected clearly: %+v %v", spec, err)
		}
		if host.work.ID != "" {
			t.Error("ambiguous dependency reached admission")
		}
	}
}

func TestBackgroundReportDependenciesAcceptExplicitWorkspace(t *testing.T) {
	t.Chdir(t.TempDir())
	initBackgroundRepo(t)
	b := newPersistTestBot(t)
	b.EnsureSessionIdentity()
	definition, _ := mode.Resolve(mode.SuperAgent)
	for _, isolation := range []string{"shared", "worktree"} {
		host := &isolationCaptureHost{}
		ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), host)
		_, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{Prompt: "analyze reports only", After: []string{"upstream"}, Isolation: isolation}, b.testTaskParent(config.ModelConfig{}))
		if err != nil || host.work.Isolation != isolation {
			t.Fatalf("explicit report workspace rejected: %+v %v", host.work, err)
		}
	}
}

func TestBackgroundDispatchContinuesExplicitlyRestoredTodoPlan(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	b.EnsureSessionIdentity()
	b.sessions.ctxMgr.SelectTodoGroup("saved-plan")
	definition, _ := mode.Resolve(mode.SuperAgent)
	host := &isolationCaptureHost{}
	ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), host)
	_, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{Prompt: "continue work", Isolation: "shared"}, b.testTaskParent(config.ModelConfig{}))
	if err != nil || host.work.GroupID != "saved-plan" {
		t.Fatalf("worker detached from restored plan: %+v %v", host.work, err)
	}
	ctx = protocol.WithCoordination(ctx, protocol.Coordination{GroupID: "notification-plan", Notification: true})
	_, err = b.submitBackgroundTask(ctx, taskbridge.TaskSpec{Prompt: "follow up", Isolation: "shared"}, b.testTaskParent(config.ModelConfig{}))
	if err != nil || host.work.GroupID != "notification-plan" {
		t.Fatalf("notification switched plan scope: %+v %v", host.work, err)
	}
}

func TestBackgroundResumeUsesCanonicalDemandWithoutRetainedRuntimeHistory(t *testing.T) {
	t.Chdir(t.TempDir())
	model := backgroundTextModel(t)
	b := newPersistTestBot(t)
	b.SetFullAccess(true)
	b.EnsureSessionIdentity()
	b.sessions.ctxMgr.Add("user", "parent session", "user")
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	extra := t.TempDir()
	if _, err := b.toolbox.Workspace().AddSessionRoot(extra, workspace.AccessReadOnly); err != nil {
		t.Fatal(err)
	}
	child, err := session.OpenSubagent(b.CurrentSessionID(), "owned-task", b.cwd, false)
	if err != nil {
		t.Fatal(err)
	}
	// Task creation followed an earlier parent artifact and predates a later one.
	preserveForegroundOutput(t, b)
	bindShellExecutorFixture(t, b, child, model)
	if err = child.SetGroupID("original-plan"); err != nil {
		t.Fatal(err)
	}
	if err = child.SetToolCeiling([]string{"shell"}); err != nil {
		t.Fatal(err)
	}
	if err = child.SetIsolation("shared"); err != nil {
		t.Fatal(err)
	}
	if err = child.Begin("builtin/executor", "inspect", nil, "Inspect plan"); err != nil {
		t.Fatal(err)
	}
	if err = child.Checkpoint(contextmgr.ManagerSnapshot{}, "completed", "done"); err != nil {
		t.Fatal(err)
	}
	if err := child.Begin("builtin/executor", "review again", nil); err != nil {
		t.Fatal(err)
	}
	if err := child.Checkpoint(contextmgr.ManagerSnapshot{}, "completed", "reviewed"); err != nil {
		t.Fatal(err)
	}
	if err = child.Close(); err != nil {
		t.Fatal(err)
	}
	b.sessions.ctxMgr.SelectTodoGroup("original-plan")
	b.sessions.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "original work", Status: "pending"}})
	b.sessions.ctxMgr.SelectTodoGroup("new-run")
	b.sessions.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "unrelated work", Status: "pending"}})
	host := &isolationCaptureHost{}
	definition, _ := mode.Resolve(mode.SuperAgent)
	ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), host)
	if _, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{ResumeID: "owned-task", Prompt: "continue", ReadOnly: true}, b.testTaskParent(model)); err == nil || !strings.Contains(err.Error(), "scope changed") || host.work.ID != "" {
		t.Fatalf("worker with a reduced tool ceiling was admitted: %v", err)
	}
	saved, err := session.ReadSubagentMetadata(b.CurrentSessionID(), "owned-task")
	if err != nil || saved.LatestAttempt == nil {
		t.Fatalf("attempt missing: %v", err)
	}
	if _, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{ResumeID: saved.LatestAttempt.ID, Prompt: "continue"}, b.testTaskParent(model)); err == nil || !strings.Contains(err.Error(), "items[].id") || strings.Contains(err.Error(), "owned-task") || host.work.ID != "" {
		t.Fatalf("expected correction without dispatch: %v", err)
	}
	spec := taskbridge.TaskSpec{ResumeID: "owned-task", Prompt: "continue"}
	reopened, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, reopened.Close)
	if err := reopened.ResumeSession(b.CurrentSessionID()); err != nil {
		t.Fatal(err)
	}
	reopened.SetFullAccess(true)
	resumeReopened := func() error {
		_, err := reopened.submitBackgroundTask(ctx, spec, reopened.testTaskParent(model))
		return err
	}
	if err := resumeReopened(); err != nil {
		t.Fatalf("fresh window could not verify original artifact grants: %v", err)
	}
	freshWork := host.work
	if freshWork.Title != "Inspect plan" {
		t.Fatalf("resume lost original title: %q", freshWork.Title)
	}
	if _, err = b.submitBackgroundTask(ctx, spec, b.testTaskParent(model)); err != nil {
		t.Fatal(err)
	}
	b.SetFullAccess(false)
	if _, err := host.work.Run(t.Context(), isolationTestWorker{}); err == nil || !strings.Contains(err.Error(), "scope changed") {
		t.Fatalf("queued resume used a revoked permission mode: %v", err)
	}
	b.SetFullAccess(true)
	if host.work.GroupID != "original-plan" {
		t.Fatalf("resume reassigned canonical ownership: %q", host.work.GroupID)
	}
	if active := b.sessions.ctxMgr.ActiveTodoPlanID(); active != "original-plan" {
		t.Fatalf("resume left checklist in another plan: %q", active)
	}
	if _, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{Prompt: "follow-up", Isolation: "shared"}, b.testTaskParent(model)); err != nil {
		t.Fatal(err)
	}
	if host.work.GroupID != "original-plan" {
		t.Fatalf("follow-up detached from resumed plan: %q", host.work.GroupID)
	}
	if got := b.sessions.ctxMgr.Snapshot().TodoPlans["new-run"]; len(got) != 1 || got[0].Content != "unrelated work" {
		t.Fatalf("resume changed unrelated checklist: %+v", got)
	}
	b.sessions.ctxMgr.SelectTodoGroup("new-run")
	host.err = context.Canceled
	if _, err := b.submitBackgroundTask(ctx, spec, b.testTaskParent(model)); err == nil {
		t.Fatal("failed admission accepted")
	}
	if active := b.sessions.ctxMgr.ActiveTodoPlanID(); active != "new-run" {
		t.Fatalf("failed resume switched active plan: %q", active)
	}
	host.err = nil
	ctx = protocol.WithCoordination(ctx, protocol.Coordination{GroupID: "unrelated", Notification: true})
	host.work = protocol.BackgroundWork{}
	if _, err = b.submitBackgroundTask(ctx, spec, b.testTaskParent(model)); err == nil || host.work.ID != "" {
		t.Fatal("notification resumed another demand")
	}
	// A rejected attempt must not backfill the old worker's missing workspace kind.
	if _, err := freshWork.Run(protocol.WithExecutionIdentity(t.Context(), protocol.ExecutionIdentity{AttemptID: "invalid/attempt"}), isolationTestWorker{}); err == nil || !strings.Contains(err.Error(), "invalid session id") {
		t.Fatalf("expected rejection at attempt registration, got %v", err)
	}
	prior, err := session.ReadSubagentMetadata(b.CurrentSessionID(), spec.ResumeID)
	if err != nil || prior.WorkspaceKind != "" || prior.RunCount != 2 {
		t.Fatalf("rejected resume changed saved metadata: kind=%q attempts=%d err=%v", prior.WorkspaceKind, prior.RunCount, err)
	}
	result, err := freshWork.Run(protocol.WithExecutionIdentity(t.Context(), protocol.ExecutionIdentity{AttemptID: "fresh-window"}), isolationTestWorker{})
	if err != nil || !strings.Contains(result.Text, "The draft is ready.") {
		t.Fatalf("reopened worker failed to complete after reopening: %q, %v", result.Text, err)
	}
	info, err := session.ReadSubagentMetadata(b.CurrentSessionID(), spec.ResumeID)
	if err != nil || info.RunCount != 3 {
		t.Fatalf("fresh window did not commit the new worker binding: %+v, %v", info, err)
	}
}

func TestQueuedWorkerKeepsItsWorkspaceAcrossSessionSwitch(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	original := b.EnsureSessionIdentity()
	b.sessions.ctxMgr.Add("user", "original task", "user")
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	model := backgroundTextModel(t)
	host := &isolationCaptureHost{}
	definition, _ := mode.Resolve(mode.SuperAgent)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ctx = protocol.WithBackgroundSubmitter(mode.WithSnapshot(ctx, definition.Snapshot), host)
	submit := func(resume string) {
		t.Helper()
		_, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{ResumeID: resume, Prompt: "Review the draft", Isolation: "shared"}, b.testTaskParent(model))
		if err != nil {
			t.Fatal(err)
		}
	}
	run := func(attempt string) {
		t.Helper()
		result, err := host.work.Run(protocol.WithExecutionIdentity(ctx, protocol.ExecutionIdentity{AttemptID: attempt}), isolationTestWorker{})
		if err != nil || !strings.Contains(result.Text, "The draft is ready.") {
			t.Fatalf("attempt %s: %q %v", attempt, result.Text, err)
		}
	}
	submit("")
	id := host.work.ID
	if _, err := b.NewSession(); err != nil {
		t.Fatal(err)
	}
	run("first")
	if err := b.ResumeSession(original); err != nil {
		t.Fatal(err)
	}
	preserveForegroundOutput(t, b)
	submit(id)
	if _, err := b.NewSession(); err != nil {
		t.Fatal(err)
	}
	run("second")
}

func backgroundTextModel(t *testing.T) config.ModelConfig {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"The draft is ready.\"}}]}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)
	return config.ModelConfig{Provider: "local", Model: "gpt-4o", Protocol: "openai", BaseURL: server.URL, APIKey: "local-test"}
}

func TestBackgroundWorktreeResumesWithCheckoutAuthority(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	b := newPersistTestBot(t)
	b.EnsureSessionIdentity()
	initBackgroundRepo(t)
	model := backgroundTextModel(t)
	definition, _ := mode.Resolve(mode.SuperAgent)
	host := &isolationCaptureHost{}
	ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), host)
	result, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{Isolation: "worktree", Prompt: "Review the draft"}, b.testTaskParent(model))
	if err != nil {
		t.Fatal(err)
	}
	checkout := host.work.Workspace
	extra := t.TempDir()
	if err := permission.NewStore(checkout).RememberWorkspaceRoot(permission.WorkspaceRoot{Path: extra, Access: "read-only"}); err != nil {
		t.Fatal(err)
	}
	if _, err := host.work.Run(protocol.WithExecutionIdentity(ctx, protocol.ExecutionIdentity{AttemptID: "fresh"}), isolationTestWorker{}); err != nil {
		t.Fatal(err)
	}
	host.work.Release()
	req := toolcore.PermissionRequest{Scope: "project", Capabilities: []string{toolcore.CapNetOutbound}}
	if err := permission.NewStore(root).Allow("shell", req); err != nil {
		t.Fatal(err)
	}
	resume := taskbridge.TaskSpec{ResumeID: result.ID, Prompt: "Continue the review"}
	if _, err := b.submitBackgroundTask(ctx, resume, b.testTaskParent(model)); err != nil {
		t.Fatalf("parent-only allow invalidated checkout: %v", err)
	}
	queued := host.work
	defer queued.Release()
	if err := permission.NewStore(checkout).Allow("shell", req); err != nil {
		t.Fatal(err)
	}
	if _, err := queued.Run(protocol.WithExecutionIdentity(ctx, protocol.ExecutionIdentity{AttemptID: "resumed"}), isolationTestWorker{}); err == nil || !strings.Contains(err.Error(), "scope changed") {
		t.Fatalf("queued resume missed checkout authority change: %v", err)
	}
	if _, err := b.submitBackgroundTask(ctx, resume, b.testTaskParent(model)); err == nil || !strings.Contains(err.Error(), "scope changed") {
		t.Fatalf("admission missed checkout authority change: %v", err)
	}
}

func TestBackgroundSnapshotResumesSameAttemptHistoryAfterApprovalUpgrade(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	b.EnsureSessionIdentity()
	initBackgroundRepo(t)
	if err := os.WriteFile("local.txt", []byte("original snapshot"), 0600); err != nil {
		t.Fatal(err)
	}
	model := backgroundTextModel(t)
	host := &isolationCaptureHost{}
	def, _ := mode.Resolve(mode.SuperAgent)
	ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), def.Snapshot), host)
	startTurn := func(id string) context.Context {
		t.Helper()
		scope, err := b.prepareRoleHistory(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return protocol.WithTaskRole(ctx, scope)
	}
	manual := startTurn("first")
	result, err := b.submitBackgroundTask(manual, taskbridge.TaskSpec{Isolation: "snapshot", Prompt: "inspect local edits"}, b.testTaskParent(model))
	if err != nil {
		t.Fatal(err)
	}
	tree := host.work.Workspace
	run := func(ctx context.Context, id string) {
		t.Helper()
		if _, err := host.work.Run(protocol.WithExecutionIdentity(ctx, protocol.ExecutionIdentity{AttemptID: id}), isolationTestWorker{}); err != nil {
			t.Fatal(err)
		}
	}
	run(manual, "first-attempt")
	if err := os.WriteFile("local.txt", []byte("later edit"), 0600); err != nil {
		t.Fatal(err)
	}
	b.SetFullAccess(true)
	full := startTurn("second")
	resume := taskbridge.TaskSpec{ResumeID: result.ID, Prompt: "continue the same review"}
	other := protocol.TaskRoleFromContext(full)
	other.Role.ID = "other"
	if _, err := b.submitBackgroundTask(protocol.WithTaskRole(full, other), resume, b.testTaskParent(model)); err == nil {
		t.Fatal("different role reopened the task after upgrading")
	}
	changed := model
	changed.APIKey = "different-provider-account"
	if _, err := b.submitBackgroundTask(full, resume, b.testTaskParent(changed)); err == nil || !strings.Contains(err.Error(), "scope changed") {
		t.Fatalf("upgrading approval concealed a provider account change: %v", err)
	}
	if _, err := b.submitBackgroundTask(full, resume, b.testTaskParent(model)); err != nil {
		t.Fatal(err)
	}
	if host.work.ID != result.ID || host.work.Workspace != tree {
		t.Fatalf("resume replaced task or workspace: %s %s", host.work.ID, host.work.Workspace)
	}
	run(full, "second-attempt")
	info, err := session.ReadSubagentMetadata(b.CurrentSessionID(), result.ID)
	if err != nil || info.RunCount != 2 || info.CurrentAttemptID != "second-attempt" || info.LatestAttempt.Seq != 2 {
		t.Fatalf("resumed metadata: %+v %v", info, err)
	}
	if got, err := os.ReadFile(filepath.Join(tree, "local.txt")); err != nil || string(got) != "original snapshot" {
		t.Fatalf("snapshot changed: %q %v", got, err)
	}
	b.SetFullAccess(false)
	if _, err := b.submitBackgroundTask(startTurn("third"), resume, b.testTaskParent(model)); err == nil {
		t.Fatal("downgrade reopened upgraded history")
	}
}

func TestBackgroundInspectionResumeInheritsFrozenShell(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	parent := b.EnsureSessionIdentity()
	model := backgroundTextModel(t)
	host := &isolationCaptureHost{}
	definition, _ := mode.Resolve(mode.SuperAgent)
	ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), host)
	spec := taskbridge.TaskSpec{Prompt: "Review the draft", Inspect: true, RequiredTools: []string{"shell"}}
	for _, attempt := range []string{"start", "resume"} {
		if _, err := b.submitBackgroundTask(ctx, spec, b.testTaskParent(model)); err != nil {
			t.Fatal(err)
		}
		if !host.work.ReadOnly {
			t.Fatal("inspection reopened writable")
		}
		if _, err := host.work.Run(protocol.WithExecutionIdentity(ctx, protocol.ExecutionIdentity{AttemptID: attempt}), isolationTestWorker{}); err != nil {
			t.Fatal(err)
		}
		info, err := session.ReadSubagentMetadata(parent, host.work.ID)
		if err != nil || !info.Inspect {
			t.Fatalf("lost inspection scope: %v %+v", err, info)
		}
		spec.ResumeID = host.work.ID
		spec.Inspect = false
	}
}

type budgetTestWorker struct {
	isolationTestWorker
	peer bool
}

func (w *budgetTestWorker) BudgetPeers() int {
	if w.peer {
		return 1
	}
	return 0
}

func TestBackgroundStepYieldTracksPeersWithoutSpendingReserves(t *testing.T) {
	b, _ := modelbudget.New(36)
	ctx := modelbudget.WithBudget(t.Context(), b)
	host := &budgetTestWorker{peer: true}
	if backgroundStepYield(t.Context(), host) != nil {
		t.Fatal("unbudgeted worker acquired a shared limit")
	}
	before := b.Snapshot()
	share := before.WorkRemaining/3 - 1
	yield := backgroundStepYield(ctx, host)
	for i := 0; i < share; i++ {
		if yield(i) {
			t.Fatalf("share shrank at step %d", i)
		}
		if err := modelbudget.Admit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if !yield(share) || !backgroundStepYield(ctx, isolationTestWorker{})(share) {
		t.Fatal("peer or unknown host lost its share")
	}
	host.peer = false
	if !yield(share) {
		t.Fatal("finished sibling increased the attempt limit")
	}
	if err := modelbudget.Admit(ctx); err != nil {
		t.Fatal(err)
	}
	host.peer = true
	if !yield(share + 1) {
		t.Fatal("missed late peer")
	}
	after := b.Snapshot()
	if after.WorkRemaining != before.WorkRemaining-share-1 || after.HandoffRemaining != before.HandoffRemaining || after.CoordinatorRemaining != before.CoordinatorRemaining {
		t.Fatal(after)
	}
}

func TestBackgroundWorkerRespectsBothStepAndSharedLimits(t *testing.T) {
	for _, tc := range []struct {
		name                string
		peer                bool
		maxSteps, wantReads int
	}{
		{"alone", false, 0, 14},
		{"sharing", true, 0, 7},
		{"explicit above share", true, 25, 7},
		{"explicit below share", true, 4, 4},
		{"explicit solo", false, 25, 14},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			for i := 1; i <= 14; i++ {
				if err := os.WriteFile(fmt.Sprintf("%d.txt", i), []byte(fmt.Sprint(i)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			b := newPersistTestBot(t)
			b.EnsureSessionIdentity()
			host := &isolationCaptureHost{}
			definition, _ := mode.Resolve(mode.SuperAgent)
			budget, _ := modelbudget.New(36)
			ctx := modelbudget.WithBudget(t.Context(), budget)
			if err := modelbudget.Admit(ctx); err != nil {
				t.Fatal(err)
			}
			ctx = protocol.WithBackgroundSubmitter(mode.WithSnapshot(ctx, definition.Snapshot), host)
			before := budget.Snapshot()
			var reads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Tools []struct{ Function struct{ Name string } }
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				name, args := "nekocode_submit_result", `{"outcome":"complete","summary":"finished"}`
				for _, tool := range req.Tools {
					if tool.Function.Name == "read" && reads.Load() < 14 {
						name, args = "read", fmt.Sprintf(`{"path":"%d.txt"}`, reads.Add(1))
						break
					}
				}
				if name != "read" && reads.Load() < 14 {
					args = `{"outcome":"continue","summary":"paused","unfinished":["next read"]}`
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"%s-%d\",\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":%q}}]}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n", name, reads.Load(), name, args)
			}))
			defer server.Close()
			model := config.ModelConfig{Model: "fixture", Protocol: "openai", BaseURL: server.URL, APIKey: "fixture"}
			if _, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{Prompt: "read files", MaxSteps: tc.maxSteps, ReadOnly: true, Isolation: "shared", RequiredTools: []string{"read"}}, b.testTaskParent(model)); err != nil {
				t.Fatal(err)
			}
			runCtx := protocol.WithExecutionIdentity(ctx, protocol.ExecutionIdentity{AttemptID: "budget-test"})
			result, err := host.work.Run(runCtx, &budgetTestWorker{peer: tc.peer})
			if err != nil || int(reads.Load()) != tc.wantReads || result.Review == nil || (result.Review.Outcome == "continue") != tc.peer {
				t.Fatalf("reads=%d result=%+v err=%v", reads.Load(), result, err)
			}
			after := budget.Snapshot()
			if before.WorkRemaining-after.WorkRemaining != tc.wantReads+1 || after.CoordinatorRemaining != before.CoordinatorRemaining || after.HandoffRemaining != before.HandoffRemaining {
				t.Fatalf("before=%+v after=%+v", before, after)
			}
		})
	}
}

func TestBackgroundCheckoutPreservesResumeAndCancellation(t *testing.T) {
	root := t.TempDir()
	for _, kind := range []string{"worktree", "snapshot"} {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		spec := taskbridge.TaskSpec{Isolation: kind}
		if _, err := planBackgroundCheckout(ctx, root, kind, "", &spec); err != context.Canceled {
			t.Fatalf("cancelled %s: %v", kind, err)
		}
	}
	// A saved workspace is checked by AcquireExisting and Open, not against today's HEAD.
	saved := taskbridge.TaskSpec{ResumeID: "saved", Isolation: "worktree"}
	plan, err := planBackgroundCheckout(t.Context(), root, "", "", &saved)
	if err != nil || !plan.resume || saved.Isolation != "worktree" {
		t.Fatalf("resume plan=%+v err=%v", plan, err)
	}
	if note, snapshot := automaticWorkspace(t.Context(), root, nil); note != "repository_unavailable" || snapshot {
		t.Fatalf("automatic non-Git selection=%s snapshot=%t", note, snapshot)
	}
}

func TestRoleMCPAutoSelectsSharedWorkspace(t *testing.T) {
	plain := roles.Profile{Name: "coder"}
	if roleRequiresSharedWorkspace(plain) {
		t.Fatal("plain profile should allow isolated workspaces")
	}
	mcpRole := roles.Profile{
		Name:    "debugger",
		Package: &roles.Package{MCP: []roles.MCPRef{{Use: "user/docs"}}},
	}
	if !roleRequiresSharedWorkspace(mcpRole) {
		t.Fatal("MCP profile must require shared workspace")
	}
	root := t.TempDir()
	spec := taskbridge.TaskSpec{}
	roleIsolation := mcpRole.Isolation
	if roleIsolation == "" && roleRequiresSharedWorkspace(mcpRole) {
		roleIsolation = "shared"
	}
	plan, err := planBackgroundCheckout(t.Context(), root, "", roleIsolation, &spec)
	if err != nil || plan.snapshot || spec.Isolation != "shared" {
		t.Fatalf("MCP role with omitted isolation should stay shared: plan=%+v spec=%+v err=%v", plan, spec, err)
	}
}

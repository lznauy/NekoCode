package core

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nekocode/bot/agent/subagent"
	"nekocode/bot/config"
	"nekocode/bot/contextmgr"
	"nekocode/bot/core/internal/delegation"
	toolcore "nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/extension/tool/runtime/permission"
	"nekocode/bot/extension/tool/runtime/taskbridge"
	"nekocode/bot/extension/tool/runtime/workspace"
	"nekocode/bot/session"
	"nekocode/mode"
	"nekocode/protocol"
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

func TestRunningBackgroundWorkerFollowsSessionApprovalChanges(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	b.ensureSessionIdentity()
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
			args = `{"outcome":"complete","summary":"Checked modes","evidence":["tested shell"],"verification":"checked","files":[],"unfinished":[],"risks":[]}`
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call-%d\",\"type\":\"function\",\"function\":{\"name\":%q,\"arguments\":%q}}]}}]}\n\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n", step, name, args)
	}))
	defer server.Close()
	model := config.ModelConfig{Model: "fixture", Protocol: "openai", BaseURL: server.URL, APIKey: "fixture"}
	result, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{Prompt: "check approval changes", Isolation: "shared", RequiredTools: []string{"shell"}}, model, b.Configuration(), nil, b.getAgent())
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
	if _, err := b.submitBackgroundTask(ctx, resume, model, b.Configuration(), nil, b.getAgent()); err == nil || !strings.Contains(err.Error(), "scope changed") {
		t.Fatalf("manual session could reopen history collected with full access: %v", err)
	}
	b.SetFullAccess(true)
	if _, err := b.submitBackgroundTask(ctx, resume, model, b.Configuration(), nil, b.getAgent()); err != nil {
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
	binding := delegation.ExecutionBinding(subagent.RunConfig{Profile: profile}, b.toolbox.Registry, nil, model, compactionModelConfig(&settings, model), &settings)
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

func TestBackgroundAutomaticIsolationAndSavedWorkspace(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	b := newPersistTestBot(t)
	b.ensureSessionIdentity()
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
		r, err := b.submitBackgroundTask(ctx, spec, config.ModelConfig{}, b.Configuration(), nil, b.getAgent())
		if err != nil {
			t.Fatal(err)
		}
		return r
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
	_, resumeErr := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{ResumeID: automatic.ID, Prompt: "continue setup"}, config.ModelConfig{}, b.Configuration(), nil, b.getAgent())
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
	b.ensureSessionIdentity()
	definition, _ := mode.Resolve(mode.SuperAgent)
	for _, spec := range []taskbridge.TaskSpec{
		{Prompt: "verify upstream changes", RequiredTools: []string{"shell"}, After: []string{"upstream"}},
		{Prompt: "inspect shared report", ReadOnly: true, InputRefs: []string{"report-ref"}},
	} {
		host := &isolationCaptureHost{}
		ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), host)
		_, err := b.submitBackgroundTask(ctx, spec, config.ModelConfig{}, b.Configuration(), nil, b.getAgent())
		if err == nil || !strings.Contains(err.Error(), "share reports only") {
			t.Errorf("ambiguous workspace was not rejected clearly: %+v %v", spec, err)
		}
		if host.work.ID != "" {
			t.Error("ambiguous dependency reached admission")
		}
	}
}

func TestBackgroundReportDependenciesAcceptExplicitWorkspace(t *testing.T) {
	b := newPersistTestBot(t)
	b.ensureSessionIdentity()
	definition, _ := mode.Resolve(mode.SuperAgent)
	for _, isolation := range []string{"shared", "worktree"} {
		host := &isolationCaptureHost{}
		ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), host)
		_, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{Prompt: "analyze reports only", After: []string{"upstream"}, Isolation: isolation}, config.ModelConfig{}, b.Configuration(), nil, b.getAgent())
		if err != nil || host.work.Isolation != isolation {
			t.Fatalf("explicit report workspace rejected: %+v %v", host.work, err)
		}
	}
}

func TestBackgroundDispatchContinuesExplicitlyRestoredTodoPlan(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	b.ensureSessionIdentity()
	b.ctxMgr.SelectTodoGroup("saved-plan")
	definition, _ := mode.Resolve(mode.SuperAgent)
	host := &isolationCaptureHost{}
	ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), host)
	_, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{Prompt: "continue work", Isolation: "shared"}, config.ModelConfig{}, b.Configuration(), nil, b.getAgent())
	if err != nil || host.work.GroupID != "saved-plan" {
		t.Fatalf("worker detached from restored plan: %+v %v", host.work, err)
	}
	ctx = protocol.WithCoordination(ctx, protocol.Coordination{GroupID: "notification-plan", Notification: true})
	_, err = b.submitBackgroundTask(ctx, taskbridge.TaskSpec{Prompt: "follow up", Isolation: "shared"}, config.ModelConfig{}, b.Configuration(), nil, b.getAgent())
	if err != nil || host.work.GroupID != "notification-plan" {
		t.Fatalf("notification switched plan scope: %+v %v", host.work, err)
	}
}

func TestBackgroundResumeUsesCanonicalDemandWithoutRetainedRuntimeHistory(t *testing.T) {
	t.Chdir(t.TempDir())
	model := backgroundTextModel(t)
	b := newPersistTestBot(t)
	b.SetFullAccess(true)
	b.ensureSessionIdentity()
	b.ctxMgr.Add("user", "parent session", "user")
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
	if err = child.Begin("builtin/executor", "inspect", nil); err != nil {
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
	b.ctxMgr.SelectTodoGroup("original-plan")
	b.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "original work", Status: "pending"}})
	b.ctxMgr.SelectTodoGroup("new-run")
	b.ctxMgr.SetTodos([]protocol.TodoItem{{Content: "unrelated work", Status: "pending"}})
	host := &isolationCaptureHost{}
	definition, _ := mode.Resolve(mode.SuperAgent)
	ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), host)
	if _, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{ResumeID: "owned-task", Prompt: "continue", ReadOnly: true}, model, b.Configuration(), nil, b.getAgent()); err == nil || !strings.Contains(err.Error(), "scope changed") || host.work.ID != "" {
		t.Fatalf("worker with a reduced tool ceiling was admitted: %v", err)
	}
	spec := taskbridge.TaskSpec{ResumeID: "owned-task", Prompt: "continue"}
	reopened, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.ResumeSession(b.CurrentSessionID()); err != nil {
		t.Fatal(err)
	}
	reopened.SetFullAccess(true)
	resumeReopened := func() error {
		_, err := reopened.submitBackgroundTask(ctx, spec, model, reopened.Configuration(), nil, reopened.getAgent())
		return err
	}
	if err := resumeReopened(); err != nil {
		t.Fatalf("fresh window could not verify original artifact grants: %v", err)
	}
	freshWork := host.work
	if _, err = b.submitBackgroundTask(ctx, spec, model, b.Configuration(), nil, b.getAgent()); err != nil {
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
	if active := b.ctxMgr.ActiveTodoPlanID(); active != "original-plan" {
		t.Fatalf("resume left checklist in another plan: %q", active)
	}
	if _, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{Prompt: "follow-up", Isolation: "shared"}, model, b.Configuration(), nil, b.getAgent()); err != nil {
		t.Fatal(err)
	}
	if host.work.GroupID != "original-plan" {
		t.Fatalf("follow-up detached from resumed plan: %q", host.work.GroupID)
	}
	if got := b.ctxMgr.Snapshot().TodoPlans["new-run"]; len(got) != 1 || got[0].Content != "unrelated work" {
		t.Fatalf("resume changed unrelated checklist: %+v", got)
	}
	b.ctxMgr.SelectTodoGroup("new-run")
	host.err = context.Canceled
	if _, err := b.submitBackgroundTask(ctx, spec, model, b.Configuration(), nil, b.getAgent()); err == nil {
		t.Fatal("failed admission accepted")
	}
	if active := b.ctxMgr.ActiveTodoPlanID(); active != "new-run" {
		t.Fatalf("failed resume switched active plan: %q", active)
	}
	host.err = nil
	ctx = protocol.WithCoordination(ctx, protocol.Coordination{GroupID: "unrelated", Notification: true})
	host.work = protocol.BackgroundWork{}
	if _, err = b.submitBackgroundTask(ctx, spec, model, b.Configuration(), nil, b.getAgent()); err == nil || host.work.ID != "" {
		t.Fatal("notification resumed another demand")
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
	original := b.ensureSessionIdentity()
	b.ctxMgr.Add("user", "original task", "user")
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
		_, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{ResumeID: resume, Prompt: "Review the draft", Isolation: "shared"}, model, b.Configuration(), nil, b.getAgent())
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
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"The draft is ready.\"}}]}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)
	return config.ModelConfig{Provider: "local", Model: "gpt-4o", Protocol: "openai", BaseURL: server.URL, APIKey: "local-test"}
}

func TestBackgroundWorktreeResumesWithCheckoutAuthority(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	b := newPersistTestBot(t)
	b.ensureSessionIdentity()
	for _, args := range [][]string{{"init"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "base"}} {
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s, %v", args, output, err)
		}
	}
	model := backgroundTextModel(t)
	definition, _ := mode.Resolve(mode.SuperAgent)
	host := &isolationCaptureHost{}
	ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), host)
	result, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{Isolation: "worktree", Prompt: "Review the draft"}, model, b.Configuration(), nil, b.getAgent())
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
	if _, err := b.submitBackgroundTask(ctx, resume, model, b.Configuration(), nil, b.getAgent()); err != nil {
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
	if _, err := b.submitBackgroundTask(ctx, resume, model, b.Configuration(), nil, b.getAgent()); err == nil || !strings.Contains(err.Error(), "scope changed") {
		t.Fatalf("admission missed checkout authority change: %v", err)
	}
}

func TestBackgroundSnapshotResumesSameAttemptHistoryAfterApprovalUpgrade(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	b.ensureSessionIdentity()
	for _, args := range [][]string{{"init"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "base"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s: %v", args, out, err)
		}
	}
	if err := os.WriteFile("local.txt", []byte("original snapshot"), 0600); err != nil {
		t.Fatal(err)
	}
	model := backgroundTextModel(t)
	host := &isolationCaptureHost{}
	def, _ := mode.Resolve(mode.SuperAgent)
	ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), def.Snapshot), host)
	startTurn := func(id string) context.Context {
		t.Helper()
		if err := b.prepareRoleHistory(ctx, id); err != nil {
			t.Fatal(err)
		}
		return protocol.WithTaskRole(ctx, b.TaskRoleScope())
	}
	manual := startTurn("first")
	result, err := b.submitBackgroundTask(manual, taskbridge.TaskSpec{Isolation: "snapshot", Prompt: "inspect local edits"}, model, b.Configuration(), nil, b.getAgent())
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
	if _, err := b.submitBackgroundTask(protocol.WithTaskRole(full, other), resume, model, b.Configuration(), nil, b.getAgent()); err == nil {
		t.Fatal("different role reopened the task after upgrading")
	}
	changed := model
	changed.APIKey = "different-provider-account"
	if _, err := b.submitBackgroundTask(full, resume, changed, b.Configuration(), nil, b.getAgent()); err == nil || !strings.Contains(err.Error(), "scope changed") {
		t.Fatalf("upgrading approval concealed a provider account change: %v", err)
	}
	if _, err := b.submitBackgroundTask(full, resume, model, b.Configuration(), nil, b.getAgent()); err != nil {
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
	if _, err := b.submitBackgroundTask(startTurn("third"), resume, model, b.Configuration(), nil, b.getAgent()); err == nil {
		t.Fatal("downgrade reopened upgraded history")
	}
}

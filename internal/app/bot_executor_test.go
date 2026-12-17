package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/mode"
	"nekocode/internal/config"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/session"
	"nekocode/tools/task"
	"nekocode/tools/taskbridge"
)

func (b *Bot) testTaskParent(model config.ModelConfig) *taskParent {
	settings := b.Configuration()
	return b.taskParent(model, &settings, nil, b.getAgent())
}

func TestStandardCannotCreateOrResumeExecutor(t *testing.T) {
	b := newPersistTestBot(t)
	task, err := b.toolbox.Registry.Get("task")
	if err != nil {
		t.Fatal(err)
	}
	standard, _ := mode.Resolve(mode.Standard)
	ctx := mode.WithSnapshot(t.Context(), standard.Snapshot)
	if _, err := task.Execute(ctx, map[string]any{"profile": "executor", "prompt": "implement"}); err == nil || !strings.Contains(err.Error(), "coordinator") {
		t.Fatalf("standard created executor: %v", err)
	}
	parent := b.CurrentSessionID()
	child, err := session.OpenSubagent(parent, "executor-task", b.cwd, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.SetToolCeiling([]string{"read"}); err != nil {
		t.Fatal(err)
	}
	if err := child.Begin("builtin/executor", "read", nil); err != nil {
		t.Fatal(err)
	}
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", "done"); err != nil {
		t.Fatal(err)
	}
	testutil.Cleanup(t, child.Close)
	if _, err := task.Execute(ctx, map[string]any{"resume_id": "executor-task", "prompt": "continue"}); err == nil || !strings.Contains(err.Error(), "coordinator") {
		t.Fatalf("standard resumed executor: %v", err)
	}
	saved, err := session.ReadSubagentMetadata(parent, "executor-task")
	if err != nil || saved.RunCount != 1 {
		t.Fatalf("rejected resume changed saved task: %+v %v", saved, err)
	}
}

type executorOnlySubmitHost struct{}

func (executorOnlySubmitHost) SubmitBackground(context.Context, protocol.BackgroundWork) (protocol.BackgroundReceipt, error) {
	panic("legacy profile reached submission")
}
func (executorOnlySubmitHost) CancelBackground(context.Context, string) error { return nil }
func TestSuperAgentRejectsLegacyProfileAtAssemblyBoundary(t *testing.T) {
	b := newPersistTestBot(t)
	definition, _ := mode.Resolve(mode.SuperAgent)
	ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), executorOnlySubmitHost{})
	for _, profile := range []string{"explore", "coder", "plugin/custom"} {
		if _, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{Profile: profile}, b.taskParent(config.ModelConfig{}, &config.Config{}, nil, nil)); err == nil {
			t.Fatalf("assembly accepted %s", profile)
		}
	}
	child, err := session.OpenSubagent(b.CurrentSessionID(), "legacy-task", b.cwd, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Begin("explore", "inspect", nil); err != nil {
		t.Fatal(err)
	}
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", "done"); err != nil {
		t.Fatal(err)
	}
	testutil.Cleanup(t, child.Close)
	if _, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{ResumeID: "legacy-task"}, b.taskParent(config.ModelConfig{}, &config.Config{}, nil, nil)); err == nil || !strings.Contains(err.Error(), "legacy") {
		t.Fatalf("legacy resume accepted: %v", err)
	}
	saved, err := session.ReadSubagentMetadata(b.CurrentSessionID(), "legacy-task")
	if err != nil || saved.RunCount != 1 {
		t.Fatalf("rejection changed legacy task: %+v %v", saved, err)
	}
}

type capabilityPreflightHost struct{ submitted int }

func (h *capabilityPreflightHost) SubmitBackground(_ context.Context, w protocol.BackgroundWork) (protocol.BackgroundReceipt, error) {
	h.submitted++
	if w.Release != nil {
		w.Release()
	}
	return protocol.BackgroundReceipt{ID: w.ID}, nil
}
func (*capabilityPreflightHost) CancelBackground(context.Context, string) error { return nil }
func TestExecutorRejectsUnavailableRequiredToolsBeforeAdmission(t *testing.T) {
	b := newPersistTestBot(t)
	definition, _ := mode.Resolve(mode.SuperAgent)
	host := &capabilityPreflightHost{}
	ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), host)
	for _, spec := range []taskbridge.TaskSpec{
		{Prompt: "review", ReadOnly: true, RequiredTools: []string{"shell"}},
		{Prompt: "review", RequiredTools: []string{"missing_tool"}},
	} {
		if _, err := b.submitBackgroundTask(ctx, spec, b.testTaskParent(config.ModelConfig{})); err == nil {
			t.Errorf("admitted impossible task: %+v", spec)
		}
	}
	if host.submitted != 0 {
		t.Fatalf("started %d tasks before checking capabilities", host.submitted)
	}
}

func TestExecutorGeneralReviewHasShellAndResumeCannotExpandCeiling(t *testing.T) {
	b := newPersistTestBot(t)
	b.EnsureSessionIdentity()
	definition, _ := mode.Resolve(mode.SuperAgent)
	host := &capabilityPreflightHost{}
	ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), host)
	if _, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{Prompt: "review without modifying files", RequiredTools: []string{"shell"}}, b.testTaskParent(config.ModelConfig{})); err != nil {
		t.Fatalf("normal review lost shell: %v", err)
	}
	if host.submitted != 1 {
		t.Fatal("general review was not admitted")
	}
	child, err := session.OpenSubagent(b.CurrentSessionID(), "narrow-task", b.cwd, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.SetToolCeiling([]string{"read"}); err != nil {
		testutil.Cleanup(t, child.Close)
		t.Fatal(err)
	}
	if err := child.Begin("builtin/executor", "read files", nil); err != nil {
		testutil.Cleanup(t, child.Close)
		t.Fatal(err)
	}
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", "read result"); err != nil {
		testutil.Cleanup(t, child.Close)
		t.Fatal(err)
	}
	testutil.Cleanup(t, child.Close)
	b.SetFullAccess(true)
	if _, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{ResumeID: "narrow-task", Prompt: "run git", RequiredTools: []string{"shell"}}, b.testTaskParent(config.ModelConfig{})); err == nil {
		t.Fatal("FULL silently expanded saved capability ceiling")
	}
	if host.submitted != 1 {
		t.Fatal("incapable resumed task was admitted")
	}
}

func TestMissingResumeThenFreshSubmission(t *testing.T) {
	b := newPersistTestBot(t)
	b.EnsureSessionIdentity()
	definition, _ := mode.Resolve(mode.SuperAgent)
	host := &capabilityPreflightHost{}
	ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), host)
	tool := task.NewSubmitTool()
	tool.Wire(func(ctx context.Context, spec taskbridge.TaskSpec) (*taskbridge.TaskResult, error) {
		return b.submitBackgroundTask(ctx, spec, b.testTaskParent(config.ModelConfig{}))
	})
	args := map[string]any{"prompt": "inspect git changes", "title": "changes", "resume_id": "20261212T162658-165683138-a5628f29"}
	_, err := tool.Execute(ctx, args)
	var invalid *taskbridge.InvalidSubmission
	if !errors.As(err, &invalid) || !strings.Contains(err.Error(), "task_list") || strings.Contains(err.Error(), "session.json") || host.submitted != 0 {
		t.Fatalf("resume: %v submissions=%d", err, host.submitted)
	}
	delete(args, "resume_id")
	if _, err := tool.Execute(ctx, args); err != nil || host.submitted != 1 {
		t.Fatalf("fresh: %v submissions=%d", err, host.submitted)
	}
}

func TestBackgroundSubmissionPanicReleasesProject(t *testing.T) {
	b := newPersistTestBot(t)
	b.EnsureSessionIdentity()
	definition, _ := mode.Resolve(mode.SuperAgent)
	ctx := protocol.WithBackgroundSubmitter(mode.WithSnapshot(t.Context(), definition.Snapshot), executorOnlySubmitHost{})
	defer func() {
		if got := recover(); got != "legacy profile reached submission" {
			t.Fatalf("submit panic=%v", got)
		}
		if leases := b.reload.leases.Load(); leases != 0 {
			t.Fatalf("rejected submission retained %d project leases", leases)
		}
	}()
	_, err := b.submitBackgroundTask(ctx, taskbridge.TaskSpec{Prompt: "inspect the project"}, b.testTaskParent(config.ModelConfig{}))
	t.Fatalf("expected panic from host, err=%v", err)
}

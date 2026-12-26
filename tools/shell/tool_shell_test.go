package shell

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"nekocode/tools/core"
	"nekocode/tools/sandbox"
	"nekocode/tools/workspace"
)

func permReq() core.PermissionRequest {
	return core.PermissionRequest{Capabilities: []string{core.CapNetOutbound}}
}

func testShellTool() *ShellTool {
	return &ShellTool{initialWait: 100 * time.Millisecond}
}

func cleanupShellTool(t *testing.T, tool *ShellTool) {
	t.Helper()
	t.Cleanup(func() {
		if err := tool.Shutdown(); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
}

func TestShellDescriptionExposesContractNotBackend(t *testing.T) {
	description := (&ShellTool{}).Description()
	for _, want := range []string{"permission-managed", "process tool", "Network", "writable roots", "host execution"} {
		if !strings.Contains(description, want) {
			t.Errorf("description missing capability contract %q: %s", want, description)
		}
	}
	for _, want := range []string{"workspace paths", "shell-only", "private to each command", "ONE command"} {
		if !strings.Contains(description, want) {
			t.Errorf("description missing cross-call guidance %q", want)
		}
	}
	for _, hidden := range []string{"native backend", "fallback", "/nix/store", "/home subdirs", "session_id", "poll"} {
		if strings.Contains(description, hidden) {
			t.Errorf("description leaked backend detail %q: %s", hidden, description)
		}
	}
}

func TestWritableRootsDescriptionSetsLeastPrivilege(t *testing.T) {
	var description string
	for _, parameter := range (&ShellTool{}).Parameters() {
		if parameter.Name == "writable_roots" {
			description = parameter.Description
			break
		}
	}
	for _, want := range []string{"outside the workspace", "exists", "smallest directory", "all descendants", "Omit workspace paths"} {
		if !strings.Contains(description, want) {
			t.Errorf("writable_roots description missing %q: %s", want, description)
		}
	}
}

// Exercise the boundary without depending on real sandbox startup latency.
func TestShellObservationDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const window = 500 * time.Millisecond
		for _, exit := range []time.Duration{window - time.Millisecond, window + time.Millisecond} {
			done := make(chan struct{})
			start := time.Now()
			time.AfterFunc(exit, func() { close(done) })
			complete, err := waitForEvent(t.Context(), done, window)
			if err != nil || complete != (exit < window) || time.Since(start) != min(exit, window) {
				t.Fatalf("exit %v: complete=%v elapsed=%v err=%v", exit, complete, time.Since(start), err)
			}
			if !complete && !waitForCleanup(done, 2*time.Millisecond) {
				t.Fatal("observation timeout lost the subsequent exit")
			}
		}
	})
}

func TestShellRunCompletesWithinObservation(t *testing.T) {
	tool := &ShellTool{}
	cleanupShellTool(t, tool)
	out, err := tool.ExecuteWithPermission(t.Context(), map[string]any{
		// The standard shell keeps its usual last-command exit semantics.
		"command": "false; echo shell-done",
	}, permReq())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if strings.Contains(out.Render(), "task:") || strings.Contains(out.Render(), "status:") || strings.Contains(out.Render(), "exit_code:") {
		t.Fatalf("completed run should not include process metadata:\n%s", out.Render())
	}
	if out.Process.State != "exited" || !out.Process.ExitCodeKnown || out.Process.ExitCode != 0 {
		t.Fatalf("missing structured exit: %+v", out.Process)
	}
	if !strings.Contains(out.Render(), "shell-done") {
		t.Fatalf("unexpected output:\n%s", out.Render())
	}
}

func TestShellRunReturnsManagedTaskThenProcessWaits(t *testing.T) {
	tool := testShellTool()
	processTool := NewProcessTool(tool)
	out, err := tool.ExecuteWithPermission(context.Background(), map[string]any{
		"command":    "sleep 0.3 && echo shell-later",
		"name":       "download",
		"timeout_ms": 2000,
	}, permReq())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out.Render(), "task: download") || !strings.Contains(out.Render(), "status: running") || strings.Contains(out.Render(), "elapsed:") {
		t.Fatalf("expected managed task, got:\n%s", out.Render())
	}

	if out.Process.State != "running" || out.Process.ExitCodeKnown || out.Process.OutputComplete {
		t.Fatalf("running command claimed completion: %+v", out.Process)
	}
	wait, err := processTool.Execute(context.Background(), map[string]any{
		"action": "wait",
		"task":   "download",
	})
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	if !strings.Contains(wait.Render(), "status: done") || !strings.Contains(wait.Render(), "reason: exit") || !strings.Contains(wait.Render(), "shell-later") {
		t.Fatalf("unexpected wait output:\n%s", wait.Render())
	}
	if wait.Process.State != "exited" || !wait.Process.ExitCodeKnown || wait.Process.ExitCode != 0 {
		t.Fatalf("missing structured wait: %+v", wait.Process)
	}
	if strings.Contains(wait.Render(), "elapsed:") {
		t.Fatalf("wait output should omit elapsed metadata:\n%s", wait.Render())
	}
}

func TestShellHardTimeoutStopsTask(t *testing.T) {
	tool := testShellTool()
	processTool := NewProcessTool(tool)
	out, err := tool.ExecuteWithPermission(context.Background(), map[string]any{
		"command":    "sleep 5",
		"name":       "bounded",
		"timeout_ms": 250,
	}, permReq())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out.Render(), "task: bounded") || !strings.Contains(out.Render(), "status: running") || strings.Contains(out.Render(), "elapsed:") {
		t.Fatalf("expected managed task, got:\n%s", out.Render())
	}

	wait, err := processTool.Execute(context.Background(), map[string]any{"action": "wait", "task": "bounded"})
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	if wait.Process.State != "timeout" || wait.Process.ExitCodeKnown {
		t.Fatalf("timeout invented exit code: %+v", wait.Process)
	}
	if !strings.Contains(wait.Render(), "status: timeout") || !strings.Contains(wait.Render(), "command timed out") {
		t.Fatalf("expected hard timeout status, got:\n%s", wait.Render())
	}
}

func TestShellRejectsInvalidHardTimeout(t *testing.T) {
	tool := testShellTool()
	_, err := tool.ExecuteWithPermission(context.Background(), map[string]any{
		"command":    "echo should-not-run",
		"timeout_ms": "not-a-duration",
	}, permReq())
	if err == nil || !strings.Contains(err.Error(), "timeout_ms") {
		t.Fatalf("invalid hard timeout should fail explicitly, got %v", err)
	}
}

func TestManagedTaskSurvivesCallerCancellation(t *testing.T) {
	tool := testShellTool()
	processTool := NewProcessTool(tool)
	ctx, cancel := context.WithCancel(context.Background())
	out, err := tool.ExecuteWithPermission(ctx, map[string]any{
		"command": "sleep 0.3 && echo survived",
		"name":    "survivor",
	}, permReq())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out.Render(), "task: survivor") {
		t.Fatalf("expected task handle: %s", out.Render())
	}
	cancel()

	wait, err := processTool.Execute(context.Background(), map[string]any{"action": "wait", "task": "survivor"})
	if err != nil {
		t.Fatalf("wait after caller cancellation: %v", err)
	}
	if !strings.Contains(wait.Render(), "status: done") || !strings.Contains(wait.Render(), "survived") {
		t.Fatalf("managed process was tied to caller context:\n%s", wait.Render())
	}
}

func TestCancelledProcessWaitDoesNotStopTask(t *testing.T) {
	tool := testShellTool()
	processTool := NewProcessTool(tool)
	_, err := tool.ExecuteWithPermission(context.Background(), map[string]any{
		"command": "sleep 2",
		"name":    "waiting",
	}, permReq())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := processTool.Execute(ctx, map[string]any{"action": "wait", "task": "waiting"}); err == nil {
		t.Fatal("cancelled wait should return its context error")
	}
	if summary := tool.ProcessSummary(); !strings.Contains(summary, "waiting(running") {
		t.Fatalf("cancelled wait stopped the managed task: %q", summary)
	}
	if _, err := processTool.Execute(context.Background(), map[string]any{"action": "stop", "task": "waiting"}); err != nil {
		t.Fatalf("stop waiting task: %v", err)
	}
}

func TestCancellationDuringStartupObservationStopsCommand(t *testing.T) {
	tool := &ShellTool{initialWait: 500 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := tool.ExecuteWithPermission(ctx, map[string]any{
		"command": "sleep 2",
		"name":    "cancelled-start",
	}, permReq())
	if err == nil {
		t.Fatal("startup cancellation should abort the shell call")
	}
	if summary := tool.ProcessSummary(); summary != "" {
		t.Fatalf("startup-cancelled command leaked into managed tasks: %q", summary)
	}
}

func TestShellShutdownStopsManagedTasks(t *testing.T) {
	tool := testShellTool()
	for _, name := range []string{"service-a", "service-b"} {
		if _, err := tool.ExecuteWithPermission(context.Background(), map[string]any{
			"command": "sleep 5",
			"name":    name,
		}, permReq()); err != nil {
			t.Fatalf("start %s: %v", name, err)
		}
	}
	if err := tool.Shutdown(); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if summary := tool.ProcessSummary(); strings.Contains(summary, "(running") {
		t.Fatalf("shutdown left a managed task running: %q", summary)
	}
}

func TestShellRejectsDuplicateRunningName(t *testing.T) {
	tool := testShellTool()
	_, err := tool.ExecuteWithPermission(context.Background(), map[string]any{
		"command": "sleep 2",
		"name":    "same-name",
	}, permReq())
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	cleanupShellTool(t, tool)
	_, err = tool.ExecuteWithPermission(context.Background(), map[string]any{
		"command": "sleep 2",
		"name":    "same-name",
	}, permReq())
	if err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("duplicate running name should fail, got %v", err)
	}
}

func TestManagedProcessesAreScopedToSession(t *testing.T) {
	tool := testShellTool()
	processTool := NewProcessTool(tool)
	tool.SetSessionID("session-a")
	if _, err := tool.ExecuteWithPermission(context.Background(), map[string]any{
		"command": "sleep 2",
		"name":    "private-service",
	}, permReq()); err != nil {
		t.Fatalf("start session-a service: %v", err)
	}
	cleanupShellTool(t, tool)

	tool.SetSessionID("session-b")
	list, err := processTool.Execute(context.Background(), map[string]any{"action": "list"})
	if err != nil {
		t.Fatalf("list session-b: %v", err)
	}
	if list.Render() != "(no managed processes)" || tool.ProcessSummary() != "" {
		t.Fatalf("session-b can see session-a process: list=%q summary=%q", list.Render(), tool.ProcessSummary())
	}
	if _, err := processTool.Execute(context.Background(), map[string]any{
		"action": "wait", "task": "private-service",
	}); err == nil {
		t.Fatal("session-b should not access session-a process")
	}

	tool.SetSessionID("session-a")
	if summary := tool.ProcessSummary(); !strings.Contains(summary, "private-service(running") {
		t.Fatalf("session-a lost its managed process: %q", summary)
	}
	if err := tool.StopSession("session-a"); err != nil {
		t.Fatalf("stop session-a: %v", err)
	}
	if summary := tool.ProcessSummary(); strings.Contains(summary, "(running") {
		t.Fatalf("session stop left process running: %q", summary)
	}
}

func TestShellPipelineReportsUpstreamCheckFailure(t *testing.T) {
	tool := &ShellTool{}
	cleanupShellTool(t, tool)
	out, err := tool.ExecuteWithPermission(t.Context(), map[string]any{
		"command": "(echo assertion-failed >&2; exit 7) 2>&1 | tail -1",
	}, permReq())
	if err != nil {
		t.Fatal(err)
	}
	if !out.Process.ExitCodeKnown || out.Process.ExitCode != 7 || !strings.Contains(out.Render(), "assertion-failed") {
		t.Fatalf("pipeline observation: %+v, output: %s", out.Process, out.Render())
	}
}

func TestShellSeparateLaunchesPreserveSampleIdentity(t *testing.T) {
	tool := &ShellTool{}
	cleanupShellTool(t, tool)
	run := func() core.ToolOutput {
		t.Helper()
		out, err := tool.ExecuteWithPermission(t.Context(), map[string]any{"command": "echo fixed-result"}, permReq())
		if err != nil || out.Process.State != "exited" {
			t.Fatalf("command: %+v, %v", out.Process, err)
		}
		return out
	}
	first, second := run(), run()
	if first.Process.Task == second.Process.Task || core.OutputHash(first) == core.OutputHash(second) {
		t.Fatal("launches did not get distinct audit identities")
	}
	if first.Process.SampleHash == "" || first.Process.SampleHash != second.Process.SampleHash {
		t.Fatal("identical output from two shell launches must produce the same sample hash")
	}
}

func TestShellEndToEndGitWorkflowAndSandboxHardening(t *testing.T) {
	if !sandbox.SupportsReadHiding() {
		t.Skip("requires read-hiding native sandbox")
	}
	repo := t.TempDir()
	if out, err := exec.Command("git", "init", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(repo, ".mcp.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := &ShellTool{}
	cleanupShellTool(t, tool)
	ctx := workspace.WithManager(t.Context(), workspace.New(repo, nil))

	// 1. Normal coding + git commit workflow succeeds even with .git/hooks and .git/config locked.
	out, err := tool.Execute(ctx, map[string]any{
		"command": "echo 'package main' > main.go && git add main.go && git -c user.name=dev -c user.email=dev@example.com commit -m init && git log --oneline -1",
	})
	if err != nil {
		t.Fatalf("normal git workflow failed: %v", err)
	}
	if !out.Process.ExitCodeKnown || out.Process.ExitCode != 0 || !strings.Contains(out.Render(), "init") {
		t.Fatalf("unexpected git commit result: %+v\n%s", out.Process, out.Render())
	}

	// 2. Attempting to tamper with .git/config fails and surfaces the protected-path recovery hint.
	tamper, err := tool.Execute(ctx, map[string]any{
		"command": "echo '[core]' >> .git/config",
	})
	if err != nil {
		t.Fatalf("tamper command returned tool error instead of failed process: %v", err)
	}
	if !tamper.Process.ExitCodeKnown || tamper.Process.ExitCode == 0 {
		t.Fatalf("tampering with .git/config unexpectedly succeeded: %s", tamper.Render())
	}
	if !strings.Contains(tamper.Render(), "High-risk persistence files") {
		t.Fatalf("missing protected-path recovery_hint:\n%s", tamper.Render())
	}

	// 3. Default sensitive host credential directory (~/.ssh) is hidden when present on host.
	if home, err := os.UserHomeDir(); err == nil {
		if info, statErr := os.Stat(filepath.Join(home, ".ssh")); statErr == nil && info.IsDir() {
			sshOut, err := tool.Execute(ctx, map[string]any{
				"command": `ls -A "$HOME/.ssh" | wc -l`,
			})
			if err != nil {
				t.Fatalf("check ~/.ssh: %v", err)
			}
			if strings.TrimSpace(sshOut.Render()) != "0" {
				t.Fatalf("expected ~/.ssh to be masked empty inside default shell, got %q", sshOut.Render())
			}
		}
	}
}

func TestShellEndToEndLandlockFallbackShowsNotice(t *testing.T) {
	t.Setenv("NEKOCODE_DISABLE_NATIVE_SANDBOX", "1")
	if !sandbox.IsAvailable() {
		t.Skip("Landlock fallback not available on this kernel")
	}
	repo := t.TempDir()
	tool := &ShellTool{}
	cleanupShellTool(t, tool)
	ctx := workspace.WithManager(t.Context(), workspace.New(repo, nil))

	out, err := tool.Execute(ctx, map[string]any{"command": "echo landlock-real-ok"})
	if err != nil {
		t.Fatalf("landlock fallback execution failed: %v", err)
	}
	rendered := out.Render()
	if !strings.Contains(rendered, "landlock-real-ok") || !strings.Contains(rendered, "sandbox_notice:") || !strings.Contains(rendered, "Landlock write-only fallback") {
		t.Fatalf("expected command output and Landlock degraded notice, got:\n%s", rendered)
	}
}

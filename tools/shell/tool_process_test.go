package shell

import (
	"context"
	"strings"
	"testing"
	"time"

	"nekocode/tools/sandbox"
)

func TestSandboxFailureRecoveryForShellAndManagedProcesses(t *testing.T) {
	for _, managed := range []bool{false, true} {
		for _, output := range []string{
			"mkdir: Read-only file system", "npm ERR! EACCES: permission denied",
			"curl: (6) Could not resolve host: example.com", "connect: Network is unreachable", "getaddrinfo ENOTFOUND api.example",
		} {
			result := processResult{info: processInfo{status: "failed", exitCode: 1, managed: managed, name: "build"}, output: output}
			text := processToolOutput(result).Text
			for _, want := range []string{"status: failed", "exit_code: 1", output, "recovery_hint:", "retry shell", "runtime obtain approval", "partial side effects", "explicit denials", "domain restrictions"} {
				if !strings.Contains(text, want) {
					t.Errorf("managed=%v output=%q: missing %q in %s", managed, output, want, text)
				}
			}
		}
	}
	for _, result := range []processResult{
		{info: processInfo{status: "done"}, output: "test checks permission denied"},
		{info: processInfo{status: "running"}, output: "permission denied"},
		{info: processInfo{status: "failed", exitCode: 1}, output: "syntax error near unexpected token"},
		{info: processInfo{status: "failed", exitCode: 1}, output: "assertion failed"},
		{info: processInfo{status: "failed", exitCode: 1}, output: "FileNotFoundError: [Errno 2] No such file or directory: 'archive/recovered.json'"},
	} {
		if text := processToolOutput(result).Text; strings.Contains(text, "recovery_hint:") {
			t.Errorf("unexpected escalation hint: %s", text)
		}
	}
}

func TestManagedWorktreeReadOnlyHint(t *testing.T) {
	for _, result := range []processResult{
		{info: processInfo{status: "failed", exitCode: 1, command: "git worktree remove /home/u/.nekocode/worktrees/s/t/tree"}, output: "error: Read-only file system"},
		{info: processInfo{status: "failed", exitCode: 1, command: "rm -rf foo"}, output: "rm: cannot remove '/home/u/.nekocode/worktrees/s/t/tree': Read-only file system"},
	} {
		text := processToolOutput(result).Text
		for _, want := range []string{"worktree_remove", "/worktree remove <id> --discard", "Do not remove them with shell commands"} {
			if !strings.Contains(text, want) {
				t.Errorf("missing %q in %s", want, text)
			}
		}
		if strings.Contains(text, "retry shell with the minimal required") {
			t.Errorf("unexpected escalation hint: %s", text)
		}
	}
	indexErr := processResult{
		info:   processInfo{status: "failed", exitCode: 128, command: "git checkout -- main.go"},
		output: "fatal: Unable to create '/home/u/.nekocode/worktrees/s/t/.git/worktrees/tree/index.lock': Read-only file system",
	}
	text := processToolOutput(indexErr).Text
	for _, want := range []string{"index.lock", "git show HEAD:<path> > <path>", "Do not request writable_roots/host"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in %s", want, text)
		}
	}
	if strings.Contains(text, "retry shell with the minimal required") {
		t.Errorf("unexpected escalation hint: %s", text)
	}
	for _, protectedOut := range []string{
		"bash: .git/hooks/pre-commit: Read-only file system",
		"error: could not lock config file .git/config: Read-only file system",
		"bash: .mcp.json: Read-only file system",
		"bash: .vscode: Operation not permitted",
	} {
		protectedRes := processResult{
			info:   processInfo{status: "failed", exitCode: 1, command: "echo x > .git/config"},
			output: protectedOut,
		}
		protectedText := processToolOutput(protectedRes).Text
		for _, want := range []string{"High-risk persistence files", "locked read-only", "Do not request writable_roots"} {
			if !strings.Contains(protectedText, want) {
				t.Errorf("output=%q missing %q in %s", protectedOut, want, protectedText)
			}
		}
	}
	macProtectedRes := processResult{
		info: processInfo{
			status:   "failed",
			exitCode: 1,
			sandboxViolations: []string{
				"deny(1) file-write-create /repo/.git/hooks/evil",
			},
		},
		output: "command failed silently",
	}
	macProtectedText := processToolOutput(macProtectedRes).Text
	if !strings.Contains(macProtectedText, "High-risk persistence files") || !strings.Contains(macProtectedText, "sandbox_violations: deny(1) file-write-create /repo/.git/hooks/evil") {
		t.Errorf("macOS protected-path violation missing dedicated hint: %s", macProtectedText)
	}
	egressRes := processResult{
		info: processInfo{
			status:         "failed",
			exitCode:       22,
			degradedReason: "Linux native namespaces unavailable; running in Landlock write-only fallback (network, /tmp, and PID are not isolated)",
			egressDenials: []sandbox.EgressDenial{
				{Target: "api.github.com:443", Reason: "egress denied for api.github.com:443: domain not authorized"},
			},
			sandboxViolations: []string{
				"deny(1) network-outbound 93.184.216.34:443",
			},
		},
		output: "command failed silently",
	}
	egressText := processToolOutput(egressRes).Text
	for _, want := range []string{
		"sandbox_notice: Linux native namespaces unavailable",
		"sandbox_egress_denied: egress denied for api.github.com:443: domain not authorized",
		"sandbox_violations: deny(1) network-outbound 93.184.216.34:443",
		"recovery_hint: This failure may be caused by sandbox restrictions.",
	} {
		if !strings.Contains(egressText, want) {
			t.Errorf("missing %q in %s", want, egressText)
		}
	}
	for _, status := range []string{"failed", "timeout"} {
		pnpmErr := processResult{
			info:   processInfo{status: status, exitCode: 124, command: "pnpm run lint"},
			output: "Verifying lockfile against supply-chain policies ...",
		}
		pnpmText := processToolOutput(pnpmErr).Text
		for _, want := range []string{"pnpm_config_verify_deps_before_run=false", "--frozen-store --offline --frozen-lockfile", ".pnpm-store"} {
			if !strings.Contains(pnpmText, want) {
				t.Errorf("status=%s missing %q in %s", status, want, pnpmText)
			}
		}
	}
}

func TestProcessWaitTimeoutLeavesTaskRunning(t *testing.T) {
	tool := testShellTool()
	processTool := NewProcessTool(tool)
	processTool.waitTimeout = 30 * time.Millisecond
	_, err := tool.ExecuteWithPermission(context.Background(), map[string]any{
		"command": "sleep 2",
		"name":    "slow",
	}, permReq())
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	wait, err := processTool.Execute(context.Background(), map[string]any{"action": "wait", "task": "slow"})
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	if !strings.Contains(wait.Render(), "status: running") || !strings.Contains(wait.Render(), "reason: wait_timeout") {
		t.Fatalf("soft wait boundary must leave task running:\n%s", wait.Render())
	}
	if _, err := processTool.Execute(context.Background(), map[string]any{"action": "stop", "task": "slow"}); err != nil {
		t.Fatalf("stop after wait timeout: %v", err)
	}
}

func TestProcessWatchReturnsOnNewOutput(t *testing.T) {
	tool := testShellTool()
	processTool := NewProcessTool(tool)
	_, err := tool.ExecuteWithPermission(context.Background(), map[string]any{
		"command": "sleep 0.25; printf event-ready; sleep 0.2",
		"name":    "listener",
	}, permReq())
	if err != nil {
		t.Fatalf("run: %v", err)
	}

	watch, err := processTool.Execute(context.Background(), map[string]any{
		"action": "watch", "task": "listener", "event": "output",
	})
	if err != nil {
		t.Fatalf("watch: %v", err)
	}
	if !strings.Contains(watch.Render(), "reason: output") || !strings.Contains(watch.Render(), "event-ready") {
		t.Fatalf("watch did not resume on output:\n%s", watch.Render())
	}
	if _, err := processTool.Execute(context.Background(), map[string]any{"action": "stop", "task": "listener"}); err != nil {
		t.Fatalf("stop listener: %v", err)
	}
}

func TestProcessListAndRuntimeSummary(t *testing.T) {
	tool := testShellTool()
	processTool := NewProcessTool(tool)
	_, err := tool.ExecuteWithPermission(context.Background(), map[string]any{
		"command": "sleep 2",
		"name":    "web",
	}, permReq())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	cleanupShellTool(t, tool)

	list, err := processTool.Execute(context.Background(), map[string]any{"action": "list"})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if !strings.Contains(list.Render(), "web") || !strings.Contains(list.Render(), "running") {
		t.Fatalf("unexpected process list:\n%s", list.Render())
	}
	summary := tool.ProcessSummary()
	if !strings.Contains(summary, "web(running") || strings.Contains(summary, "sleep 2") || strings.Contains(summary, "elapsed=") {
		t.Fatalf("unexpected runtime summary: %q", summary)
	}
}

func TestProcessObservationHonorsEarlierCallerCancellation(t *testing.T) {
	for _, event := range []string{"exit", "output"} {
		t.Run(event, func(t *testing.T) {
			tool := testShellTool()
			cleanupShellTool(t, tool)
			process := NewProcessTool(tool)
			if process.waitDuration() != defaultProcessObservationWait {
				t.Fatal("default process observation budget changed")
			}
			_, err := tool.ExecuteWithPermission(t.Context(), map[string]any{"command": "sleep 5", "name": "quiet"}, permReq())
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
			defer cancel()
			_, err = process.Execute(ctx, map[string]any{"action": "watch", "task": "quiet", "event": event})
			if err != context.DeadlineExceeded {
				t.Fatalf("wait returned a synthetic result instead of awaiting cancellation: %v", err)
			}
			task, err := tool.registryOnce().task(tool.CurrentSessionID(), "quiet")
			if err != nil || !task.isRunning() {
				t.Fatal("cancelled observation killed the process")
			}
		})
	}
}

func TestBoundedProcessWaitReturnsAtEarlierRealExit(t *testing.T) {
	tool := testShellTool()
	cleanupShellTool(t, tool)
	process := NewProcessTool(tool)
	_, err := tool.ExecuteWithPermission(t.Context(), map[string]any{"command": "sleep 0.25; printf finished", "name": "finishes"}, permReq())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	result, err := process.Execute(ctx, map[string]any{"action": "wait", "task": "finishes"})
	if err != nil || result.Process.State != "exited" || !strings.Contains(result.Text, "finished") {
		t.Fatalf("wait did not return final outcome: %+v %v", result, err)
	}
}

func TestProcessRejectsFieldsForOtherActions(t *testing.T) {
	tool := NewProcessTool(&ShellTool{})
	for _, action := range []string{"wait", "stop", "list"} {
		if _, err := tool.Execute(t.Context(), map[string]any{"action": action, "event": "output"}); err == nil || !strings.Contains(err.Error(), "only valid for watch") {
			t.Fatalf("%s: %v", action, err)
		}
	}
	if _, err := tool.Execute(t.Context(), map[string]any{"action": "list", "task": "build"}); err == nil {
		t.Fatal("list silently ignored task")
	}
}

func TestTempHintForMissingCrossCallInput(t *testing.T) {
	for _, tc := range []struct {
		output        string
		scratch, want bool
	}{
		{"md5sum: /tmp/orig.md5: No such file or directory", true, true},
		{"FileNotFoundError: [Errno 2] No such file or directory: '/tmp/tmp.A1/a.json'", true, true},
		{"cat: /tmp/workspace/file: No such file or directory", true, false},
		{"created /tmp/snapshot\ncat: archive/output: No such file or directory", true, false},
		{"md5sum: /tmp/orig.md5: No such file or directory", false, false},
	} {
		text := formatProcessResult(processResult{info: processInfo{directory: "/tmp/workspace", status: "failed", hasScratch: tc.scratch}, output: tc.output})
		if strings.Contains(text, "temp_hint:") != tc.want {
			t.Fatalf("unexpected hint: %s", text)
		}
	}
}

func TestWaitReadyPreservesOutputAndExitResult(t *testing.T) {
	shell := testShellTool()
	shell.SetSessionID("owner")
	process := NewProcessTool(shell)
	task := &shellTask{name: "build", owner: "owner", status: taskRunning, done: make(chan struct{}), drained: make(chan struct{}), changed: make(chan struct{}, 1)}
	shell.registryOnce().tasks[reservationKey(task.owner, task.name)] = task
	wait := map[string]any{"action": "wait", "task": "build"}
	watch := map[string]any{"action": " WATCH ", "event": " OUTPUT ", "task": " build "}
	watchExit := map[string]any{"action": "watch", "event": "exit", "task": "build"}
	if process.WaitReady(wait) || process.WaitReady(watch) {
		t.Fatal("silent running process appeared ready")
	}
	task.appendLogs([]byte("new output"))
	if process.WaitReady(wait) || process.WaitReady(watchExit) {
		t.Fatal("new output cannot satisfy a wait for exit")
	}
	for range 2 {
		if !process.WaitReady(watch) {
			t.Fatal("readiness probe consumed the output")
		}
	}
	output, err := process.Execute(t.Context(), watch)
	if err != nil || output.Process.Reason != "output" || !strings.Contains(output.Text, "new output") || process.WaitReady(watch) {
		t.Fatalf("watch: %+v %v", output, err)
	}
	task.markEnded(taskExited, 1)
	close(task.drained)
	if !process.WaitReady(wait) || !process.WaitReady(watch) || !process.WaitReady(watchExit) {
		t.Fatal("completed process was deferred")
	}
	output, err = process.Execute(t.Context(), wait)
	if err != nil || !output.Process.ExitCodeKnown || output.Process.ExitCode != 1 {
		t.Fatalf("lost exit result: %+v %v", output, err)
	}
}

func TestPipefailGuidancePreservesExit(t *testing.T) {
	result := processResult{info: processInfo{status: "failed", exitCode: 141, command: "git status | head -50"}}
	text := formatProcessResult(result)
	if !strings.Contains(text, "exit_code: 141") || !strings.Contains(text, "SIGPIPE") || !strings.Contains(text, "do not retry") {
		t.Fatal(text)
	}
	result.info.exitCode = 1
	if strings.Contains(formatProcessResult(result), "SIGPIPE") {
		t.Fatal("non-SIGPIPE failure mislabeled")
	}
}

func TestSystemMountRestrictionDoesNotSuggestWritableRoots(t *testing.T) {
	result := processResult{
		info:   processInfo{status: "failed", exitCode: 1, command: "nix shell nixpkgs#gtk3"},
		output: `error: remounting "/nix/store" writable: Operation not permitted`,
	}
	text := formatProcessResult(result)
	if !strings.Contains(text, `sandbox_mode="host"`) || !strings.Contains(text, "cannot be unlocked via writable_roots") {
		t.Fatalf("unexpected system mount hint:\n%s", text)
	}
}

package impl

import (
	"context"
	"io"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestTerminateWhenProcessGroupAlreadyExited(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix process-group signalling")
	}
	cmd := exec.Command("true")
	cmd.SysProcAttr = hostProcessAttributes()
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	// Exercise the interval between OS exit and completion of output draining.
	process := Process{cmd: cmd, done: make(chan struct{})}
	if err := process.Terminate(0); err != nil {
		t.Fatalf("terminate an exited group: %v", err)
	}
}

func TestStartHostInUsesExplicitDirectory(t *testing.T) {
	directory := t.TempDir()
	process, err := StartHostIn(t.Context(), "pwd", directory)
	if err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- process.Wait() }()
	output, err := io.ReadAll(process.Stdout())
	if err != nil {
		t.Fatal(err)
	}
	if err := <-waited; err != nil {
		t.Fatal(err)
	}
	got, err := filepath.EvalSymlinks(strings.TrimSpace(string(output)))
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(directory)
	if err != nil || got != want {
		t.Fatalf("directory=%q want=%q err=%v", got, want, err)
	}
}

func TestHostShellHasIndependentTerminalSession(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses Linux ps session and process group fields")
	}
	// A noninteractive shell must lead its own session (no inherited controlling
	// terminal) and process group (cancellation can signal all descendants).
	const inspect = "printf '%s ' \"$$\"; ps -o sid=,pgid=,tty= -p \"$$\""
	check := func(out string) {
		t.Helper()
		fields := strings.Fields(out)
		if len(fields) != 4 || fields[0] != fields[1] || fields[0] != fields[2] || fields[3] != "?" {
			t.Fatalf("expected an independent session and group with no terminal, got PID/SID/PGID/TTY %q", out)
		}
	}
	out, err := RunHost(t.Context(), inspect, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	check(out)

	// The TUI uses the asynchronous launcher for managed shell commands.
	proc, err := StartHostIn(t.Context(), inspect+" 2>&1", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- proc.Wait() }()
	data, err := io.ReadAll(proc.Stdout())
	if err != nil {
		t.Fatal(err)
	}
	if err := <-waited; err != nil {
		t.Fatal(err)
	}
	check(string(data))
}

func TestRunHost_SimpleEcho(t *testing.T) {
	out, err := RunHost(t.Context(), "echo hello_host", 10*time.Second)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(out, "hello_host") {
		t.Fatalf("expected 'hello_host' in output, got: %q", out)
	}
}

func TestRunHost_CommandFailure(t *testing.T) {
	_, err := RunHost(t.Context(), "exit 7", 10*time.Second)
	if err == nil {
		t.Fatal("expected error for non-zero exit")
	}
}

func TestRunHost_Timeout(t *testing.T) {
	_, err := RunHost(t.Context(), "sleep 30", 1*time.Second)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRunHost_ContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := RunHost(ctx, "echo test", 10*time.Second)
	if err == nil {
		t.Fatal("expected error for cancelled context")
	}
}

func TestUnavailableError(t *testing.T) {
	e := UnavailableError{Reason: "test reason"}
	if !strings.Contains(e.Error(), "test reason") {
		t.Fatalf("unexpected error: %s", e.Error())
	}

	e2 := UnavailableError{}
	if !strings.Contains(e2.Error(), "sandbox unavailable") {
		t.Fatalf("unexpected default error: %s", e2.Error())
	}
}

func TestRunHostPipelineExitStatus(t *testing.T) {
	for _, tc := range []struct {
		command     string
		wantFailure bool
	}{
		{"(exit 7) | tail -1", true},
		{"echo ok | tail -1", false},
		{"set +o pipefail; (exit 7) | tail -1", false},
	} {
		_, err := RunHost(t.Context(), tc.command, 5*time.Second)
		if (err != nil) != tc.wantFailure {
			t.Errorf("%q returned %v", tc.command, err)
		}
	}
}

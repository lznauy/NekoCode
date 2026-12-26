package impl

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"time"
)

const (
	BackendNative   = "native"
	BackendSeatbelt = "seatbelt"
	BackendLandlock = "landlock"
	BackendHost     = "host"
)

// Process is a started sandbox or host command.
type Process struct {
	cmd      *exec.Cmd
	cancel   context.CancelFunc
	stopKill func() bool

	stdout  io.ReadCloser
	stderr  io.ReadCloser
	stdoutW io.Closer
	stderrW io.Closer
	done    chan struct{}

	backend        string
	degradedReason string
	egressDenials  func() []EgressDenial
	violations     func() []string

	doneOnce    sync.Once
	cleanupOnce sync.Once
	cleanup     func()
}

func (p *Process) SandboxBackend() string {
	if p == nil {
		return ""
	}
	return p.backend
}

func (p *Process) DegradedReason() string {
	if p == nil {
		return ""
	}
	return p.degradedReason
}

func (p *Process) EgressDenials() []EgressDenial {
	if p == nil || p.egressDenials == nil {
		return nil
	}
	return p.egressDenials()
}

func (p *Process) SandboxViolations() []string {
	if p == nil || p.violations == nil {
		return nil
	}
	return p.violations()
}

func (p *Process) Stdout() io.ReadCloser {
	if p == nil {
		return nil
	}
	return p.stdout
}

func (p *Process) Stderr() io.ReadCloser {
	if p == nil {
		return nil
	}
	return p.stderr
}

func (p *Process) Wait() error {
	if p == nil || p.cmd == nil {
		return fmt.Errorf("process not started")
	}
	// cmd.Stdout/Stderr are io.Writers, so Wait blocks until the process
	// exits AND all output has been copied to the pipes — no final output
	// can be lost (unlike StdoutPipe, where Wait may close the pipe while
	// a reader still has unread data in flight).
	err := p.cmd.Wait()
	// Signal EOF to the drain readers only after the copy completed.
	_ = p.stdoutW.Close()
	_ = p.stderrW.Close()
	p.doneOnce.Do(func() { close(p.done) })
	p.finish()
	return err
}

func (p *Process) Terminate(grace time.Duration) error {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return fmt.Errorf("process not started")
	}
	if runtime.GOOS == "windows" {
		if err := signalProcessTree(p.cmd.Process, true); err != nil {
			return err
		}
		p.finish()
		return nil
	}
	_ = signalProcessTree(p.cmd.Process, false)
	deadline := time.NewTimer(grace)
	defer deadline.Stop()
	for {
		select {
		case <-p.done:
			p.finish()
			return nil
		case <-deadline.C:
			err := signalProcessTree(p.cmd.Process, true)
			p.finish()
			return err
		}
	}
}

func (p *Process) finish() {
	if p == nil {
		return
	}
	if p.stopKill != nil {
		p.stopKill()
	}
	if p.cancel != nil {
		p.cancel()
	}
	p.cleanupOnce.Do(func() {
		if p.cleanup != nil {
			p.cleanup()
		}
	})
}

func startCommand(ctx context.Context, name string, args []string, env []string, dir string, sysproc *syscall.SysProcAttr, cleanup func(), files ...[]*os.File) (*Process, error) {
	cmdCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(cmdCtx, name, args...)
	cmd.Env = env
	cmd.Dir = dir
	cmd.SysProcAttr = sysproc
	if len(files) > 0 {
		cmd.ExtraFiles = files[0]
	}

	// Wire output through io.Pipe writers: exec copies process output into
	// them and Wait() blocks until the copy completes, so the final bytes
	// written just before exit are never lost (StdoutPipe would let Wait
	// close the pipe ahead of the drain readers — a documented misuse).
	stdoutR, stdoutW := io.Pipe()
	stderrR, stderrW := io.Pipe()
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW

	if err := cmd.Start(); err != nil {
		cancel()
		if cleanup != nil {
			cleanup()
		}
		return nil, err
	}
	p := &Process{
		cmd: cmd, cancel: cancel,
		stdout: stdoutR, stderr: stderrR, stdoutW: stdoutW, stderrW: stderrW,
		done: make(chan struct{}), cleanup: cleanup,
	}
	p.stopKill = context.AfterFunc(cmdCtx, func() {
		if cmd.Process != nil {
			_ = signalProcessTree(cmd.Process, true)
		}
	})
	return p, nil
}

// StartHostIn executes in an explicitly owned workspace without process chdir.
func StartHostIn(ctx context.Context, command, dir string) (*Process, error) {
	sysproc := hostProcessAttributes()
	p, err := startCommand(ctx, "bash", []string{"-o", "pipefail", "-c", command}, nil, dir, sysproc, nil)
	if err != nil {
		return nil, err
	}
	p.backend = BackendHost
	return p, nil
}

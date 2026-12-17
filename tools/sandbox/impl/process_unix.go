//go:build !windows

package impl

import (
	"os"
	"syscall"
)

func hostProcessAttributes() *syscall.SysProcAttr {
	// A new session also creates the process group used by signalProcessTree.
	// Interactive prompts must not open the terminal driving the chat UI.
	return &syscall.SysProcAttr{Setsid: true}
}

func signalProcessTree(process *os.Process, force bool) error {
	signal := syscall.SIGTERM
	if force {
		signal = syscall.SIGKILL
	}
	err := syscall.Kill(-process.Pid, signal)
	// The group can exit before Wait finishes draining output. There is
	// nothing left to signal, and the owner still waits for its terminal state.
	if err == syscall.ESRCH {
		return nil
	}
	return err
}

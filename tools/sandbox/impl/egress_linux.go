//go:build linux

package impl

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"nekocode/internal/cleanup"
)

var createEgressProxy = startEgressProxyWithUpstream

const restrictedCommandFlag = "--nekocode-restricted-command"

func handleRestrictedCommand() {
	if len(os.Args) != 3 || os.Args[1] != restrictedCommandFlag {
		return
	}
	runtime.LockOSThread()
	if err := restrictEgressCommand(); err != nil {
		fmt.Fprintln(os.Stderr, "network isolation setup failed:", err)
		os.Exit(125)
	}
	for _, shell := range []string{"/bin/bash", "/bin/sh", "/usr/bin/bash", "/usr/bin/sh"} {
		if _, err := os.Stat(shell); err == nil {
			if err := unix.Exec(shell, sandboxShellArgs(shell, os.Args[2]), os.Environ()); err == nil {
				return
			}
		}
	}
	fmt.Fprintln(os.Stderr, "network isolation: no usable shell")
	os.Exit(125)
}

func superviseRestrictedCommand(profile Profile, command string, env []string) error {
	// A command may not inspect its supervisor's descriptors/memory to steal
	// the Unix bridge endpoint. Drop PID 1's own remaining namespace capabilities
	// now that all mounts are finished; the child command is additionally seccomped.
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		return err
	}
	if err := dropNamespacePrivileges(); err != nil {
		return err
	}
	var listener net.Listener
	var active sync.Map
	if profile.EgressSocket != "" {
		var err error
		listener, err = net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return err
		}
		defer cleanup.Close(listener)
		proxyAddr := listener.Addr().String()
		proxyURL := "http://" + proxyAddr
		socksURL := "socks5h://" + proxyAddr
		filtered := make([]string, 0, len(env))
		for _, entry := range env {
			key, _, _ := strings.Cut(entry, "=")
			switch strings.ToLower(key) {
			case "http_proxy", "https_proxy", "all_proxy", "socks_proxy", "no_proxy":
				continue
			}
			filtered = append(filtered, entry)
		}
		env = append(filtered,
			"HTTP_PROXY="+proxyURL, "HTTPS_PROXY="+proxyURL,
			"http_proxy="+proxyURL, "https_proxy="+proxyURL,
			"ALL_PROXY="+proxyURL, "all_proxy="+proxyURL,
			"SOCKS_PROXY="+socksURL, "socks_proxy="+socksURL,
			"NO_PROXY=", "no_proxy=",
		)
		defer active.Range(func(key, value any) bool { _ = key.(net.Conn).Close(); return true })
		go func() {
			for {
				local, err := listener.Accept()
				if err != nil {
					return
				}
				remote, err := net.Dial("unix", profile.EgressSocket)
				if err != nil {
					_ = local.Close()
					continue
				}
				active.Store(local, true)
				active.Store(remote, true)
				go func() { defer active.Delete(local); defer active.Delete(remote); relayEgress(local, remote) }()
			}
		}()
	}
	cmd := exec.Command("/tmp/.nekocode-exec", restrictedCommandFlag, command)
	cmd.Env = env
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("restricted command: %w", err)
	}
	// Namespace PID 1 exits after this return; the kernel kills remaining
	// descendants even when they escaped the original process group.
	return nil
}

func dropNamespacePrivileges() error {
	// Drop namespace capabilities and their bounding set before executing user
	// code; no_new_privs prevents setuid/file capabilities restoring them.
	// Check PR_CAPBSET_READ first so calling dropNamespacePrivileges in both
	// PID 1 and its child is idempotent (PR_CAPBSET_DROP requires CAP_SETPCAP
	// even when the bit is already cleared).
	for capability := 0; capability <= unix.CAP_LAST_CAP; capability++ {
		present, err := unix.PrctlRetInt(unix.PR_CAPBSET_READ, uintptr(capability), 0, 0, 0)
		if err == unix.EINVAL {
			break
		}
		if err != nil {
			return err
		}
		if present == 0 {
			continue
		}
		if err := unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(capability), 0, 0, 0); err != nil && err != unix.EINVAL {
			return err
		}
	}
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	data := [2]unix.CapUserData{}
	if err := unix.Capset(&header, &data[0]); err != nil {
		return err
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	return nil
}

func restrictEgressCommand() error {
	if err := dropNamespacePrivileges(); err != nil {
		return err
	}
	return installSandboxSeccomp(true)
}

func hardenDefaultCommand() error {
	if err := dropNamespacePrivileges(); err != nil {
		return err
	}
	return installSandboxSeccomp(false)
}

func installSandboxSeccomp(blockUnixSockets bool) error {
	var auditArch uint32
	switch runtime.GOARCH {
	case "amd64":
		auditArch = unix.AUDIT_ARCH_X86_64
	case "arm64":
		auditArch = unix.AUDIT_ARCH_AARCH64
	default:
		if blockUnixSockets {
			return fmt.Errorf("restricted networking unsupported on %s", runtime.GOARCH)
		}
		return nil
	}
	// seccomp_data: nr at offset 0, arch at 4, args[0] at 16.
	filters := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 4},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jt: 1, K: auditArch},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_KILL_PROCESS},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0},
	}
	if runtime.GOARCH == "amd64" {
		filters = append(filters, unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K, Jf: 1, K: 0x40000000}, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_KILL_PROCESS})
	}
	if blockUnixSockets {
		for _, nr := range []uint32{unix.SYS_SOCKET, unix.SYS_SOCKETPAIR} {
			filters = append(filters,
				unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: 3, K: nr},
				unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 16},
				unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: 1, K: unix.AF_UNIX},
				unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(syscall.EPERM)},
				unix.SockFilter{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0},
			)
		}
	}
	for _, nr := range []uint32{unix.SYS_PTRACE, unix.SYS_PROCESS_VM_READV, unix.SYS_PROCESS_VM_WRITEV, unix.SYS_PIDFD_GETFD, unix.SYS_SETNS, unix.SYS_UNSHARE, unix.SYS_MOUNT, unix.SYS_UMOUNT2, unix.SYS_PIVOT_ROOT, unix.SYS_OPEN_BY_HANDLE_AT, unix.SYS_IO_URING_SETUP, unix.SYS_IO_URING_ENTER, unix.SYS_IO_URING_REGISTER, unix.SYS_BPF} {
		filters = append(filters, unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jf: 1, K: nr}, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(syscall.EPERM)})
	}
	filters = append(filters, unix.SockFilter{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW})
	program := unix.SockFprog{Len: uint16(len(filters)), Filter: &filters[0]}
	err := unix.Prctl(unix.PR_SET_SECCOMP, unix.SECCOMP_MODE_FILTER, uintptr(unsafe.Pointer(&program)), 0, 0)
	if err != nil && !blockUnixSockets && err == unix.ENOSYS {
		return nil
	}
	return err
}

func sandboxShellArgs(shell, command string) []string {
	if filepath.Base(shell) == "bash" {
		return []string{shell, "-o", "pipefail", "-c", command}
	}
	// Some systems expose Bash only as /bin/sh. Probe in a subshell since
	// older POSIX shells terminate on an unsupported set option.
	return []string{shell, "-c", "if (set -o pipefail) 2>/dev/null; then set -o pipefail; fi\n" + command}
}

// relayEgress bridges a single TCP connection to the host's Unix proxy socket.
func relayEgress(local, remote net.Conn) {
	defer cleanup.Close(local)
	defer cleanup.Close(remote)
	_ = local.SetDeadline(time.Now().Add(5 * time.Minute))
	_ = remote.SetDeadline(time.Now().Add(5 * time.Minute))
	done := make(chan struct{})
	go func() { _, _ = io.Copy(remote, bufio.NewReader(local)); closeWrite(remote); close(done) }()
	_, _ = io.Copy(local, remote)
	closeWrite(local)
	<-done
}

//go:build darwin

package impl

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"nekocode/tools/netpolicy"
	"nekocode/tools/toolutil"
)

var sandboxExecPath = sync.OnceValue(func() string {
	if p, err := exec.LookPath("/usr/bin/sandbox-exec"); err == nil {
		return p
	}
	if p, err := exec.LookPath("sandbox-exec"); err == nil {
		return p
	}
	return ""
})

var isSeatbeltAvailable = func() bool {
	return os.Getenv("NEKOCODE_DISABLE_SEATBELT_SANDBOX") == "" && sandboxExecPath() != ""
}

type darwinLaunch struct {
	bin           string
	args          []string
	env           []string
	workdir       string
	runID         string
	cleanup       func()
	egressDenials func() []EgressDenial
}

func newDarwinRunID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("nk-%d", time.Now().UnixNano())
	}
	return "nk-" + hex.EncodeToString(b[:])
}

func prepareDarwinLaunch(command string, profile Profile) (*darwinLaunch, error) {
	ws, err := profile.workspacePath()
	if err != nil {
		return nil, err
	}
	profile.Workspace = ws
	profile.OutboundDomains, err = netpolicy.Normalize(profile.OutboundDomains)
	if err != nil {
		return nil, err
	}
	if len(profile.DeniedDomains) > 0 {
		profile.DeniedDomains, err = netpolicy.Normalize(profile.DeniedDomains)
		if err != nil {
			return nil, err
		}
	}
	profile.UpstreamProxy, err = netpolicy.NormalizeUpstreamProxy(profile.UpstreamProxy)
	if err != nil {
		return nil, err
	}
	profile.WritePaths = cleanPaths(profile.WritePaths)
	profile.ReadPaths = cleanPaths(profile.ReadPaths)
	profile.DenyRead = cleanPathsRelativeTo(profile.Workspace, profile.DenyRead)
	profile.AllowRead = cleanPathsRelativeTo(profile.Workspace, profile.AllowRead)

	// Verify pinned scratch directory identity (if supplied) before exposing it
	// inside the Seatbelt policy and environment.
	if profile.ScratchFile != nil {
		want, err := profile.ScratchFile.Stat()
		if err != nil || !want.IsDir() {
			return nil, fmt.Errorf("invalid pinned scratch: %v", err)
		}
		got, err := os.Lstat(profile.ScratchDir)
		if err != nil || got.Mode()&os.ModeSymlink != 0 || !os.SameFile(want, got) {
			return nil, fmt.Errorf("scratch directory was replaced")
		}
		profile.ScratchFile = nil
	}

	// Materialize authorized WritePaths before generating the SBPL profile so
	// symlink resolution matches the real directories.
	for _, wp := range profile.WritePaths {
		if err := os.MkdirAll(wp, 0o755); err != nil {
			return nil, fmt.Errorf("create WritePath %s: %w", wp, err)
		}
	}

	runDir, err := os.MkdirTemp("", "nekocode-sb-")
	if err != nil {
		return nil, fmt.Errorf("create sandbox temp dir: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(runDir) }

	tempDir := filepath.Join(runDir, "tmp")
	if err := os.MkdirAll(tempDir, 0o700); err != nil {
		cleanup()
		return nil, fmt.Errorf("create sandbox tmp: %w", err)
	}

	var proxyPort int
	var proxyAddr string
	var egressDenials func() []EgressDenial
	if profile.needsEgressProxy() {
		proxy, err := startTCPEgressProxyWithUpstream(profile.OutboundDomains, profile.DeniedDomains, profile.UpstreamProxy)
		if err != nil {
			cleanup()
			return nil, err
		}
		prev := cleanup
		cleanup = func() { proxy.Close(); prev() }
		proxyPort = proxy.port()
		proxyAddr = proxy.addr()
		egressDenials = proxy.Denials
	}

	runID := newDarwinRunID()
	sbpl, err := buildSeatbeltProfile(seatbeltConfig{
		Profile:   profile,
		Workspace: ws,
		TempDir:   tempDir,
		ProxyPort: proxyPort,
		RunID:     runID,
	})
	if err != nil {
		cleanup()
		return nil, err
	}
	profileFile := filepath.Join(runDir, "profile.sb")
	if err := os.WriteFile(profileFile, []byte(sbpl), 0o600); err != nil {
		cleanup()
		return nil, fmt.Errorf("write seatbelt profile: %w", err)
	}

	env := buildDarwinEnv(profile, tempDir, proxyAddr)
	args := []string{"-f", profileFile, "/bin/bash", "-o", "pipefail", "-c", command}
	return &darwinLaunch{
		bin:           sandboxExecPath(),
		args:          args,
		env:           env,
		workdir:       ws,
		runID:         runID,
		cleanup:       cleanup,
		egressDenials: egressDenials,
	}, nil
}

func buildDarwinEnv(profile Profile, tempDir, proxyAddr string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "__SANDBOX_") || strings.HasPrefix(kv, "NEKOCODE_") {
			continue
		}
		env = append(env, kv)
	}
	if !profile.Inspect || profile.Verify {
		for _, key := range []string{"TMPDIR", "TEMP", "TMP", "GOTMPDIR"} {
			env = setEnv(env, key, tempDir)
		}
	}
	if profile.Inspect {
		if profile.Verify {
			env = applyWritableToolEnv(env, tempDir, true)
		} else {
			env = applyOfflineDefaults(env)
		}
	} else if profile.ScratchDir == "" {
		// Redirect Go/XDG/pnpm caches into the writable per-run TempDir so
		// toolchains do not fail trying to write read-only ~/Library/Caches.
		env = applyWritableToolEnv(env, tempDir, profile.isOffline())
	} else {
		env = commandEnvironment(env, profile)
	}
	if proxyAddr != "" {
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
	}
	return env
}

func classifyDarwinStartError(profile Profile, err error) error {
	if len(profile.PrivateFiles.Directories) != 0 {
		return fmt.Errorf("%w: %v", errPrivateFilesUnavailable, err)
	}
	if profile.hasEgressIsolation() {
		return NetworkIsolationError{Reason: fmt.Sprintf("seatbelt start failed: %v", err)}
	}
	if len(profile.DenyRead) != 0 {
		return fmt.Errorf("%w: %v", errDenyReadUnavailable, err)
	}
	return UnavailableError{Reason: fmt.Sprintf("seatbelt start failed: %v", err)}
}

func checkDarwinAvailability(profile Profile) error {
	if isSeatbeltAvailable() {
		return nil
	}
	if len(profile.PrivateFiles.Directories) != 0 {
		return errPrivateFilesUnavailable
	}
	if profile.hasEgressIsolation() {
		return NetworkIsolationError{Reason: "macOS sandbox-exec (Seatbelt) is unavailable"}
	}
	if len(profile.DenyRead) != 0 {
		return errDenyReadUnavailable
	}
	return UnavailableError{Reason: "macOS sandbox-exec (Seatbelt) is unavailable"}
}

// Run executes command inside a macOS Seatbelt sandbox with timeout and
// process-group termination.
func Run(ctx context.Context, command string, profile Profile, timeout time.Duration) (string, error) {
	if err := protectAuthority(profile); err != nil {
		return "", err
	}
	if err := checkDarwinAvailability(profile); err != nil {
		return "", err
	}
	launch, err := prepareDarwinLaunch(command, profile)
	if err != nil {
		return "", err
	}
	defer launch.cleanup()

	cmdCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		cmdCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	cmd := exec.CommandContext(cmdCtx, launch.bin, launch.args...)
	cmd.Env = launch.env
	cmd.Dir = launch.workdir
	cmd.SysProcAttr = hostProcessAttributes()

	startedAt := time.Now()
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return "", classifyDarwinStartError(profile, err)
	}
	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	stop := context.AfterFunc(cmdCtx, func() {
		if cmd.Process != nil {
			_ = signalProcessTree(cmd.Process, true)
		}
	})
	defer stop()

	if err := cmd.Wait(); err != nil {
		outStr := truncateCapturedOutput(toolutil.StripAnsi(stdout.String()))
		errStr := truncateCapturedOutput(toolutil.StripAnsi(stderr.String()))
		var tail strings.Builder
		if outStr != "" {
			fmt.Fprintf(&tail, "\nstdout: %s", outStr)
		}
		if errStr != "" {
			fmt.Fprintf(&tail, "\nstderr: %s", errStr)
		}
		if launch.egressDenials != nil {
			if summary := formatEgressDenials(launch.egressDenials()); summary != "" {
				fmt.Fprintf(&tail, "\nsandbox_egress_denied: %s", summary)
			}
		}
		if violations := querySeatbeltViolations(launch.runID, pid, startedAt); len(violations) > 0 {
			fmt.Fprintf(&tail, "\nsandbox_violations: %s", strings.Join(violations, "; "))
		}
		if timeout > 0 && cmdCtx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("command timed out after %v: %v%s", timeout, err, tail.String())
		}
		return "", fmt.Errorf("sandbox execution failed: %v%s", err, tail.String())
	}
	return truncateCapturedOutput(toolutil.StripAnsi(stdout.String())), nil
}

// Start launches an asynchronous command inside a macOS Seatbelt sandbox.
func Start(ctx context.Context, command string, profile Profile) (*Process, error) {
	if err := protectAuthority(profile); err != nil {
		return nil, err
	}
	if err := checkDarwinAvailability(profile); err != nil {
		return nil, err
	}
	launch, err := prepareDarwinLaunch(command, profile)
	if err != nil {
		return nil, err
	}
	startedAt := time.Now()
	p, err := startCommand(ctx, launch.bin, launch.args, launch.env, launch.workdir, hostProcessAttributes(), launch.cleanup)
	if err != nil {
		return nil, classifyDarwinStartError(profile, err)
	}
	p.backend = BackendSeatbelt
	p.egressDenials = launch.egressDenials
	pid := 0
	if p.cmd != nil && p.cmd.Process != nil {
		pid = p.cmd.Process.Pid
	}
	var violationsOnce sync.Once
	var cachedViolations []string
	runID := launch.runID
	p.violations = func() []string {
		select {
		case <-p.done:
		default:
			return nil
		}
		violationsOnce.Do(func() {
			cachedViolations = querySeatbeltViolations(runID, pid, startedAt)
		})
		if len(cachedViolations) == 0 {
			return nil
		}
		out := make([]string, len(cachedViolations))
		copy(out, cachedViolations)
		return out
	}
	return p, nil
}

// querySeatbeltViolations performs a bounded, on-demand lookup against macOS
// unified logs after a failed sandboxed command, scoped by the run's unique
// SBPL `(with message "<runID>")` marker so concurrent runs never cross-talk.
func querySeatbeltViolations(runID string, pid int, startedAt time.Time) []string {
	logBin := "/usr/bin/log"
	if _, err := os.Stat(logBin); err != nil {
		return nil
	}
	elapsed := int(time.Since(startedAt).Seconds()) + 2
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	predicate := `eventMessage CONTAINS "Sandbox:" AND eventMessage CONTAINS "deny"`
	if runID != "" {
		predicate = fmt.Sprintf(`eventMessage CONTAINS "Sandbox:" AND eventMessage CONTAINS %q`, runID)
	}
	cmd := exec.CommandContext(ctx, logBin, "show",
		"--style", "compact",
		"--last", seatbeltLogWindowSeconds(elapsed),
		"--predicate", predicate,
	)
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return nil
	}
	return parseSeatbeltViolations(string(out), runID, pid)
}

// IsAvailable reports whether macOS sandbox-exec (Seatbelt) is available.
func IsAvailable() bool {
	return isSeatbeltAvailable()
}

// SupportsReadHiding reports whether macOS Seatbelt can enforce DenyRead masks.
func SupportsReadHiding() bool {
	return isSeatbeltAvailable()
}

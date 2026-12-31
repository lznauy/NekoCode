package shell

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"io"
	"nekocode/internal/secrets"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/sandbox"
	"nekocode/tools/workspace"
)

const (
	logRingSize     = 256 * 1024
	logsReturnBytes = 8 * 1024
	maxTasks        = 64

	taskRetentionTTL        = 10 * time.Minute
	defaultShellInitialWait = 20 * time.Second
	outputDrainWait         = 500 * time.Millisecond
)

// taskRegistry owns process lifetimes independently from an individual agent
// run. A returned managed process therefore survives an interrupted turn and
// is stopped only explicitly, by a hard timeout, or when the registry closes.
type taskRegistry struct {
	launchMu  sync.Mutex // Serialize launch/reuse decisions, never the observation wait.
	mu        sync.Mutex
	tasks     map[string]*shellTask
	reserved  map[string]struct{}
	scratch   map[scratchIdentity]*scratchDirectory
	nextID    int
	lifecycle context.Context
	cancel    context.CancelFunc
}

func newTaskRegistry() *taskRegistry {
	ctx, cancel := context.WithCancel(context.Background())
	return &taskRegistry{
		tasks: make(map[string]*shellTask), reserved: make(map[string]struct{}), scratch: make(map[scratchIdentity]*scratchDirectory),
		lifecycle: ctx, cancel: cancel,
	}
}

type startRequest struct {
	record    func(string, protocol.ShellProcess)
	execution protocol.ExecutionIdentity
	callID    string

	outputStore *core.OutputStore
	name        string
	owner       string
	actor       string
	command     string
	errexit     bool
	testName    string
	directory   string
	profile     sandbox.Profile
	host        bool
	timeout     time.Duration
	sampleWait  time.Duration
}

// start launches a command and observes it for a short runtime-controlled
// window. The caller context only governs this startup observation; after a
// managed task handle is returned, the registry owns the process lifetime.
func (r *taskRegistry) start(ctx context.Context, req startRequest) (processResult, error) {
	if err := ctx.Err(); err != nil {
		return processResult{}, err
	}
	t, reused, err := r.startOrReuse(ctx, req)
	if err != nil {
		return processResult{}, err
	}
	if reused {
		t.mu.Lock()
		result := t.resultLocked("reused_running", tailCopy(t.logs, logsReturnBytes), true, false)
		t.mu.Unlock()
		return result, nil
	}
	proc := t.proc
	if req.sampleWait <= 0 {
		req.sampleWait = defaultShellInitialWait
	}
	if _, err := waitForEvent(ctx, t.done, req.sampleWait); err != nil {
		r.launchMu.Lock()
		t.mu.Lock()
		adopted := t.managed
		t.mu.Unlock()
		if adopted {
			r.launchMu.Unlock()
			return processResult{}, err
		}
		t.cancel()
		_ = proc.Terminate(2 * time.Second)
		r.launchMu.Unlock()
		if waitForCleanup(t.done, 3*time.Second) {
			r.remove(t)
		} else {
			t.completeObservation(logsReturnBytes)
			return processResult{}, fmt.Errorf("%w; process %q could not be confirmed stopped", err, t.name)
		}
		return processResult{}, err
	}
	if !t.isRunning() {
		waitForCleanup(t.drained, outputDrainWait)
	}
	observed := t.completeObservation(logsReturnBytes)
	if !observed.info.managed {
		r.remove(t)
	}
	return observed, nil
}

// Start decisions are atomic, including requests racing before registration.
// Explicit names intentionally opt out of anonymous launch coalescing.
func (r *taskRegistry) startOrReuse(ctx context.Context, req startRequest) (*shellTask, bool, error) {
	r.launchMu.Lock()
	defer r.launchMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if err := r.lifecycle.Err(); err != nil {
		return nil, false, fmt.Errorf("process registry is closed: %w", err)
	}
	if !req.host && !req.profile.Inspect && (runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
		if err := r.prepareScratch(&req); err != nil {
			return nil, false, err
		}
		if manager, ok := workspace.FromContext(ctx); ok {
			alias := req.profile.ScratchDir
			if runtime.GOOS == "linux" {
				alias = filepath.Join("/tmp", ".nekocode-"+filepath.Base(req.profile.ScratchDir))
			}
			_ = manager.RegisterScratchReadAlias(alias, req.profile.ScratchDir)
		}
	}
	launchKey := req.identity()
	if strings.TrimSpace(req.name) == "" {
		r.mu.Lock()
		for _, t := range r.tasks {
			if t.launchKey != launchKey {
				continue
			}
			t.mu.Lock()
			running := t.status == taskRunning
			if running {
				t.manageLocked()
			}
			t.mu.Unlock()
			if running {
				r.mu.Unlock()
				return t, true, nil
			}
		}
		r.mu.Unlock()
	}
	name, err := r.reserveIdentity(req.owner, req.name)
	if err != nil {
		return nil, false, err
	}

	procCtx, cancel := context.WithCancel(r.lifecycle)
	// Keep the original command for process records and direct test detection.
	command := req.command
	if req.errexit {
		command = "set -e\n" + command
	}
	var proc processHandle
	if req.host {
		proc, err = sandbox.StartHostIn(procCtx, command, req.directory)
	} else {
		proc, err = sandbox.Start(procCtx, command, req.profile)
	}
	if err != nil {
		cancel()
		r.releaseReservation(req.owner, name)
		return nil, false, err
	}

	t := &shellTask{
		id: uuid.NewString(), actor: req.actor, record: req.record, identity: req.execution, callID: req.callID,
		directory: req.directory, testName: req.testName,
		name: name, owner: req.owner, cmd: req.command, launchKey: launchKey,
		startedAt: time.Now(), status: taskRunning, proc: proc, cancel: cancel,
		scratchFile: req.profile.ScratchFile,
		inspect:     req.profile.Inspect,
		done:        make(chan struct{}), changed: make(chan struct{}, 1),
		drained: make(chan struct{}),
	}
	if directGoTest(req.command) {
		t.goReport = &emptyGoReport{}
	}
	t.outputStore = req.outputStore
	if t.outputStore == nil {
		t.outputStore = core.NewOutputStore("")
	}
	// Keep draining after the storage cap. Logging limits never authorize
	// terminating or replaying a command that may have external side effects.
	t.capture = core.NewOutputCapture(t.outputStore, core.MaxCapturedOutputBytes, nil)
	r.register(t)
	drainProcessOutput(t, proc.Stdout(), proc.Stderr())
	go func() {
		defer cancel()
		waitErr := proc.Wait()
		status, code := taskStatusFromWait(waitErr)
		t.markEnded(status, code)
		t.scheduleRemoval()
	}()

	if req.timeout > 0 {
		go r.enforceHardTimeout(t, req.timeout)
	}

	return t, false, nil
}

func (r *taskRegistry) reserveIdentity(owner, requested string) (string, error) {
	r.cleanupExpired()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextID++
	id := r.nextID
	name := strings.TrimSpace(requested)
	if name == "" {
		name = "process_" + strconv.Itoa(id)
	} else if !validProcessName(name) {
		return "", fmt.Errorf("name must use only letters, numbers, '.', '_' or '-' (max 64 characters)")
	}
	key := reservationKey(owner, name)
	if task := r.tasks[key]; task != nil {
		if task.isRunning() {
			return "", fmt.Errorf("process %q is already running", name)
		}
		delete(r.tasks, key)
	}
	if _, exists := r.reserved[key]; exists {
		return "", fmt.Errorf("process %q is already starting", name)
	}
	for len(r.tasks)+len(r.reserved) >= maxTasks {
		if !r.evictOldestEndedLocked() {
			return "", fmt.Errorf("managed process limit reached (%d)", maxTasks)
		}
	}
	r.reserved[key] = struct{}{}
	return name, nil
}

func reservationKey(owner, name string) string {
	return owner + "\x00" + name
}

func (r *taskRegistry) releaseReservation(owner, name string) {
	r.mu.Lock()
	delete(r.reserved, reservationKey(owner, name))
	r.mu.Unlock()
}

func (r *taskRegistry) register(t *shellTask) {
	key := reservationKey(t.owner, t.name)
	r.mu.Lock()
	delete(r.reserved, key)
	r.tasks[key] = t
	r.mu.Unlock()
}

func (r *taskRegistry) remove(t *shellTask) {
	key := reservationKey(t.owner, t.name)
	r.mu.Lock()
	if r.tasks[key] == t {
		delete(r.tasks, key)
	}
	r.mu.Unlock()
}

func validProcessName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

func (r *taskRegistry) enforceHardTimeout(t *shellTask, timeout time.Duration) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-t.done:
		return
	case <-r.lifecycle.Done():
		return
	case <-timer.C:
		if !t.requestTimeout() {
			return
		}
		t.appendLogs([]byte(fmt.Sprintf("\n[command timed out after %s]\n", timeout.Truncate(time.Millisecond))))
		if err := t.proc.Terminate(2 * time.Second); err != nil {
			t.appendLogs([]byte(fmt.Sprintf("[failed to terminate timed-out command: %v]\n", err)))
			t.clearStopping()
		}
	}
}

func taskStatusFromWait(err error) (taskStatus, int) {
	if err == nil {
		return taskExited, 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if ws, ok := exitErr.Sys().(syscall.WaitStatus); ok {
			if ws.Signaled() {
				return taskKilled, -1
			}
			return taskExited, ws.ExitStatus()
		}
		if code := exitErr.ExitCode(); code >= 0 {
			return taskExited, code
		}
		return taskUnknown, -1
	}
	return taskUnknown, -1
}

func (r *taskRegistry) wait(ctx context.Context, owner, ref string, max time.Duration) (processResult, error) {
	t, err := r.task(owner, ref)
	if err != nil {
		return processResult{}, err
	}
	if !t.beginMonitor() {
		return processResult{}, fmt.Errorf("process %q already has an active wait or watch", t.name)
	}
	defer t.endMonitor()
	exited, err := waitForEvent(ctx, t.done, max)
	if err != nil {
		return processResult{}, err
	}
	reason := "wait_timeout"
	if exited {
		reason = "exit"
		waitForCleanup(t.drained, outputDrainWait)
	}
	t.scheduleRemoval()
	return t.snapshotAndAcknowledge(logsReturnBytes, reason), nil
}

func (r *taskRegistry) watch(ctx context.Context, owner, ref, event string, max time.Duration) (processResult, error) {
	t, err := r.task(owner, ref)
	if err != nil {
		return processResult{}, err
	}
	if event == "exit" {
		return r.wait(ctx, owner, ref, max)
	}
	if event != "output" {
		return processResult{}, fmt.Errorf("event must be \"exit\" or \"output\"")
	}
	if !t.beginMonitor() {
		return processResult{}, fmt.Errorf("process %q already has an active wait or watch", t.name)
	}
	defer t.endMonitor()

	var timeout <-chan time.Time
	if max > 0 {
		timer := time.NewTimer(max)
		defer timer.Stop()
		timeout = timer.C
	}
	for {
		if output, ok := t.takeNewOutput(logsReturnBytes); ok {
			return output, nil
		}
		if !t.isRunning() {
			waitForCleanup(t.drained, outputDrainWait)
			if output, ok := t.takeNewOutput(logsReturnBytes); ok {
				return output, nil
			}
			return t.result("exit"), nil
		}
		select {
		case <-t.changed:
		case <-t.done:
		case <-timeout:
			return t.result("wait_timeout"), nil
		case <-ctx.Done():
			return processResult{}, ctx.Err()
		}
	}
}

// A timeout ends observation without stopping the process. A nonpositive
// limit waits for the event or cancellation.
func waitForEvent(ctx context.Context, done <-chan struct{}, max time.Duration) (bool, error) {
	var timeout <-chan time.Time
	if max > 0 {
		timer := time.NewTimer(max)
		defer timer.Stop()
		timeout = timer.C
	}
	select {
	case <-done:
		return true, nil
	case <-timeout:
		return false, nil
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// Shutdown and output draining have their own deadline even if the caller
// has already cancelled its observation.
func waitForCleanup(done <-chan struct{}, max time.Duration) bool {
	complete, _ := waitForEvent(context.Background(), done, max)
	return complete
}

func (r *taskRegistry) list(owner string) []processInfo {
	r.cleanupExpired()
	r.mu.Lock()
	tasks := make([]*shellTask, 0, len(r.tasks))
	for _, t := range r.tasks {
		if t.owner == owner {
			tasks = append(tasks, t)
		}
	}
	r.mu.Unlock()
	sort.Slice(tasks, func(i, j int) bool {
		if tasks[i].startedAt.Equal(tasks[j].startedAt) {
			return tasks[i].name < tasks[j].name
		}
		return tasks[i].startedAt.Before(tasks[j].startedAt)
	})
	out := make([]processInfo, 0, len(tasks))
	for _, task := range tasks {
		if info := task.summary(); info.managed {
			out = append(out, info)
		}
	}
	return out
}

func (r *taskRegistry) summary(owner string) string {
	tasks := r.list(owner)
	if len(tasks) == 0 {
		return ""
	}
	parts := make([]string, 0, len(tasks))
	for _, info := range tasks {
		part := fmt.Sprintf("%s(%s", info.name, info.status)
		if info.status != "running" {
			part += fmt.Sprintf(",exit=%d", info.exitCode)
		}
		part += ")"
		parts = append(parts, part)
	}
	return strings.Join(parts, "; ")
}

func compactProcessText(value string, max int) string {
	value = strings.Join(strings.Fields(value), " ")
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return string(runes[:max-3]) + "..."
}

func (r *taskRegistry) stop(owner, ref string) (core.ToolOutput, error) {
	t, err := r.task(owner, ref)
	if err != nil {
		return core.ToolOutput{}, err
	}
	text, err := r.stopTask(t)
	if err != nil {
		return core.ToolOutput{}, err
	}
	return core.ToolOutput{Text: text, Process: t.result("stop").observation}, nil
}

func (r *taskRegistry) stopTask(t *shellTask) (string, error) {
	proc, ok := t.beginStop()
	if !ok {
		if info := t.summary(); info.status != "running" {
			return fmt.Sprintf("process %s already %s (exit_code=%d)", t.name, info.status, info.exitCode), nil
		}
		if waitForCleanup(t.done, 3*time.Second) {
			return fmt.Sprintf("process %s stopped", t.name), nil
		}
		return "", fmt.Errorf("process %q is already stopping", t.name)
	}
	if err := proc.Terminate(2 * time.Second); err != nil {
		t.clearStopping()
		return "", fmt.Errorf("failed to stop process %q: %w", t.name, err)
	}
	if !waitForCleanup(t.done, 500*time.Millisecond) {
		t.clearStopping()
		return "", fmt.Errorf("process %q did not reach a terminal state after termination", t.name)
	}
	return fmt.Sprintf("process %s stopped", t.name), nil
}

func (r *taskRegistry) stopAll() error {
	return r.stopTasks(r.runningTasks("", false))
}

func (r *taskRegistry) stopOwner(owner string) error {
	return r.stopTasks(r.runningTasks(owner, true))
}

func (r *taskRegistry) runningTasks(owner string, filterOwner bool) []*shellTask {
	r.mu.Lock()
	defer r.mu.Unlock()
	tasks := make([]*shellTask, 0, len(r.tasks))
	for _, t := range r.tasks {
		if (!filterOwner || t.owner == owner || strings.HasPrefix(t.owner, owner+"\x00")) && t.isRunning() {
			tasks = append(tasks, t)
		}
	}
	return tasks
}

func (r *taskRegistry) stopTasks(tasks []*shellTask) error {
	var wg sync.WaitGroup
	var errMu sync.Mutex
	var errs []error
	for _, task := range tasks {
		wg.Go(func() {
			if _, err := r.stopTask(task); err != nil {
				errMu.Lock()
				errs = append(errs, err)
				errMu.Unlock()
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (r *taskRegistry) shutdown() error {
	r.launchMu.Lock()
	defer r.launchMu.Unlock()
	if err := r.stopAll(); err != nil {
		return err
	}
	r.cancel()
	return r.removeScratch()
}

func (r *taskRegistry) task(owner, ref string) (*shellTask, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, fmt.Errorf("task is required")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if task := r.tasks[reservationKey(owner, ref)]; task != nil {
		return task, nil
	}
	return nil, fmt.Errorf("process %q not found", ref)
}

func (r *taskRegistry) cleanupExpired() {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	for id, t := range r.tasks {
		if t.shouldRemove(now) {
			delete(r.tasks, id)
		}
	}
}

func (r *taskRegistry) evictOldestEndedLocked() bool {
	var oldestKey string
	var oldestEnd time.Time
	for key, t := range r.tasks {
		t.mu.Lock()
		running := t.status == taskRunning
		endedAt := t.endedAt
		t.mu.Unlock()
		if running {
			continue
		}
		if oldestKey == "" || endedAt.Before(oldestEnd) {
			oldestKey, oldestEnd = key, endedAt
		}
	}
	if oldestKey != "" {
		delete(r.tasks, oldestKey)
		return true
	}
	return false
}

func drainToRing(t *shellTask, reader io.Reader) {
	filter := secrets.NewFilter()
	defer func() { t.appendLogs(filter.Transform(nil, true)) }()
	if reader == nil {
		return
	}
	buf := make([]byte, 32*1024)
	for {
		n, err := reader.Read(buf)
		if n > 0 {
			t.appendLogs(filter.Transform(buf[:n], false))
		}
		if err != nil {
			if err != io.EOF {
				t.mu.Lock()
				t.readFailed = true
				t.mu.Unlock()
			}
			if err != io.EOF && !isPipeClosedError(err) {
				t.appendLogs([]byte(fmt.Sprintf("[read error: %v]\n", err)))
			}
			return
		}
	}
}

func drainProcessOutput(t *shellTask, stdout, stderr io.Reader) {
	var readers sync.WaitGroup
	if t.goReport != nil && stdout != nil {
		stdout = io.TeeReader(stdout, t.goReport)
	}
	report := namedGoTest{name: t.testName}
	if report.name != "" && stdout != nil {
		stdout = io.TeeReader(stdout, &report)
	}
	for _, reader := range []io.Reader{stdout, stderr} {
		readers.Go(func() {
			drainToRing(t, reader)
		})
	}
	go func() {
		readers.Wait()
		if report.name != "" {
			t.testOutcome = report.outcome()
		}
		t.finishOutput()
		close(t.drained)
	}()
}

func isPipeClosedError(err error) bool {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return errors.Is(pathErr.Err, os.ErrClosed)
	}
	return errors.Is(err, os.ErrClosed)
}

func formatDuration(d time.Duration) string {
	if d < time.Second {
		return d.Truncate(time.Millisecond).String()
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	return fmt.Sprintf("%dm%ds", int(d.Minutes()), int(d.Seconds())%60)
}

package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/internal/cleanup"
	"nekocode/internal/filelock"
	utilfs "nekocode/internal/fs"
	"nekocode/protocol"
	"nekocode/provider/types"
)

type SubagentAttemptUsage = protocol.SubagentAttemptUsage

// SubagentAttempt is one admitted execution of a durable task. TranscriptStart
// and TranscriptEnd are inclusive sequence numbers; an empty range has start=end+1.
type SubagentAttempt struct {
	Delegator       types.MessageActor `json:"delegator,omitzero"`
	RuntimeResult   bool               `json:"runtime_result,omitempty"`
	ID              string             `json:"id"`
	Seq             int                `json:"seq"`
	Prompt          string             `json:"prompt"`
	Status          string             `json:"status"`
	Result          string             `json:"result,omitempty"`
	StartedAt       int64              `json:"started_at"`
	EndedAt         int64              `json:"ended_at,omitempty"`
	TranscriptStart int                `json:"transcript_start"`
	TranscriptEnd   int                `json:"transcript_end"`
	SubagentAttemptUsage
}

// SubagentMetadata belongs to a durable task, rather than an execution slot.
type SubagentMetadata struct {
	// ExecutionBinding identifies the authority for the lifetime of the child transcript,
	// reference source and tool output directory, which are shared across attempts.
	ExecutionBinding string            `json:"execution_binding,omitempty"`
	WorkspaceBase    string            `json:"workspace_base,omitempty"`
	SourceHead       string            `json:"source_head,omitempty"`
	GroupID          string            `json:"group_id,omitempty"`
	ResultInputs     []string          `json:"result_inputs"`
	Inspect          bool              `json:"inspect,omitempty"`
	ToolCeiling      []string          `json:"tool_ceiling"`
	WorkspaceKind    string            `json:"workspace_kind,omitempty"`
	Isolation        string            `json:"isolation,omitempty"`
	ParentSessionID  string            `json:"parent_session_id"`
	Title            string            `json:"title,omitempty"`
	Profile          string            `json:"profile"`
	Skills           []string          `json:"skills,omitempty"`
	Prompt           string            `json:"prompt"`
	Status           string            `json:"status"`
	RunCount         int               `json:"run_count"`
	Result           string            `json:"result,omitempty"`
	CurrentAttemptID string            `json:"current_attempt_id,omitempty"`
	Attempts         []SubagentAttempt `json:"attempts,omitempty"`
}

func (m *SubagentMetadata) CurrentAttempt() *SubagentAttempt {
	if m == nil || m.CurrentAttemptID == "" {
		return nil
	}
	for i := len(m.Attempts) - 1; i >= 0; i-- {
		if m.Attempts[i].ID == m.CurrentAttemptID {
			return &m.Attempts[i]
		}
	}
	return nil
}

// SubagentSession holds an exclusive OS lock for the duration of an execution.
// A crashed process releases the lock; its persisted running status is then
// interpreted as interrupted, never as permission to replay a tool call.
type SubagentSession struct {
	delegator types.MessageActor
	root      string
	lock      *os.File
	activity  *os.File
	snapshot  *Snapshot
}

func subagentRoot(parentID string) (string, error) {
	if err := utilfs.ValidateSessionID(parentID); err != nil {
		return "", err
	}
	return filepath.Join(dir(), parentID, "subagents"), nil
}

// Task directories share their parent with the scheduler's management files.
func validateSubagentID(id string) error {
	if err := utilfs.ValidateSessionComponent(id); err != nil {
		return err
	}
	name := strings.TrimRight(id, " .")
	if name == "" || strings.EqualFold(name, ".deleted") || strings.EqualFold(name, ".management.lock") {
		return fmt.Errorf("reserved subagent id %q", id)
	}
	return nil
}

// OpenSubagent acquires the task before loading or repairing its transcript.
// resume=false refuses to overwrite an existing task.
func OpenSubagent(parentID, id, cwd string, resume bool) (*SubagentSession, error) {
	root, err := subagentRoot(parentID)
	if err != nil {
		return nil, err
	}
	if err := validateSubagentID(id); err != nil {
		return nil, err
	}
	activity, err := filelock.SessionActivity(filepath.Dir(root), false)
	if err != nil {
		return nil, err
	}
	keepActivity := false
	defer func() {
		if !keepActivity {
			_ = activity.Close()
		}
	}()
	guard, err := lockSubagentManagement(root)
	if err != nil {
		return nil, err
	}
	defer cleanup.Close(guard)
	if err := checkSubagentVisible(root, id); err != nil {
		return nil, err
	}
	sessionRoot, err := openTaskManagementRoot(root)
	if err != nil {
		return nil, err
	}
	defer cleanup.Close(sessionRoot)
	relative := filepath.Join("subagents", id)
	if err := taskManagementDirectory(sessionRoot, relative, true); err != nil {
		return nil, err
	}
	d := filepath.Join(root, id)
	f, err := filelock.OpenInRoot(sessionRoot, filepath.Join(relative, ".active.lock"))
	if err != nil {
		return nil, err
	}
	// Observation probes briefly acquire this lock to detect orphaned tasks.
	// Give those probes time to release without admitting a second executor.
	deadline := time.Now().Add(100 * time.Millisecond)
	ok, err := filelock.TryLock(f)
	for err == nil && !ok && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		ok, err = filelock.TryLock(f)
	}
	if err != nil || !ok {
		_ = f.Close()
		if err == nil {
			err = fmt.Errorf("subagent %s is already running", id)
		}
		return nil, err
	}
	fail := func(err error) (*SubagentSession, error) { _ = f.Close(); return nil, err }
	var snapshot *Snapshot
	if resume {
		if err := validateSubagentIdentity(filepath.Join(d, "session.json"), parentID, id, cwd); err != nil {
			return fail(err)
		}
		snapshot, err = loadModeAt(root, id, true)
		if err != nil {
			return fail(err)
		}
		meta := snapshot.Subagent
		if meta.Status == "running" {
			meta.Status = "interrupted"
			if attempt := meta.CurrentAttempt(); attempt != nil && attempt.Status == "running" {
				attempt.Status = "interrupted"
				attempt.EndedAt = time.Now().Unix()
				// loadModeAt exposes a valid uncommitted tail for recovery. Keep it
				// in the interrupted attempt instead of dropping tool-call evidence.
				attempt.TranscriptEnd = snapshot.TranscriptSeq
			}
		}
		if snapshot.TranscriptSeq > snapshot.CommittedTranscriptSeq && (meta.CurrentAttempt() == nil || meta.CurrentAttempt().Status != "interrupted" || meta.CurrentAttempt().TranscriptEnd != snapshot.TranscriptSeq) {
			// A first checkpoint can append the next attempt's transcript before
			// its metadata commits. The old task status is then already terminal.
			// Preserve that tail as its own recovered attempt instead of leaving
			// it between the previous and next attempt ranges.
			now := time.Now().Unix()
			meta.RunCount++
			attempt := SubagentAttempt{
				ID: uuid.NewString(), Seq: meta.RunCount, Status: "interrupted",
				StartedAt: now, EndedAt: now, TranscriptStart: snapshot.CommittedTranscriptSeq + 1,
				TranscriptEnd: snapshot.TranscriptSeq,
			}
			meta.Attempts = append(meta.Attempts, attempt)
			meta.CurrentAttemptID = attempt.ID
			meta.Status, meta.Result = "interrupted", ""
		}
	} else {
		if _, err := os.Stat(filepath.Join(d, "session.json")); !os.IsNotExist(err) {
			if err == nil {
				err = fmt.Errorf("subagent %s already exists", id)
			}
			return fail(err)
		}
		snapshot = newSnapshot(cwd)
		snapshot.ID = id
		snapshot.Subagent = &SubagentMetadata{ParentSessionID: parentID, Status: "created"}
	}
	keepActivity = true
	return &SubagentSession{root: root, lock: f, activity: activity, snapshot: snapshot}, nil
}

// SetIsolation is immutable once the first attempt is recorded.
func (s *SubagentSession) SetIsolation(mode string) error {
	if s.lock == nil || s.snapshot == nil || s.snapshot.Subagent == nil {
		return fmt.Errorf("subagent is not open")
	}
	return s.snapshot.Subagent.setIsolation(mode)
}

func (m *SubagentMetadata) setIsolation(mode string) error {
	if mode != "shared" && mode != "worktree" {
		return fmt.Errorf("invalid isolation mode")
	}
	saved := m.Isolation
	if saved == "" {
		saved = "shared"
	}
	if m.RunCount > 0 && saved != mode {
		return fmt.Errorf("cannot change task isolation on resume")
	}
	m.Isolation = mode
	return nil
}

// PrepareHeadWorkspace stages foreground worktree metadata for the first engine
// checkpoint. A rejected resume must leave the previous committed attempt intact.
func (s *SubagentSession) PrepareHeadWorkspace(base, head string) error {
	return s.PreparePrivateWorkspace("head", base, head)
}

// PreparePrivateWorkspace stages foreground head or snapshot worktree metadata
// for the first engine checkpoint without altering the committed attempt on failure.
func (s *SubagentSession) PreparePrivateWorkspace(kind, base, head string) error {
	if s.lock == nil || s.snapshot == nil || s.snapshot.Subagent == nil {
		return fmt.Errorf("subagent is not open")
	}
	if kind != "head" && kind != "snapshot" {
		return fmt.Errorf("invalid private workspace kind %q", kind)
	}
	if err := s.snapshot.Subagent.validateWorkspaceKind(kind); err != nil {
		return err
	}
	if err := s.snapshot.Subagent.validateWorkspaceBaseline(kind, base, head); err != nil {
		return err
	}
	meta := s.snapshot.Subagent
	meta.WorkspaceKind, meta.WorkspaceBase, meta.SourceHead = kind, base, head
	return nil
}

// SetWorkspaceKind records how the private workspace was constructed.
func (s *SubagentSession) SetWorkspaceKind(kind string) error {
	if s.lock == nil || s.snapshot == nil || s.snapshot.Subagent == nil {
		return fmt.Errorf("subagent is not open")
	}
	if err := s.snapshot.Subagent.validateWorkspaceKind(kind); err != nil {
		return err
	}
	next := *s.snapshot.Subagent
	next.WorkspaceKind = kind
	return s.saveMetadata(&next)
}

// SetWorkspaceBaseline records immutable Git content identities, never file times.
// These are observational references; they do not authorize worktree operations.
func (s *SubagentSession) SetWorkspaceBaseline(base, head string) error {
	if s.lock == nil || s.snapshot == nil || s.snapshot.Subagent == nil {
		return fmt.Errorf("subagent is not open")
	}
	meta := s.snapshot.Subagent
	if err := s.snapshot.Subagent.validateWorkspaceBaseline(meta.WorkspaceKind, base, head); err != nil {
		return err
	}
	next := *meta
	next.WorkspaceBase, next.SourceHead = base, head
	return s.saveMetadata(&next)
}

func (meta *SubagentMetadata) validateWorkspaceKind(kind string) error {
	if kind != "shared" && kind != "head" && kind != "snapshot" {
		return fmt.Errorf("invalid workspace kind")
	}
	if (meta.Isolation == "worktree") != (kind != "shared") {
		return fmt.Errorf("workspace kind does not match isolation")
	}
	if meta.RunCount > 0 && meta.WorkspaceKind != "" && meta.WorkspaceKind != kind {
		return fmt.Errorf("cannot change workspace kind on resume")
	}
	return nil
}

func (meta *SubagentMetadata) validateWorkspaceBaseline(kind, base, head string) error {
	valid := func(id string) bool {
		if len(id) != 40 && len(id) != 64 {
			return false
		}
		for _, c := range id {
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
		return true
	}
	if !valid(base) || (head != "" && !valid(head)) || (kind == "snapshot" && head == "") {
		return fmt.Errorf("invalid workspace baseline object ID")
	}
	if meta.Isolation != "worktree" {
		return fmt.Errorf("workspace baseline requires a worktree")
	}
	if meta.WorkspaceBase != "" && (meta.WorkspaceBase != base || meta.SourceHead != head) {
		return fmt.Errorf("cannot change workspace baseline on resume")
	}
	return nil
}

func (s *SubagentSession) Snapshot() *Snapshot { return s.snapshot.Clone() }

// CurrentAttemptIdentity reads the durable event identity without cloning
// the transcript or exposing mutable session data.
func (s *SubagentSession) CurrentAttemptIdentity() (id string, seq int) {
	if attempt := s.snapshot.Subagent.CurrentAttempt(); attempt != nil {
		return attempt.ID, attempt.Seq
	}
	return "", 0
}

// BindExecution checks private history while holding the task's execution lock.
// A missing historical binding cannot be inferred from the current role file.
func (s *SubagentSession) BindExecution(binding string, scope protocol.TaskRoleScope, refs []string) error {
	return s.bindExecution(binding, scope.Allows, refs, nil)
}

// BindBackgroundExecution rechecks every prior delegator and the actual worker
// scope under the task lock, before restoring private history.
func (s *SubagentSession) BindBackgroundExecution(binding string, scope protocol.TaskRoleScope, refs, lowerBindings []string) error {
	return s.bindExecution(binding, scope.AllowsApprovalUpgrade, refs, lowerBindings)
}

func (s *SubagentSession) bindExecution(binding string, allowed func(protocol.RoleIdentity) bool, refs, lowerBindings []string) error {
	if s.lock == nil {
		return fmt.Errorf("subagent session is closed")
	}
	m := s.snapshot.Subagent
	if s.snapshot.revision == "" && m.RunCount == 0 && m.ExecutionBinding == "" {
		m.ExecutionBinding = binding
		return nil
	}
	info := infoFromSnapshot(s.snapshot)
	if !info.allHistoryOwners(allowed) {
		return fmt.Errorf("task unavailable in the current role")
	}
	if err := info.CheckExecutionBinding(binding, refs, lowerBindings...); err != nil {
		return err
	}
	// BeginBackground persists this binding with the new attempt before any
	// model request. A subsequent downgrade must not reopen its history.
	m.ExecutionBinding = binding
	return nil
}

// ExpandExecutionBinding records newly approved file access before the tool
// obtains that access. Its output can then survive a crash only under the
// expanded authority. The task writer serializes this with normal checkpoints.
func (s *SubagentSession) ExpandExecutionBinding(binding string) error {
	if s.lock == nil || s.snapshot == nil || s.snapshot.Subagent == nil {
		return fmt.Errorf("subagent is not open")
	}
	meta := s.snapshot.Subagent
	if meta.Status != "running" {
		return fmt.Errorf("worker is not running")
	}
	if meta.ExecutionBinding == binding {
		return nil
	}
	next := *meta
	next.ExecutionBinding = binding
	return s.saveMetadata(&next)
}

func (s *SubagentSession) saveMetadata(meta *SubagentMetadata) error {
	candidate := *s.snapshot
	candidate.Subagent = meta
	return s.saveSnapshot(&candidate)
}

func (s *SubagentSession) saveSnapshot(candidate *Snapshot) error {
	err := candidate.saveAt(s.root)
	// A directory sync can fail after the manifest was replaced. In that
	// case the new revision is already visible to every other reader.
	if err == nil || candidate.revision != s.snapshot.revision {
		*s.snapshot = *candidate
	}
	return err
}

// SetDelegator captures the foreground submission that admitted the next attempt.
func (s *SubagentSession) SetDelegator(actor types.MessageActor) { s.delegator = actor }

func (s *SubagentSession) Begin(profile, prompt string, skills []string, title ...string) error {
	return s.begin(uuid.NewString(), false, nil, profile, prompt, skills, title...)
}

// BeginBackground uses the Runtime-admitted attempt identity and persists its
// result ownership before model execution. Recovery can correlate both stores.
func (s *SubagentSession) BeginBackground(attemptID, profile, prompt string, skills []string, title ...string) error {
	return s.begin(attemptID, true, nil, profile, prompt, skills, title...)
}

// BackgroundSetup binds one executor attempt. An empty tool ceiling grants no tools.
type BackgroundSetup struct {
	GroupID, Isolation, WorkspaceKind, WorkspaceBase, SourceHead string
	ToolCeiling, ResultInputs                                    []string
	Inspect                                                      bool
}

// BeginBackgroundWithSetup publishes the workspace and authority together
// with the attempt. A rejected resume cannot rewrite the previous report.
func (s *SubagentSession) BeginBackgroundWithSetup(setup BackgroundSetup, attemptID, profile, prompt string, skills []string, title string) error {
	return s.begin(attemptID, true, &setup, profile, prompt, skills, title)
}

func (s *SubagentSession) begin(attemptID string, runtimeResult bool, setup *BackgroundSetup, profile, prompt string, skills []string, title ...string) error {
	if runtimeResult {
		if err := utilfs.ValidateSessionComponent(attemptID); err != nil {
			return err
		}
		if len(attemptID) > 255 {
			return fmt.Errorf("invalid attempt identity")
		}
	}
	if s.lock == nil || s.snapshot.Subagent == nil {
		return fmt.Errorf("subagent session is closed")
	}
	for _, prior := range s.snapshot.Subagent.Attempts {
		if prior.ID == attemptID {
			return fmt.Errorf("attempt identity is already in use")
		}
	}
	meta := *s.snapshot.Subagent
	if meta.RunCount > 0 && meta.Profile != profile {
		return fmt.Errorf("cannot change subagent profile on resume")
	}
	if setup != nil {
		if err := meta.applyBackgroundSetup(*setup); err != nil {
			return err
		}
	}
	meta.Profile, meta.Status, meta.Result = profile, "running", ""
	meta.Skills = append([]string(nil), skills...)
	if meta.RunCount == 0 {
		meta.Prompt = prompt
		if len(title) > 0 {
			meta.Title = title[0]
		}
	}
	meta.RunCount++
	attempt := SubagentAttempt{
		Delegator: s.delegator,
		ID:        attemptID, RuntimeResult: runtimeResult, Seq: meta.RunCount, Prompt: prompt, Status: "running",
		StartedAt: time.Now().Unix(), TranscriptStart: s.snapshot.TranscriptSeq + 1,
		TranscriptEnd: s.snapshot.TranscriptSeq,
	}
	meta.Attempts = append(meta.Attempts, attempt)
	meta.CurrentAttemptID = attempt.ID
	if runtimeResult {
		return s.saveMetadata(&meta)
	}
	s.snapshot.Subagent = &meta
	return nil
}

// Checkpoint commits transcript and context using the same watermark protocol
// as parent sessions. Callers acknowledge the transcript only after success.
func (s *SubagentSession) Checkpoint(context ctxmgr.ManagerSnapshot, status, result string, usage ...SubagentAttemptUsage) error {
	if s.lock == nil || s.snapshot.Subagent == nil {
		return fmt.Errorf("subagent session is closed")
	}
	candidate := *s.snapshot
	meta := *candidate.Subagent
	meta.Attempts = slices.Clone(meta.Attempts)
	candidate.Subagent = &meta
	attempt := meta.CurrentAttempt()
	if attempt == nil {
		return fmt.Errorf("subagent attempt was not initialized")
	}
	candidate.CaptureContext(context, 0, 0, nil)
	candidate.TranscriptLazy = true
	meta.Status, meta.Result = status, result
	attempt.Status, attempt.Result = status, result
	if status == "running" {
		attempt.EndedAt = 0
	} else if attempt.EndedAt == 0 {
		attempt.EndedAt = time.Now().Unix()
	}
	if len(usage) > 0 {
		attempt.SubagentAttemptUsage = usage[0]
	}
	attempt.TranscriptEnd = candidate.TranscriptBase + len(candidate.Transcript)
	if err := s.saveSnapshot(&candidate); err != nil {
		return err
	}
	s.writeProjection()
	return nil
}

func (s *SubagentSession) Close() error {
	if s.lock == nil {
		return nil
	}
	f := s.lock
	s.lock = nil
	return errors.Join(f.Close(), s.activity.Close())
}

// ReadSubagentMetadata does not load or repair the transcript and is safe for
// observers while another process owns the execution lock.
func ReadSubagentMetadata(parentID, id string) (SubagentInfo, error) {
	root, err := subagentRoot(parentID)
	if err != nil {
		return SubagentInfo{}, err
	}
	if err := validateSubagentID(id); err != nil {
		return SubagentInfo{}, err
	}
	// Resume authorization must read the canonical manifest, never the bounded
	// UI observation cache which intentionally omits authority fields.
	return readSubagentInfoSource(root, parentID, id, false)
}

type subagentHeader struct {
	ID                 string            `json:"id"`
	CWD                string            `json:"cwd"`
	FormatVersion      int               `json:"format_version"`
	Revision           string            `json:"revision"`
	TaskUpdateSequence uint64            `json:"task_update_sequence"`
	CreatedAt          int64             `json:"created_at"`
	UpdatedAt          int64             `json:"updated_at"`
	TranscriptSeq      int               `json:"transcript_seq"`
	Subagent           *SubagentMetadata `json:"subagent"`
}

func readSubagentHeader(path, parentID, id string) (subagentHeader, error) {
	var h subagentHeader
	if err := checkSubagentVisible(filepath.Dir(filepath.Dir(path)), id); err != nil {
		return h, err
	}
	f, err := utilfs.OpenRegularFile(path)
	if err != nil {
		return h, err
	}
	defer cleanup.Close(f)
	return decodeSubagentHeader(f, parentID, id)
}

func decodeSubagentHeader(f io.Reader, parentID, id string) (subagentHeader, error) {
	var h subagentHeader
	decoder := json.NewDecoder(f)
	if err := decoder.Decode(&h); err != nil {
		return h, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return h, fmt.Errorf("unexpected data after subagent manifest")
	}
	if err := checkSnapshotVersion(h.FormatVersion); err != nil {
		return h, err
	}
	if h.Revision == "" || h.ID != id || h.Subagent == nil || h.Subagent.ParentSessionID != parentID || h.TranscriptSeq < 0 {
		return h, fmt.Errorf("invalid subagent snapshot identity or revision")
	}
	meta := h.Subagent
	latestID := ""
	if len(meta.Attempts) > 0 {
		latestID = meta.Attempts[len(meta.Attempts)-1].ID
	}
	if meta.RunCount != len(meta.Attempts) || meta.CurrentAttemptID != latestID {
		return h, fmt.Errorf("task has no complete execution attempt history; create a new task")
	}
	seen := make(map[string]struct{}, len(meta.Attempts))
	for i := range meta.Attempts {
		attempt := &meta.Attempts[i]
		// Both normal and recovered attempts use their one-based position as the cursor.
		if attempt.Seq != i+1 || attempt.ID == "" {
			return h, fmt.Errorf("invalid attempt sequence or identity at position %d", i+1)
		}
		if _, duplicate := seen[attempt.ID]; duplicate {
			return h, fmt.Errorf("ambiguous attempt %q", attempt.ID)
		}
		seen[attempt.ID] = struct{}{}
	}
	return h, nil
}

func validateSubagentIdentity(path, parentID, id, cwd string) error {
	h, err := readSubagentHeader(path, parentID, id)
	if err != nil {
		return err
	}
	if h.CWD != cwd {
		return fmt.Errorf("subagent workspace mismatch")
	}
	return nil
}

// SetGroupID commits a task's demand ownership before model execution. Once
// recorded, another attempt cannot move the task into an unrelated plan.
func (s *SubagentSession) SetGroupID(group string) error {
	if s.lock == nil || s.snapshot.Subagent == nil {
		return fmt.Errorf("subagent session is closed")
	}
	next := *s.snapshot.Subagent
	if err := next.setGroupID(group); err != nil || next.GroupID == s.snapshot.Subagent.GroupID {
		return err
	}
	return s.saveMetadata(&next)
}

func (m *SubagentMetadata) setGroupID(group string) error {
	if group != "" {
		if m.GroupID != "" && m.GroupID != group {
			return fmt.Errorf("cannot change task demand ownership")
		}
		m.GroupID = group
	}
	return nil
}

// SetToolCeiling persists the resolved executor scope; later attempts may only
// narrow it. An empty set grants no tools.
func (s *SubagentSession) SetToolCeiling(names []string) error {
	return s.SetExecutorScope(names, false)
}

// SetExecutorScope saves command restrictions together with the tool ceiling.
func (s *SubagentSession) SetExecutorScope(names []string, inspect bool) error {
	if s.lock == nil || s.snapshot.Subagent == nil {
		return fmt.Errorf("subagent is not open")
	}
	next := *s.snapshot.Subagent
	if err := next.setExecutorScope(names, inspect); err != nil {
		return err
	}
	return s.saveMetadata(&next)
}

func (meta *SubagentMetadata) setExecutorScope(names []string, inspect bool) error {
	if meta.ToolCeiling != nil {
		allowed := map[string]bool{}
		for _, name := range meta.ToolCeiling {
			allowed[name] = true
		}
		for _, name := range names {
			if !allowed[name] {
				return fmt.Errorf("tool %q exceeds saved task ceiling", name)
			}
		}
	}
	if meta.Inspect && !inspect {
		return fmt.Errorf("cannot remove saved inspection restrictions")
	}
	meta.Inspect = inspect
	meta.ToolCeiling = append([]string{}, names...)
	return nil
}

// SetResultInputs records the explicit evidence scope. Restoring an execution
// cannot silently add access to results that were not shared with the task.
func (s *SubagentSession) SetResultInputs(refs []string) error {
	if s.lock == nil || s.snapshot.Subagent == nil {
		return fmt.Errorf("subagent is not open")
	}
	next := *s.snapshot.Subagent
	if err := next.setResultInputs(refs); err != nil {
		return err
	}
	return s.saveMetadata(&next)
}

func (m *SubagentMetadata) setResultInputs(refs []string) error {
	previous := m.ResultInputs
	if previous != nil {
		for _, ref := range refs {
			if !slices.Contains(previous, ref) {
				return fmt.Errorf("cannot expand result inputs on resume; create a new task")
			}
		}
	} else if m.RunCount > 0 && len(refs) > 0 {
		return fmt.Errorf("cannot add previously unshared result inputs on resume; create a new task")
	}
	m.ResultInputs = slices.Clone(refs)
	return nil
}

func (m *SubagentMetadata) applyBackgroundSetup(setup BackgroundSetup) error {
	if err := m.setGroupID(setup.GroupID); err != nil {
		return err
	}
	if err := m.setIsolation(setup.Isolation); err != nil {
		return err
	}
	if err := m.validateWorkspaceKind(setup.WorkspaceKind); err != nil {
		return err
	}
	m.WorkspaceKind = setup.WorkspaceKind
	if m.Isolation == "worktree" {
		if err := m.validateWorkspaceBaseline(m.WorkspaceKind, setup.WorkspaceBase, setup.SourceHead); err != nil {
			return err
		}
		m.WorkspaceBase, m.SourceHead = setup.WorkspaceBase, setup.SourceHead
	}
	if err := m.setExecutorScope(setup.ToolCeiling, setup.Inspect); err != nil {
		return err
	}
	return m.setResultInputs(setup.ResultInputs)
}

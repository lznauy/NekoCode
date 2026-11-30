package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/google/uuid"
	ctxmgr "nekocode/bot/contextmgr"
	"nekocode/bot/provider/types"
	"nekocode/protocol"
	"nekocode/util/filelock"
)

type SubagentAttemptUsage struct {
	Summary         protocol.RunSummary `json:"summary,omitzero"`
	TotalTokens     int                 `json:"total_tokens,omitempty"`
	CacheHitTokens  int                 `json:"cache_hit_tokens,omitempty"`
	CacheMissTokens int                 `json:"cache_miss_tokens,omitempty"`
	ToolUseCount    int                 `json:"tool_use_count,omitempty"`
	DurationMs      int64               `json:"duration_ms,omitempty"`
	ContextTokens   int                 `json:"context_tokens,omitempty"`
	ContextWindow   int                 `json:"context_window,omitempty"`
}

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
	if err := validateID(parentID); err != nil {
		return "", err
	}
	return filepath.Join(dir(), parentID, "subagents"), nil
}

// OpenSubagent acquires the task before loading or repairing its transcript.
// resume=false refuses to overwrite an existing task.
func OpenSubagent(parentID, id, cwd string, resume bool) (*SubagentSession, error) {
	root, err := subagentRoot(parentID)
	if err != nil {
		return nil, err
	}
	if err := validateID(id); err != nil {
		return nil, err
	}
	activity, err := filelock.SessionActivity(filepath.Dir(root), false)
	if err != nil {
		return nil, err
	}
	keepActivity := false
	defer func() {
		if !keepActivity {
			activity.Close()
		}
	}()
	guard, err := lockSubagentManagement(root)
	if err != nil {
		return nil, err
	}
	defer guard.Close()
	if SubagentDeleted(parentID, id) {
		return nil, fmt.Errorf("task was deleted; create a new task")
	}
	sessionRoot, err := openTaskManagementRoot(root)
	if err != nil {
		return nil, err
	}
	defer sessionRoot.Close()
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
	if mode != "shared" && mode != "worktree" {
		return fmt.Errorf("invalid isolation mode")
	}
	saved := s.snapshot.Subagent.Isolation
	if saved == "" {
		saved = "shared"
	}
	if s.snapshot.Subagent.RunCount > 0 && saved != mode {
		return fmt.Errorf("cannot change task isolation on resume")
	}
	s.snapshot.Subagent.Isolation = mode
	return nil
}

// PrepareHeadWorkspace stages foreground worktree metadata for the first engine
// checkpoint. A rejected resume must leave the previous committed attempt intact.
func (s *SubagentSession) PrepareHeadWorkspace(base, head string) error {
	if err := s.validateWorkspaceKind("head"); err != nil {
		return err
	}
	if err := s.validateWorkspaceBaseline("head", base, head); err != nil {
		return err
	}
	meta := s.snapshot.Subagent
	meta.WorkspaceKind, meta.WorkspaceBase, meta.SourceHead = "head", base, head
	return nil
}

// SetWorkspaceKind records how the private workspace was constructed.
func (s *SubagentSession) SetWorkspaceKind(kind string) error {
	if err := s.validateWorkspaceKind(kind); err != nil {
		return err
	}
	meta := s.snapshot.Subagent
	previous := meta.WorkspaceKind
	meta.WorkspaceKind = kind
	if err := s.snapshot.saveAt(s.root); err != nil {
		meta.WorkspaceKind = previous
		return err
	}
	return nil
}

// SetWorkspaceBaseline records immutable Git content identities, never file times.
// These are observational references; they do not authorize worktree operations.
func (s *SubagentSession) SetWorkspaceBaseline(base, head string) error {
	if s.lock == nil || s.snapshot == nil || s.snapshot.Subagent == nil {
		return fmt.Errorf("subagent is not open")
	}
	meta := s.snapshot.Subagent
	if err := s.validateWorkspaceBaseline(meta.WorkspaceKind, base, head); err != nil {
		return err
	}
	oldBase, oldHead := meta.WorkspaceBase, meta.SourceHead
	meta.WorkspaceBase, meta.SourceHead = base, head
	if err := s.snapshot.saveAt(s.root); err != nil {
		meta.WorkspaceBase, meta.SourceHead = oldBase, oldHead
		return err
	}
	return nil
}

func (s *SubagentSession) validateWorkspaceKind(kind string) error {
	if s.lock == nil || s.snapshot == nil || s.snapshot.Subagent == nil {
		return fmt.Errorf("subagent is not open")
	}
	meta := s.snapshot.Subagent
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

func (s *SubagentSession) validateWorkspaceBaseline(kind, base, head string) error {
	valid := func(id string) bool {
		if len(id) != 40 && len(id) != 64 {
			return false
		}
		for _, c := range id {
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return false
			}
		}
		return true
	}
	if !valid(base) || (head != "" && !valid(head)) || (kind == "snapshot" && head == "") {
		return fmt.Errorf("invalid workspace baseline object ID")
	}
	meta := s.snapshot.Subagent
	if meta.Isolation != "worktree" {
		return fmt.Errorf("workspace baseline requires a worktree")
	}
	if meta.WorkspaceBase != "" && (meta.WorkspaceBase != base || meta.SourceHead != head) {
		return fmt.Errorf("cannot change workspace baseline on resume")
	}
	return nil
}

func (s *SubagentSession) Snapshot() *Snapshot { return s.snapshot.Clone() }

// BindExecution checks private history while holding the task's execution lock.
// A missing historical binding cannot be inferred from the current role file.
func (s *SubagentSession) BindExecution(binding string, scope protocol.TaskRoleScope, refs []string) error {
	if s.lock == nil {
		return fmt.Errorf("subagent session is closed")
	}
	m := s.snapshot.Subagent
	if s.snapshot.revision == "" && m.RunCount == 0 && m.ExecutionBinding == "" {
		m.ExecutionBinding = binding
		return nil
	}
	info := infoFromSnapshot(s.snapshot)
	if !info.AllowsRole(scope) {
		return fmt.Errorf("task unavailable in the current role")
	}
	return info.CheckExecutionBinding(binding, refs)
}

// ExpandExecutionBinding records newly approved file access before the tool
// obtains that access. Its output can then survive a crash only under the
// expanded authority. The task writer serializes this with normal checkpoints.
func (s *SubagentSession) ExpandExecutionBinding(binding string) error {
	meta := s.snapshot.Subagent
	if s.lock == nil || meta.Status != "running" {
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
	err := candidate.saveAt(s.root)
	// A directory sync can fail after the manifest was replaced. In that
	// case the new revision is already visible to every other reader.
	if err == nil || candidate.revision != s.snapshot.revision {
		*s.snapshot = candidate
	}
	return err
}

// SetDelegator captures the foreground submission that admitted the next attempt.
func (s *SubagentSession) SetDelegator(actor types.MessageActor) { s.delegator = actor }

func (s *SubagentSession) Begin(profile, prompt string, skills []string, title ...string) error {
	return s.begin(uuid.NewString(), false, profile, prompt, skills, title...)
}

// BeginBackground uses the Runtime-admitted attempt identity and persists its
// result ownership before model execution. Recovery can correlate both stores.
func (s *SubagentSession) BeginBackground(attemptID, profile, prompt string, skills []string, title ...string) error {
	if err := validateID(attemptID); err != nil {
		return err
	}
	if len(attemptID) > 255 {
		return fmt.Errorf("invalid attempt identity")
	}
	return s.begin(attemptID, true, profile, prompt, skills, title...)
}

func (s *SubagentSession) begin(attemptID string, runtimeResult bool, profile, prompt string, skills []string, title ...string) error {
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
	meta := s.snapshot.Subagent
	attempt := meta.CurrentAttempt()
	if attempt == nil {
		return fmt.Errorf("subagent attempt was not initialized")
	}
	s.snapshot.CaptureContext(context, 0, 0, nil)
	s.snapshot.TranscriptLazy = true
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
	attempt.TranscriptEnd = s.snapshot.TranscriptBase + len(s.snapshot.Transcript)
	if err := s.snapshot.saveAt(s.root); err != nil {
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
	if err := validateID(id); err != nil {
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
	f, err := os.Open(path)
	if err != nil {
		return h, err
	}
	defer f.Close()
	if err := json.NewDecoder(f).Decode(&h); err != nil {
		return h, err
	}
	if err := checkSnapshotVersion(h.FormatVersion); err != nil {
		return h, err
	}
	if h.Revision == "" || h.ID != id || h.Subagent == nil || h.Subagent.ParentSessionID != parentID || h.TranscriptSeq < 0 {
		return h, fmt.Errorf("invalid subagent snapshot identity or revision")
	}
	meta := h.Subagent
	if meta.RunCount != len(meta.Attempts) || (meta.RunCount > 0 && meta.CurrentAttempt() == nil) {
		return h, fmt.Errorf("task has no complete execution attempt history; create a new task")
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
	previous := s.snapshot.Subagent.GroupID
	if group == "" || previous == group {
		return nil
	}
	if previous != "" {
		return fmt.Errorf("cannot change task demand ownership")
	}
	s.snapshot.Subagent.GroupID = group
	if err := s.snapshot.saveAt(s.root); err != nil {
		s.snapshot.Subagent.GroupID = previous
		return err
	}
	return nil
}

// SetToolCeiling persists the resolved executor scope; later attempts may only
// narrow it. An empty set grants no tools.
func (s *SubagentSession) SetToolCeiling(names []string) error {
	if s.lock == nil || s.snapshot.Subagent == nil {
		return fmt.Errorf("subagent is not open")
	}
	meta := s.snapshot.Subagent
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
	previous := meta.ToolCeiling
	meta.ToolCeiling = append([]string{}, names...)
	if err := s.snapshot.saveAt(s.root); err != nil {
		meta.ToolCeiling = previous
		return err
	}
	return nil
}

// SetResultInputs records the explicit evidence scope. Restoring an execution
// cannot silently add access to results that were not shared with the task.
func (s *SubagentSession) SetResultInputs(refs []string) error {
	if s.lock == nil || s.snapshot.Subagent == nil {
		return fmt.Errorf("subagent is not open")
	}
	previous := s.snapshot.Subagent.ResultInputs
	if previous != nil {
		for _, ref := range refs {
			if !slices.Contains(previous, ref) {
				return fmt.Errorf("cannot expand result inputs on resume; create a new task")
			}
		}
	} else if s.snapshot.Subagent.RunCount > 0 && len(refs) > 0 {
		return fmt.Errorf("cannot add previously unshared result inputs on resume; create a new task")
	}
	s.snapshot.Subagent.ResultInputs = slices.Clone(refs)
	if err := s.snapshot.saveAt(s.root); err != nil {
		s.snapshot.Subagent.ResultInputs = previous
		return err
	}
	return nil
}

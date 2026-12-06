// Package checkpoint stores per-message file snapshots and restores them on rewind.
package checkpoint

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"nekocode/logger"
	"nekocode/util/fs"
)

const (
	MaxTurnsPerSession = 100
	maxMessageRunes    = 120
)

type ChangeKind string

const (
	ChangeCreated  ChangeKind = "created"
	ChangeModified ChangeKind = "modified"
	ChangeDeleted  ChangeKind = "deleted"
)

type Result struct {
	RewindID    string
	Turn        string
	UserMessage string
	Changes     []RollbackChange
}

type PartialRewindError struct {
	Cause   error
	Changes []RollbackChange
}

func (e *PartialRewindError) Error() string {
	return "checkpoint: rewind rollback was incomplete: " + e.Cause.Error()
}
func (e *PartialRewindError) Unwrap() error { return e.Cause }

type RollbackChange struct {
	Path   string `json:"path"`
	Action string `json:"action"`
}

const (
	RollbackRemovedCreatedFile  = "removed_created_file"
	RollbackRestoredFile        = "restored_previous_file"
	RollbackRestoredDeletedFile = "restored_deleted_file"
)

type FileChange struct {
	Path string
	Kind ChangeKind
}

type TurnInfo struct {
	Turn        string
	UserMessage string
	CreatedAt   time.Time
	Changes     []FileChange
}

type Manager struct {
	mu sync.Mutex

	root          string
	turns         map[string][]string
	next          map[string]int
	activeSession string
	active        manifest
	inFlight      map[string]captureState
	intervening   map[string]repeatCapture
	macKey        []byte
	pending       map[string]map[string]pendingRewind
}

func defaultRoot() string { return fs.NekocodeDataDir("checkpoints") }

func New(root string) *Manager {
	if root == "" {
		root = defaultRoot()
	}
	return &Manager{root: root, turns: make(map[string][]string), next: make(map[string]int), pending: make(map[string]map[string]pendingRewind)}
}

// Activate installs the persisted turn index for a session. It does not begin
// a new turn; Begin is called only when the agent handles user input.
func (m *Manager) Activate(session string, turns []string, next int) error {
	return m.ActivateForWrite(session, turns, next)
}

// ActivateForWrite reports recovery errors before callers persist session
// metadata or start new work. A new session may have no checkpoint directory.
func (m *Manager) ActivateForWrite(session string, turns []string, next int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !validSessionID(session) {
		return fmt.Errorf("checkpoint: invalid session %q", session)
	}
	cleaned := cleanTurns(turns)
	if highest := highestTurn(cleaned); next < highest {
		next = highest
	}
	if err := m.ensureRecovered(session); err != nil {
		return err
	}
	if err := m.recoverNewTurnsLocked(session, m.existingTurns(session, cleaned), next); err != nil {
		return err
	}
	m.activeSession = ""
	m.active = manifest{}
	m.inFlight = nil
	m.intervening = nil
	return nil
}

// RecoverNewTurns merges anchors committed by a previous writer before it
// saved the conversation. The caller holds the session writer lease.
func (m *Manager) RecoverNewTurns(session string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !validSessionID(session) {
		return fmt.Errorf("checkpoint: invalid session %q", session)
	}
	return m.recoverNewTurnsLocked(session, m.turns[session], m.next[session])
}

func (m *Manager) recoverNewTurnsLocked(session string, turns []string, next int) error {
	// The turn manifest and workspace edits may have reached disk before the
	// session saved its next-turn counter. Recover only authenticated anchors.
	entries, err := os.ReadDir(m.sessionDir(session))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	highest := next
	var recovered []int
	for _, e := range entries {
		n, err := strconv.Atoi(e.Name())
		if err != nil || !e.IsDir() || n <= next || strconv.Itoa(n) != e.Name() {
			continue
		}
		highest = max(highest, n)
		mf, err := m.readManifest(m.turnDir(session, e.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue // An interrupted creation can leave only the reserved directory.
		}
		if err != nil {
			return err
		}
		if err := validateManifest(mf, session, e.Name()); err != nil {
			return err
		}
		recovered = append(recovered, n)
	}
	m.next[session] = highest
	sort.Ints(recovered)
	for _, n := range recovered {
		turns = append(turns, strconv.Itoa(n))
	}
	m.turns[session] = turns
	return nil
}

// ActivateView installs the last saved index for a reader while a writer owns
// this session. It never performs rewind recovery or touches workspace files.
func (m *Manager) ActivateView(session string, turns []string, next int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.activeSession = ""
	m.active = manifest{}
	m.inFlight = nil
	m.intervening = nil
	if !validSessionID(session) {
		return
	}
	m.turns[session] = cleanTurns(turns)
	m.next[session] = max(next, highestTurn(m.turns[session]))
}

// BeginMessage starts a checkpoint anchored to a display-safe preview of the
// originating user message. Shared-session callers reconcile RecoveryPaths
// under their workspace reservation and hold the session writer through BeginMessage.
func (m *Manager) BeginMessage(session, userMessage string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.beginMessage(session, userMessage)
}

func (m *Manager) beginMessage(session, userMessage string) (string, error) {
	if !validSessionID(session) {
		return "", fmt.Errorf("checkpoint: invalid session %q", session)
	}
	if err := m.ensureRecovered(session); err != nil {
		return "", err
	}
	if m.activeSession != "" || m.active.Turn != "" {
		return "", fmt.Errorf("checkpoint: turn %s is still active for session %s", m.active.Turn, m.activeSession)
	}
	if err := secureDir(m.root); err != nil {
		return "", fmt.Errorf("checkpoint: secure root: %w", err)
	}
	sessionDir := m.sessionDir(session)
	if err := secureDir(sessionDir); err != nil {
		return "", fmt.Errorf("checkpoint: secure session: %w", err)
	}
	if m.next[session] == math.MaxInt {
		return "", fmt.Errorf("checkpoint: turn numbers exhausted")
	}
	number := m.next[session] + 1
	turn := strconv.Itoa(number)
	dir := m.turnDir(session, turn)
	// A second manager may reserve the same number after activation.
	// Never replace an existing anchor or an interrupted creation.
	if err := os.Mkdir(dir, 0700); err != nil {
		return "", fmt.Errorf("checkpoint: reserve turn %s: %w", turn, err)
	}
	next := manifest{Session: session, Turn: turn, UserMessage: messagePreview(userMessage), CreatedAt: time.Now()}
	if err := m.writeManifest(dir, next); err != nil {
		_ = os.Remove(dir) // only removes a still-empty reservation
		return "", fmt.Errorf("checkpoint: write turn: %w", err)
	}
	if err := syncPath(sessionDir); err != nil {
		return "", fmt.Errorf("checkpoint: persist turn directory: %w", err)
	}
	m.next[session] = number
	m.activeSession = session
	m.active = next
	m.inFlight = make(map[string]captureState)
	m.intervening = make(map[string]repeatCapture)
	m.turns[session] = append(m.turns[session], turn)
	return turn, nil
}

// Finish closes the active turn and retains the latest one hundred complete
// user-message anchors. Empty turns remain useful rewind points because later
// file changes can still be restored to the state before that message.
func (m *Manager) Finish(session string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.finish(session)
}

func (m *Manager) finish(session string) error {
	if m.activeSession == "" || m.active.Turn == "" {
		return nil
	}
	if m.activeSession != session {
		return fmt.Errorf("checkpoint: active session is %q, not %q", m.activeSession, session)
	}
	if len(m.inFlight) > 0 {
		return fmt.Errorf("checkpoint: cannot finish while file tools are running")
	}
	// The anchor is complete before retention cleanup begins. Clear it first so
	// a failed best-effort prune cannot permanently block the next message.
	m.activeSession = ""
	m.active = manifest{}
	m.inFlight = nil
	m.intervening = nil
	turns := m.turns[session]
	for len(turns) > MaxTurnsPerSession {
		oldest := turns[0]
		if err := os.RemoveAll(m.turnDir(session, oldest)); err != nil {
			m.turns[session] = append([]string(nil), turns...)
			logger.Log("checkpoint: defer pruning turn %s: %v", oldest, err)
			return nil
		}
		turns = turns[1:]
		m.turns[session] = append([]string(nil), turns...)
	}
	m.turns[session] = append([]string(nil), turns...)
	return nil
}

// RotateMessage closes the current message anchor and opens the next one. It
// is used when steering adds another user message inside a running agent call.
func (m *Manager) RotateMessage(userMessage string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeSession == "" || m.active.Turn == "" {
		return fmt.Errorf("checkpoint: cannot rotate without an active message")
	}
	session := m.activeSession
	previous := m.active
	finishErr := m.finish(session)
	if m.activeSession != "" {
		return finishErr
	}
	if _, err := m.beginMessage(session, userMessage); err != nil {
		// The previous manifest remains valid and indexed after Finish. Restore
		// it as the active safety net so later file tools cannot run untracked.
		m.activeSession = session
		m.active = previous
		m.inFlight = make(map[string]captureState)
		m.intervening = make(map[string]repeatCapture)
		return errors.Join(finishErr, err)
	}
	return finishErr
}

type captureState struct {
	count   int
	parents []removedDirectory
}

// A repeat edit starting from another writer's bytes invalidates the previous
// result on disk. Restore it only when the tool made no change.
type repeatCapture struct {
	observed     fileVersion
	previous     fileVersion
	parentObject string
}

// Capture records path's state once for the active turn. A capture failure is
// returned to the executor so a write cannot proceed without a rewind point.
func (m *Manager) Capture(path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeSession == "" || m.active.Turn == "" {
		return nil
	}
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		return fmt.Errorf("checkpoint: path must be absolute: %s", path)
	}
	parent, err := fs.CanonicalPath(filepath.Dir(path))
	if err != nil {
		return err
	}
	object, ancestor, err := parentIdentity(parent)
	if err != nil {
		return err
	}
	pending := m.inFlight[path]
	if pending.count == 0 && object != "" {
		pending.parents, err = snapshotParentDirectories(parent)
		if err != nil {
			return err
		}
	}
	pending.count++
	for i := range m.active.Entries {
		entry := &m.active.Entries[i]
		if entry.Path == path {
			if entry.Parent != parent {
				return fmt.Errorf("checkpoint: parent directory changed for %s", path)
			}
			if pending.count == 1 {
				if entry.After == nil {
					return fmt.Errorf("checkpoint: previous edit of %s was not finalized; finish this turn before editing again", path)
				}
				version, err := currentVersion(path)
				if err != nil {
					return err
				}
				delete(m.intervening, path)
				if version != *entry.After || entry.ParentObject != object || entry.Ancestor != ancestor {
					previous := entry.After
					entry.After = nil
					if err := m.writeManifest(m.activeDir(), m.active); err != nil {
						entry.After = previous
						return err
					}
					m.intervening[path] = repeatCapture{observed: version, previous: *previous, parentObject: object}
				}
			}
			m.inFlight[path] = pending
			return nil
		}
	}

	entry := entry{Path: path, Parent: parent, BeforeParentObject: object, BeforeAncestor: ancestor, Before: "absent"}
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		entry.Change = ChangeCreated
	case err != nil:
		return fmt.Errorf("checkpoint: inspect %s: %w", path, err)
	case !info.Mode().IsRegular():
		return fmt.Errorf("checkpoint: unsupported non-file target %s", path)
	default:
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return fmt.Errorf("checkpoint: read %s: %w", path, readErr)
		}
		entry.Before = "file"
		entry.Change = ChangeModified
		entry.Mode = uint32(info.Mode().Perm())
		entry.Snapshot = snapshotName(path)
		entry.Digest = contentDigest(data)
		if err := writePrivateFile(filepath.Join(m.activeDir(), entry.Snapshot), data); err != nil {
			return fmt.Errorf("checkpoint: snapshot %s: %w", path, err)
		}
		if err := syncPath(filepath.Join(m.activeDir(), entry.Snapshot)); err != nil {
			return fmt.Errorf("checkpoint: sync snapshot %s: %w", path, err)
		}
	}

	m.active.Entries = append(m.active.Entries, entry)
	if err := m.writeManifest(m.activeDir(), m.active); err != nil {
		m.active.Entries = m.active.Entries[:len(m.active.Entries)-1]
		if entry.Snapshot != "" {
			_ = os.Remove(filepath.Join(m.activeDir(), entry.Snapshot))
		}
		return fmt.Errorf("checkpoint: update manifest: %w", err)
	}
	m.inFlight[path] = pending
	return nil
}

// Finalize records the observed change kind and removes no-op captures.
func (m *Manager) Finalize(path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.activeSession == "" || m.active.Turn == "" {
		return nil
	}
	path = filepath.Clean(path)
	pending := m.inFlight[path]
	if pending.count > 1 {
		pending.count--
		m.inFlight[path] = pending
		return nil
	} else {
		delete(m.inFlight, path)
	}
	for i := range m.active.Entries {
		entry := &m.active.Entries[i]
		if entry.Path != path {
			continue
		}
		parent, err := fs.CanonicalPath(filepath.Dir(path))
		if err != nil {
			return err
		}
		if parent != entry.Parent {
			return fmt.Errorf("checkpoint: parent directory changed for %s", path)
		}
		object, ancestor, err := parentIdentity(parent)
		if err != nil {
			return err
		}
		external, interleaved := m.intervening[path]
		startObject := entry.BeforeParentObject
		if interleaved {
			startObject = external.parentObject
		} else if entry.After != nil {
			startObject = entry.ParentObject
		}
		// Creating or removing a last file can create or remove its parent.
		// Replacing one existing directory with another is a separate edit.
		if startObject != "" && object != "" && startObject != object {
			return fmt.Errorf("checkpoint: parent directory changed for %s", path)
		}
		changed, kind, version, err := m.changed(*entry)
		if err != nil {
			return err
		}
		if interleaved && external.observed == version {
			// A stale edit was refused. Never claim the other writer's version.
			entry.After = &external.previous
			if err := m.writeManifest(m.activeDir(), m.active); err != nil {
				entry.After = nil
				return err
			}
			delete(m.intervening, path)
			return nil
		}
		if changed && entry.Change == kind && entry.After != nil && *entry.After == version && entry.ParentObject == object && entry.Ancestor == ancestor && !interleaved {
			return nil
		}
		if !changed && !interleaved && !entry.Interleaved {
			next := m.active
			next.Entries = append(m.active.Entries[:i:i], m.active.Entries[i+1:]...)
			if err := m.writeManifest(m.activeDir(), next); err != nil {
				return err
			}
			m.active.Entries = next.Entries
			delete(m.intervening, path)
			if entry.Snapshot != "" {
				_ = os.Remove(filepath.Join(m.activeDir(), entry.Snapshot))
			}
			return nil
		}
		removed := entry.RemovedParents
		if startObject != "" && object == "" {
			// Bind the removed chain to the same surviving ancestor observed
			// before the mutation, including its original access modes.
			idx := slices.IndexFunc(pending.parents, func(dir removedDirectory) bool { return dir.directoryAnchor == ancestor })
			if idx < 1 {
				return fmt.Errorf("checkpoint: surviving ancestor changed for %s", path)
			}
			removed = pending.parents[:idx]
		} else if object != "" {
			removed = nil
		}
		previous := *entry
		entry.RemovedParents = removed
		entry.After = &version
		entry.ParentObject = object
		entry.Ancestor = ancestor
		entry.Interleaved = interleaved || entry.Interleaved
		if kind != "" {
			entry.Change = kind
		}
		if err := m.writeManifest(m.activeDir(), m.active); err != nil {
			*entry = previous
			return err
		}
		delete(m.intervening, path)
		return nil
	}
	return nil
}

func (m *Manager) Index(session string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.turns[session]...)
}

func (m *Manager) Next(session string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.next[session]
}

// History returns user-message checkpoints newest first.
func (m *Manager) History(session string) ([]TurnInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.ensureRecovered(session); err != nil {
		return nil, err
	}
	m.turns[session] = m.existingTurns(session, m.turns[session])
	return m.historyLocked(session)
}

// VisibleHistory lists checkpoint information without recovering or modifying
// another writer's journal. Recovery runs under the session writer lease.
func (m *Manager) VisibleHistory(session string) ([]TurnInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.historyLocked(session)
}

func (m *Manager) historyLocked(session string) ([]TurnInfo, error) {
	turns := m.turns[session]
	history := make([]TurnInfo, 0, len(turns))
	for i := len(turns) - 1; i >= 0; i-- {
		mf, err := m.readManifest(m.turnDir(session, turns[i]))
		// A writer can temporarily move this anchor into rewind staging.
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := validateManifest(mf, session, turns[i]); err != nil {
			return nil, err
		}
		info := TurnInfo{
			Turn: mf.Turn, UserMessage: messagePreview(mf.UserMessage), CreatedAt: mf.CreatedAt,
			Changes: make([]FileChange, 0, len(mf.Entries)),
		}
		for _, item := range mf.Entries {
			info.Changes = append(info.Changes, FileChange{Path: item.Path, Kind: item.Change})
		}
		history = append(history, info)
	}
	return history, nil
}

func messagePreview(message string) string {
	var preview strings.Builder
	preview.Grow(min(len(message), maxMessageRunes))
	runeCount := 0
	pendingSpace := false
	truncated := false
	for _, r := range message {
		if unicode.IsSpace(r) {
			pendingSpace = runeCount > 0
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		if pendingSpace {
			if runeCount == maxMessageRunes {
				truncated = true
				break
			}
			preview.WriteByte(' ')
			runeCount++
			pendingSpace = false
		}
		if runeCount == maxMessageRunes {
			truncated = true
			break
		}
		preview.WriteRune(r)
		runeCount++
	}
	if !truncated {
		return preview.String()
	}
	runes := []rune(preview.String())
	return string(runes[:maxMessageRunes-1]) + "…"
}

func (m *Manager) Delete(session string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !validSessionID(session) {
		return fmt.Errorf("checkpoint: invalid session %q", session)
	}
	if err := os.RemoveAll(m.sessionDir(session)); err != nil {
		return err
	}
	delete(m.turns, session)
	delete(m.next, session)
	delete(m.pending, session)
	if m.activeSession == session {
		m.activeSession = ""
		m.active = manifest{}
		m.inFlight = nil
		m.intervening = nil
	}
	return nil
}

func (m *Manager) activeDir() string { return m.turnDir(m.activeSession, m.active.Turn) }

func (m *Manager) turnDir(session, turn string) string {
	return filepath.Join(m.sessionDir(session), turn)
}

func (m *Manager) existingTurns(session string, turns []string) []string {
	existing := make([]string, 0, len(turns))
	for _, turn := range turns {
		_, err := os.Stat(filepath.Join(m.turnDir(session, turn), manifestName))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		// Retain unreadable entries so History and Rewind can report the error.
		existing = append(existing, turn)
	}
	return existing
}

func validSessionID(session string) bool {
	return fs.ValidateSessionID(session) == nil
}

// Keep the directories used by earlier releases. The tilde in an encoded
// name cannot appear in a legacy ID, so both namespaces remain disjoint.
func (m *Manager) sessionDir(session string) string {
	if validID(session) && filepath.IsLocal(session) {
		legacy := filepath.Join(m.root, session)
		if !strings.EqualFold(strings.TrimRight(session, " ."), macKeyName) {
			return legacy
		}
		// A case-sensitive filesystem may already contain a distinct directory.
		if session != macKeyName {
			if info, err := os.Lstat(legacy); err == nil && info.IsDir() {
				key, err := os.Lstat(filepath.Join(m.root, macKeyName))
				if errors.Is(err, os.ErrNotExist) || (err == nil && !os.SameFile(info, key)) {
					return legacy
				}
			}
		}
	}
	return filepath.Join(m.root, fmt.Sprintf("session~%x", sha256.Sum256([]byte(session))))
}

func validID(value string) bool {
	if value == "" || value == "." || value == ".." || filepath.Base(value) != value {
		return false
	}
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			continue
		}
		return false
	}
	return true
}

func cleanTurns(turns []string) []string {
	out := make([]string, 0, len(turns))
	for _, turn := range turns {
		if validID(turn) && !slices.Contains(out, turn) {
			out = append(out, turn)
		}
	}
	return out
}

func highestTurn(turns []string) int {
	highest := 0
	for _, turn := range turns {
		if value, err := strconv.Atoi(turn); err == nil && value > highest {
			highest = value
		}
	}
	return highest
}

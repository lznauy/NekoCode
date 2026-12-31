package session

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/contextmgr/token"
	"nekocode/agent/policy/ledger"
	"nekocode/internal/cleanup"
	"nekocode/internal/filelock"
	"nekocode/internal/fs"
	logger "nekocode/internal/logging"
	"nekocode/protocol"
	"nekocode/provider/types"
)

type Goal struct {
	PreservedFiles     []protocol.PreservedFile `json:"preserved_files,omitempty"`
	Proposal           string                   `json:"proposal,omitempty"`
	RecentObservations []string                 `json:"recent_observations,omitempty"`
	PendingFrom        string                   `json:"pending_from,omitempty"`
	Objective          string                   `json:"objective"`
	Criteria           string                   `json:"criteria,omitempty"`
	Status             string                   `json:"status"`
	CheckTest          string                   `json:"check_test,omitempty"`
	Check              string                   `json:"check,omitempty"`
	Delegated          bool                     `json:"delegated,omitempty"`
	Attempts           int                      `json:"attempts,omitempty"`
	Evidence           string                   `json:"evidence,omitempty"`
}

type Snapshot struct {
	// Keep the display name immediately after the disk revision for bounded list reads.
	Name        string             `json:"name"`
	ContextRole types.RoleIdentity `json:"context_role,omitzero"`
	MixedRoles  bool               `json:"mixed_roles,omitempty"`
	RoleTodos   ctxmgr.RoleTodos   `json:"role_todos,omitempty"`
	// Empty until the first manifest commit.
	revision string

	Goal               *Goal               `json:"goal,omitempty"`
	TodoGroup          string              `json:"todo_group,omitempty"`
	SequentialPlans    map[string]bool     `json:"sequential_plans,omitempty"`
	TodoPlans          ctxmgr.TodoPlans    `json:"todo_plans,omitempty"`
	Todos              []protocol.TodoItem `json:"todos,omitempty"`
	TaskUpdateSequence uint64              `json:"task_update_sequence,omitempty"`
	InteractionMode    string              `json:"interaction_mode,omitempty"`
	Subagent           *SubagentMetadata   `json:"subagent,omitempty"`
	ForkedFrom         string              `json:"forked_from,omitempty"`
	ForkedAtSeq        int                 `json:"forked_at_seq,omitempty"`

	FormatVersion int    `json:"format_version"`
	ID            string `json:"id"`
	CWD           string `json:"cwd"`
	CreatedAt     int64  `json:"created_at"`
	UpdatedAt     int64  `json:"updated_at"`

	SystemPrompt           string          `json:"system_prompt"`
	Skills                 string          `json:"skills"`
	Memory                 string          `json:"memory"`
	Archive                string          `json:"archive"`
	CompactionBlob         string          `json:"compaction_blob,omitempty"`
	UserRequests           []string        `json:"user_requests,omitempty"`
	Messages               []types.Message `json:"-"`
	Transcript             []types.Message `json:"-"`
	TranscriptBase         int             `json:"-"`
	TranscriptLazy         bool            `json:"-"`
	history                *HistoryStore
	TranscriptSeq          int `json:"transcript_seq,omitempty"`
	CommittedTranscriptSeq int `json:"-"`

	ContextWindow    int `json:"context_window"`
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TrackerPrompt    int `json:"tracker_prompt_tokens,omitempty"`
	TrackerNewTokens int `json:"tracker_new_tokens,omitempty"`
	CacheHitTokens   int `json:"cache_hit_tokens,omitempty"`
	CacheMissTokens  int `json:"cache_miss_tokens,omitempty"`
	SubCount         int `json:"sub_count,omitempty"`
	SubTokens        int `json:"sub_tokens,omitempty"`
	SubCacheHit      int `json:"sub_cache_hit,omitempty"`
	SubCacheMiss     int `json:"sub_cache_miss,omitempty"`

	LoadedSkills    []string        `json:"loaded_skills"`
	CheckpointTurns []string        `json:"checkpoint_turns,omitempty"`
	CheckpointNext  int             `json:"checkpoint_next,omitempty"`
	Ledger          ledger.Snapshot `json:"ledger"`

	// Last request's cache-relevant head (static instructions, tools, and
	// history prefix). Restoring it lets the next process attribute its first
	// cache miss to a real prefix or history change instead of cold-start or
	// tail/provider.
	PrefixSystemHash   string `json:"prefix_system_hash,omitempty"`
	PrefixToolsHash    string `json:"prefix_tools_hash,omitempty"`
	PrefixHistoryHash  string `json:"prefix_history_hash,omitempty"`
	PrefixHistoryCount int    `json:"prefix_history_count,omitempty"`

	// PrefixTurn is the last turn's cache summary (one slot, no history), kept
	// so /context still shows the previous turn right after a reload.
	PrefixTurn *ctxmgr.PrefixTurnStats `json:"prefix_turn,omitempty"`

	// Archive bookkeeping: how many compactions produced the restored archive
	// and how many messages they trimmed. Cumulative, like the cache counters.
	CompactCount int `json:"compact_count,omitempty"`
	TrimCount    int `json:"trim_count,omitempty"`
}

type Meta struct {
	Name              string `json:"name,omitempty"`
	ID                string `json:"id"`
	CWD               string `json:"cwd"`
	CreatedAt         int64  `json:"created_at"`
	UpdatedAt         int64  `json:"updated_at"`
	MsgCount          int    `json:"msg_count"`
	ForkedFrom        string `json:"forked_from,omitempty"`
	ForkSourceDeleted bool   `json:"fork_source_deleted,omitempty"`
}

func dir() string {
	return filepath.Join(fs.NekocodeHome(), "sessions")
}

// Independent hosts can observe the same clock tick. Keep the sortable time
// prefix, but never rely on timestamp resolution to isolate session writers.
func newSessionID(now time.Time) string {
	return fmt.Sprintf("%s-%09d-%s", now.UTC().Format("20060102T150405"), now.Nanosecond(), rand.Text()[:10])
}

func newSnapshot(cwd string) *Snapshot {
	now := time.Now()
	return &Snapshot{
		FormatVersion: currentSnapshotVersion,
		ID:            newSessionID(now),
		CWD:           cwd,
		CreatedAt:     now.Unix(),
		UpdatedAt:     now.Unix(),
	}
}

const currentSnapshotVersion = 4

type messageRef struct {
	Slot   int    `json:"slot"`
	Count  int    `json:"count"`
	Digest string `json:"sha256"`
}

type snapshotHeader struct {
	Revision      string     `json:"revision,omitempty"`
	Name          string     `json:"name"`
	FormatVersion int        `json:"format_version"`
	UpdatedAt     int64      `json:"updated_at"`
	Messages      messageRef `json:"messages"`
}

type diskSnapshot struct {
	Revision string `json:"revision,omitempty"`
	*Snapshot
	Messages messageRef `json:"messages"`
}

func (d diskSnapshot) header() snapshotHeader {
	return snapshotHeader{Revision: d.Revision, Name: d.Name, FormatVersion: d.FormatVersion, UpdatedAt: d.UpdatedAt, Messages: d.Messages}
}

func checkSnapshotVersion(version int) error {
	if version == 3 {
		return &protocol.SessionError{Code: protocol.SessionIncompatible, Cause: errors.New("unsupported session format v3; export the conversation with nekocode-headless session export SESSION_ID")}
	}
	if version != currentSnapshotVersion {
		return &protocol.SessionError{Code: protocol.SessionIncompatible, Cause: fmt.Errorf("unsupported session format v%d (expected v%d)", version, currentSnapshotVersion)}
	}
	return nil
}

func (header snapshotHeader) validate() error {
	if err := checkSnapshotVersion(header.FormatVersion); err != nil {
		return err
	}
	if header.Revision == "" {
		return errors.New("missing session revision")
	}
	return header.Messages.validate()
}

func (ref messageRef) validate() error {
	if digest, err := hex.DecodeString(ref.Digest); err != nil || len(digest) != sha256.Size || ref.Slot < 0 || ref.Slot > 1 || ref.Count < 0 {
		return errors.New("invalid session messages reference")
	}
	return nil
}

func messagesPath(dir string, slot int) string {
	return filepath.Join(dir, fmt.Sprintf("messages.%d.json", slot))
}

// Session JSON has no fixed size limit, but every snapshot component must
// be a regular file. Rooted callers retain their directory boundary.
func readSessionFile(root *os.Root, path string) ([]byte, error) {
	var file *os.File
	var err error
	if root == nil {
		file, err = fs.OpenRegularFile(path)
	} else {
		file, err = fs.OpenRegularFileAt(root, path)
	}
	if err != nil {
		return nil, err
	}
	defer cleanup.Close(file)
	return io.ReadAll(file)
}

// Load, rename and backup verify the exact slot bytes named by the manifest.
func readMessageSlot(root *os.Root, dir string, ref messageRef) ([]types.Message, []byte, error) {
	data, err := readSessionFile(root, messagesPath(dir, ref.Slot))
	if err != nil {
		return nil, nil, fmt.Errorf("read session messages: %w", err)
	}
	messages, err := decodeMessageSlot(data, ref)
	if err != nil {
		return nil, nil, err
	}
	return messages, data, nil
}

func decodeMessageSlot(data []byte, ref messageRef) ([]types.Message, error) {
	digest := sha256.Sum256(data)
	if ref.Digest != hex.EncodeToString(digest[:]) {
		return nil, fmt.Errorf("session messages digest mismatch")
	}
	var messages []types.Message
	if err := json.Unmarshal(data, &messages); err != nil {
		return nil, fmt.Errorf("decode session messages: %w", err)
	}
	if len(messages) != ref.Count {
		return nil, fmt.Errorf("session messages count mismatch: got %d, want %d", len(messages), ref.Count)
	}
	return messages, nil
}

// Both manifests have already been validated. Files from our encoder normally
// match byte for byte; a rename or external reformat may reorder object keys.
func sameJSON(a, b []byte) (bool, error) {
	if bytes.Equal(a, b) {
		return true, nil
	}
	var av, bv map[string]any
	if err := decodeSessionJSON(a, &av); err != nil {
		return false, err
	}
	if err := decodeSessionJSON(b, &bv); err != nil {
		return false, err
	}
	// Older v4 writers omitted empty names. A no-op save must keep the revision.
	for _, fields := range []map[string]any{av, bv} {
		if fields["name"] == "" {
			delete(fields, "name")
		}
	}
	return reflect.DeepEqual(av, bv), nil
}

// Decode one complete JSON document while keeping numeric tool arguments exact.
func decodeSessionJSON(data []byte, dst any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	if len(bytes.Trim(data[decoder.InputOffset():], " \t\r\n")) != 0 {
		return errors.New("unexpected data after session manifest")
	}
	return nil
}

func load(id string) (*Snapshot, error) { return loadMode(id, false) }

func loadMode(id string, lazy bool) (*Snapshot, error) {
	return loadModeContext(context.Background(), id, lazy)
}

func loadModeContext(ctx context.Context, id string, lazy bool) (*Snapshot, error) {
	unlock, err := lockSessionContext(ctx, id)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return readSnapshotAt(ctx, dir(), id, lazy)
}

func loadModeAt(root, id string, lazy bool) (*Snapshot, error) {
	return readSnapshotAt(context.Background(), root, id, lazy)
}

func decodeManifest(data []byte, id string) (diskSnapshot, error) {
	stored := diskSnapshot{Snapshot: &Snapshot{}, Messages: messageRef{Slot: -1, Count: -1}}
	// Retired fields belong only to the decoder. Other unknown keys still fail.
	input := struct {
		*diskSnapshot
		Harness json.RawMessage `json:"harness"`
		Goal    *struct {
			Goal
			LastObservation string `json:"last_observation"`
		} `json:"goal"`
	}{diskSnapshot: &stored}
	if err := decodeSessionJSON(data, &input); err != nil {
		if stored.FormatVersion != currentSnapshotVersion && json.Valid(data) {
			return diskSnapshot{}, checkSnapshotVersion(stored.FormatVersion)
		}
		return diskSnapshot{}, err
	}
	if stored.ID != id {
		return diskSnapshot{}, fmt.Errorf("session id mismatch: requested %q, file contains %q", id, stored.ID)
	}
	if err := stored.header().validate(); err != nil {
		return diskSnapshot{}, err
	}
	if stored.TranscriptSeq < 0 {
		return diskSnapshot{}, fmt.Errorf("invalid negative transcript watermark %d", stored.TranscriptSeq)
	}
	if g := input.Goal; g != nil {
		if len(g.RecentObservations) == 0 && g.LastObservation != "" {
			g.RecentObservations = []string{g.LastObservation}
		}
		stored.Goal = &g.Goal
	}
	stored.revision = stored.Revision
	return stored, nil
}

func readSnapshotAt(ctx context.Context, root, id string, lazy bool) (*Snapshot, error) {
	if err := fs.ValidateSessionComponent(id); err != nil {
		return nil, err
	}
	path := filepath.Join(root, id, "session.json")
	data, err := readSessionFile(nil, path)
	if err != nil {
		return nil, err
	}
	stored, err := decodeManifest(data, id)
	if err != nil {
		return nil, err
	}
	snapshot := stored.Snapshot
	snapshot.Messages, _, err = readMessageSlot(nil, filepath.Dir(path), stored.Messages)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(path, 0o600)
	persistedSeq := snapshot.TranscriptSeq
	snapshot.CommittedTranscriptSeq = persistedSeq
	snapshot.history = newHistoryStore(filepath.Dir(path))
	if lazy {
		count, err := snapshot.history.countContext(ctx, persistedSeq, true)
		if err != nil {
			return nil, fmt.Errorf("load history: %w", err)
		}
		if count > persistedSeq {
			tail, err := snapshot.history.ReadRange(persistedSeq+1, count)
			if err != nil {
				return nil, err
			}
			snapshot.Messages = append(snapshot.Messages, tail...)
		}
		snapshot.TranscriptBase = count
		snapshot.TranscriptLazy = true
		snapshot.TranscriptSeq = count
	} else {
		transcript, err := readTranscript(ctx, filepath.Dir(path), persistedSeq)
		if err != nil {
			return nil, fmt.Errorf("load transcript: %w", err)
		}
		if persistedSeq < len(transcript) {
			snapshot.Messages = append(snapshot.Messages, transcript[persistedSeq:]...)
		}
		snapshot.Transcript = transcript
		snapshot.TranscriptSeq = len(transcript)
	}
	return snapshot, nil
}

// Deletion holds a session against new schedulers and subagents while its
// directory and separately stored attachments are removed.
type Deletion struct {
	id    string
	lease *os.File
}

func BeginDeletion(id string) (*Deletion, error) {
	if err := fs.ValidateSessionID(id); err != nil {
		return nil, err
	}
	lease, err := filelock.SessionActivity(filepath.Join(dir(), id), true)
	if err != nil {
		return nil, err
	}
	// Session IDs are exact application identifiers even on volumes that
	// accept several spellings for the same directory. Reject an alias
	// before the bot closes the session or stages its other resources.
	target := filepath.Join(dir(), id)
	if _, err := os.Lstat(target); err == nil {
		entries, err := os.ReadDir(dir())
		if err != nil {
			_ = lease.Close()
			return nil, err
		}
		i := sort.Search(len(entries), func(i int) bool { return entries[i].Name() >= id })
		if i == len(entries) || entries[i].Name() != id {
			_ = lease.Close()
			return nil, fmt.Errorf("session %q: %w", id, os.ErrNotExist)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		_ = lease.Close()
		return nil, err
	}
	return &Deletion{id: id, lease: lease}, nil
}

func (d *Deletion) Close() error { return d.lease.Close() }

func (d *Deletion) Remove() error {
	unlock, err := lockSession(d.id)
	if err != nil {
		return err
	}
	defer unlock()
	target := filepath.Join(dir(), d.id)
	if _, err := os.Lstat(target); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	rollback := func(cause error) error {
		return errors.Join(cause, d.lease.Truncate(0), d.lease.Sync())
	}
	// A worker arriving after a completed deletion must not recreate the tree.
	// Commit the tombstone before removal so it survives a crash between steps.
	if _, err = d.lease.WriteAt([]byte{1}, 0); err != nil {
		return rollback(err)
	}
	if err = d.lease.Sync(); err != nil {
		return rollback(err)
	}
	if err = os.RemoveAll(target); err != nil {
		return rollback(err)
	}
	return nil
}

func deleteSnapshot(id string) error {
	d, err := BeginDeletion(id)
	if err != nil {
		return err
	}
	defer cleanup.Close(d)
	return d.Remove()
}

// Keep the lock outside the disposable session directory. Fixed buckets bound
// lock-file growth as sessions are created, probed and deleted.
func lockSession(id string) (func(), error) {
	return lockSessionContext(context.Background(), id)
}

func lockSessionContext(ctx context.Context, id string) (func(), error) {
	if err := fs.ValidateSessionID(id); err != nil {
		return nil, err
	}
	key := sha256.Sum256([]byte(strings.ToLower(id)))
	return filelock.AcquireContext(ctx, filepath.Join(fs.NekocodeDataDir("locks"), fmt.Sprintf("session-%02x.lock", key[0])))
}

// ErrSessionConflict means another writer changed or deleted the session
// since this snapshot was obtained. Reload before attempting another save.
var ErrSessionConflict = protocol.ErrSessionWriteConflict

// readBase checks identity before either transcript or active messages change.
// The caller holds the session lock (the task execution lock for subagents).
func (s *Snapshot) readBase(path string) ([]byte, snapshotHeader, error) {
	var header snapshotHeader
	data, err := readSessionFile(nil, path)
	if err != nil {
		// The journal can still be appended while the manifest is temporarily
		// missing or blocked. Only its last writer can use the durable header.
		if !errors.Is(err, os.ErrNotExist) {
			if info, statErr := os.Lstat(path); statErr != nil || !info.IsDir() {
				return nil, header, err
			}
		}
		fence, fenceErr := readSessionFile(nil, filepath.Join(filepath.Dir(path), commitHeaderName))
		switch {
		case fenceErr == nil:
			header.Messages = messageRef{Slot: -1, Count: -1}
			if err := decodeSessionJSON(fence, &header); err != nil {
				return nil, header, err
			}
			if err := header.validate(); err != nil {
				return nil, header, err
			}
		case !errors.Is(fenceErr, os.ErrNotExist):
			return nil, header, fenceErr
		case !errors.Is(err, os.ErrNotExist):
			return nil, header, err
		}
	} else {
		stored, err := decodeManifest(data, s.ID)
		if err != nil {
			return nil, header, fmt.Errorf("decode saved session: %w", err)
		}
		header = stored.header()
	}
	if header.Revision != s.revision {
		return nil, header, fmt.Errorf("%w: %s; reload before saving", ErrSessionConflict, s.ID)
	}
	return data, header, nil
}

func (s *Snapshot) save() error {
	if s == nil {
		return fmt.Errorf("cannot save nil session")
	}
	unlock, err := lockSession(s.ID)
	if err != nil {
		return err
	}
	defer unlock()
	return s.saveAt(dir())
}

func (owner *Snapshot) saveAt(root string) error {
	if owner == nil {
		return fmt.Errorf("cannot save nil session")
	}
	if err := checkSnapshotVersion(owner.FormatVersion); err != nil {
		return err
	}
	// Publish the new watermark to the caller only once the manifest commits.
	// Failed writes must revalidate any records already appended on retry.
	candidate := *owner
	s := &candidate
	if err := fs.ValidateSessionComponent(s.ID); err != nil {
		return err
	}
	d := filepath.Join(root, s.ID)
	manifestPath := filepath.Join(d, "session.json")
	oldData, oldHeader, err := s.readBase(manifestPath)
	if err != nil {
		return err
	}
	hasOld := s.revision != ""

	messagesData, err := json.MarshalIndent(s.Messages, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal session messages: %w", err)
	}
	digest := sha256.Sum256(messagesData)
	ref := messageRef{Count: len(s.Messages), Digest: fmt.Sprintf("%x", digest)}
	writeMessages := true
	if hasOld {
		// Detached snapshots may predate a rename.
		s.Name = oldHeader.Name
		oldRef := oldHeader.Messages
		ref.Slot = 1 - oldRef.Slot
		switch {
		case oldData == nil:
			// Only the recovery fence survived. Rebuild the slot from the live snapshot.
		case oldRef.Digest == ref.Digest:
			// The encoder already supplied both the expected bytes and their count.
			slot, err := readSessionFile(nil, messagesPath(d, oldRef.Slot))
			if err != nil {
				return fmt.Errorf("read session messages: %w", err)
			}
			if oldRef.Count != ref.Count || !bytes.Equal(slot, messagesData) {
				return errors.New("saved message slot does not match the session manifest")
			}
			ref = oldRef
			writeMessages = false
		default:
			if _, _, err := readMessageSlot(nil, d, oldRef); err != nil {
				return err
			}
		}
	}

	if s.history == nil {
		s.history = newHistoryStore(d)
	}
	base, tail := s.TranscriptBase, s.Transcript
	if !s.TranscriptLazy {
		base = s.TranscriptSeq
		if base < 0 || base > len(tail) {
			return fmt.Errorf("invalid transcript watermark %d for %d messages", base, len(tail))
		}
		tail = tail[base:]
	}
	watermark, err := s.history.Append(base, tail)
	s.TranscriptSeq = watermark
	s.CommittedTranscriptSeq = watermark
	if err != nil {
		return fmt.Errorf("persist transcript: %w", err)
	}

	stored := diskSnapshot{Snapshot: s, Revision: oldHeader.Revision, Messages: ref}
	updatedAt := time.Now().Unix()
	if oldData != nil {
		s.UpdatedAt = oldHeader.UpdatedAt
		candidate, marshalErr := json.MarshalIndent(stored, "", "  ")
		if marshalErr != nil {
			return fmt.Errorf("marshal session: %w", marshalErr)
		}
		same, compareErr := sameJSON(oldData, candidate)
		if compareErr != nil {
			return compareErr
		}
		if same {
			*owner = *s
			return nil
		}
	}
	s.UpdatedAt = updatedAt
	stored.Revision = rand.Text()
	data, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal session: %w", err)
	}
	if writeMessages {
		if err := writeAtomic(messagesPath(d, ref.Slot), messagesData, 0o600); err != nil {
			return fmt.Errorf("persist session messages: %w", err)
		}
	}
	folder, err := os.OpenRoot(d)
	if err != nil {
		return err
	}
	defer cleanup.Close(folder)
	committed, err := commitManifest(folder, oldHeader, stored.header(), data)
	if committed {
		s.revision = stored.Revision
		*owner = *s
	}
	if err != nil {
		return err
	}
	// Subagents use their own observation index. Only top-level sessions
	// need picker metadata; a cache failure cannot invalidate a commit.
	if root == dir() {
		_, _ = loadMetaAt(root, s.ID)
	}
	return nil
}

func list() []Meta {
	entries, err := os.ReadDir(dir())
	if err != nil {
		return nil
	}
	// Run journals can outlive a discarded manifest. A corrupt but present
	// manifest still identifies its session as an existing fork source.
	sources := make(map[string]bool, len(entries))
	var out []Meta
	for _, e := range entries {
		if !e.IsDir() || fs.ValidateSessionID(e.Name()) != nil {
			continue
		}
		m, err := loadMeta(e.Name())
		if errors.Is(err, os.ErrNotExist) {
			// A missing manifest is recoverable while its commit header survives.
			exists, statErr := hasSessionCommitHeader(e.Name())
			sources[e.Name()] = exists || statErr != nil
		} else {
			sources[e.Name()] = true
		}
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				logger.Log("skip session %q: %v", e.Name(), err)
			}
			continue
		}
		out = append(out, m)
	}
	for i, meta := range out {
		if meta.ForkedFrom != "" {
			out[i].ForkSourceDeleted = !sources[meta.ForkedFrom]
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdatedAt > out[j].UpdatedAt })
	return out
}

// Age reports how long ago the session was created, so listings always
// answer "when did this session start" regardless of recent activity.
func (m Meta) Age() string {
	if m.CreatedAt <= 0 {
		return "unknown"
	}
	d := time.Since(time.Unix(m.CreatedAt, 0))
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

// CaptureCurrent takes ownership of a detached context snapshot. It preserves
// the current session's identity and disk revision without copying obsolete
// messages, transcript or plans. A manager without a current session returns nil.
func (m *Manager) CaptureCurrent(snap ctxmgr.ManagerSnapshot, promptTokens, completionTokens int, loaded map[string]bool) *Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sess == nil {
		return nil
	}
	out := m.sess.cloneMetadata()
	out.CaptureContext(snap, promptTokens, completionTokens, loaded)
	return out
}

// CaptureContext stores context, usage, and loaded-skill state in the session.
func (s *Snapshot) CaptureContext(snap ctxmgr.ManagerSnapshot, promptTokens, completionTokens int, loaded map[string]bool) {
	if s == nil {
		return
	}
	s.Todos = append([]protocol.TodoItem(nil), snap.Todos...)
	s.ContextRole, s.MixedRoles = snap.ContextRole, snap.MixedRoles
	s.RoleTodos = snap.RoleTodos.Clone()
	s.TodoGroup = snap.TodoGroup
	s.SequentialPlans = maps.Clone(snap.SequentialPlans)
	s.TodoPlans = snap.TodoPlans.Clone()
	s.TaskUpdateSequence = snap.TaskUpdateSequence
	s.SystemPrompt = snap.SystemPrompt
	s.Skills = snap.Skills
	s.Memory = snap.Memory
	s.Archive = snap.Archive
	s.CompactionBlob = snap.CompactionBlob
	s.UserRequests = append([]string(nil), snap.UserRequests...)
	s.Messages = snap.Messages
	s.Transcript = snap.Transcript
	s.TranscriptBase = snap.TranscriptBase
	s.TranscriptLazy = snap.TranscriptLazy
	s.ContextWindow = snap.Budget
	s.PromptTokens = promptTokens
	s.CompletionTokens = completionTokens
	s.TrackerPrompt = snap.Tracker.LastPromptTokens
	s.TrackerNewTokens = snap.Tracker.NewMessageTokens
	s.CacheHitTokens = snap.Tracker.CacheHitTokens
	s.CacheMissTokens = snap.Tracker.CacheMissTokens
	s.SubCount = snap.Tracker.Sub.Count
	s.SubTokens = snap.Tracker.Sub.TotalTokens
	s.SubCacheHit = snap.Tracker.Sub.CacheHitTokens
	s.SubCacheMiss = snap.Tracker.Sub.CacheMissTokens
	s.PrefixSystemHash = snap.PrefixBaseline.System
	s.PrefixToolsHash = snap.PrefixBaseline.Tools
	s.PrefixHistoryHash = snap.PrefixBaseline.History
	s.PrefixHistoryCount = snap.PrefixBaseline.HistoryCount
	s.PrefixTurn = snap.PrefixTurn
	s.CompactCount = snap.CompactCount
	s.TrimCount = snap.TrimCount
	s.LoadedSkills = loadedSkillNames(loaded)
}

// ContextSnapshot restores the context-manager state stored in the session.
func (s *Snapshot) ContextSnapshot() ctxmgr.ManagerSnapshot {
	if s == nil {
		return ctxmgr.ManagerSnapshot{}
	}
	return ctxmgr.ManagerSnapshot{
		ContextRole: s.ContextRole, MixedRoles: s.MixedRoles,
		Todos:              append([]protocol.TodoItem(nil), s.Todos...),
		RoleTodos:          s.RoleTodos.Clone(),
		TodoGroup:          s.TodoGroup,
		SequentialPlans:    maps.Clone(s.SequentialPlans),
		TodoPlans:          s.TodoPlans.Clone(),
		TaskUpdateSequence: s.TaskUpdateSequence,
		SystemPrompt:       s.SystemPrompt,
		Skills:             s.Skills,
		Archive:            s.Archive,
		CompactionBlob:     s.CompactionBlob,
		UserRequests:       append([]string(nil), s.UserRequests...),
		Memory:             s.Memory,
		Messages:           append([]types.Message(nil), s.Messages...),
		Transcript:         append([]types.Message(nil), s.Transcript...),
		TranscriptBase:     s.TranscriptBase,
		TranscriptLazy:     s.TranscriptLazy,
		Budget:             s.ContextWindow,
		Tracker: token.State{
			LastPromptTokens: s.TrackerPrompt,
			NewMessageTokens: s.TrackerNewTokens,
			CacheHitTokens:   s.CacheHitTokens,
			CacheMissTokens:  s.CacheMissTokens,
			Sub: token.SubStats{
				Count:           s.SubCount,
				TotalTokens:     s.SubTokens,
				CacheHitTokens:  s.SubCacheHit,
				CacheMissTokens: s.SubCacheMiss,
			},
		},
		PrefixBaseline: ctxmgr.PrefixBaseline{
			System:       s.PrefixSystemHash,
			Tools:        s.PrefixToolsHash,
			History:      s.PrefixHistoryHash,
			HistoryCount: s.PrefixHistoryCount,
		},
		PrefixTurn:   s.PrefixTurn,
		CompactCount: s.CompactCount,
		TrimCount:    s.TrimCount,
	}
}

func loadedSkillNames(loaded map[string]bool) []string {
	names := make([]string, 0, len(loaded))
	for name, ok := range loaded {
		if ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// RoleOutputDir reproduces the owning namespace from persisted role metadata.
func RoleOutputDir(id string, role types.RoleIdentity) (string, error) {
	if err := fs.ValidateSessionID(id); err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(role.ID + "\x00" + role.Revision))
	return filepath.Join(dir(), id, "role-results", fmt.Sprintf("%x", digest)), nil
}

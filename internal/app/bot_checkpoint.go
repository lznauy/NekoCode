package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"nekocode/agent"
	"nekocode/internal/filelock"
	"nekocode/internal/i18n"
	logger "nekocode/internal/logging"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/session"
	"nekocode/session/checkpoint"
	"nekocode/tools/execution"
)

// Close the anchor even if a host callback panics. Only a failed begin
// prevents execution. A finish error must accompany the result through save.
func (s *sessionState) runWithCheckpoint(sessionID, input string, run func() *agent.RunResult) (result *agent.RunResult, err error) {
	if cp := s.checkpoints; cp != nil {
		if _, err := cp.BeginMessage(sessionID, input); err != nil {
			return nil, err
		}
		defer func() { err = cp.Finish(sessionID) }()
	}
	return run(), nil
}

// Bind the saved index now. Disk recovery runs on first write under the
// session lease, where its error can be returned to the submitter.
func (s *sessionState) setCheckpointView(snapshot *session.Snapshot) {
	if s.checkpoints != nil {
		s.checkpoints.ActivateView(snapshot.ID, snapshot.CheckpointTurns, snapshot.CheckpointNext)
	}
}

// Opening a session is a read. Defer recovery if another writer owns
// the session or the workspace. The first write will retry under both leases.
func (b *Bot) recoverOnResume(id string) error {
	if b.sessions.checkpoints == nil {
		return nil
	}
	ctx, release, err := b.sessions.store.BeginWrite(context.Background(), id)
	if errors.Is(err, session.ErrForegroundBusy) || errors.Is(err, session.ErrSessionConflict) {
		return nil
	}
	if err != nil {
		return err
	}
	defer release()
	err = b.restoreWriterCheckpoints(ctx, id)
	if errors.Is(err, filelock.ErrWorkspaceBusy) {
		return nil
	}
	return err
}

// Caller holds sessions.mu and the writer lease for id. The active session
// can change while BeginWrite is checking the durable state.
func (b *Bot) restoreWriterCheckpoints(ctx context.Context, id string) error {
	s := &b.sessions
	if s.store.CurrentID() != id {
		return session.ErrSessionConflict
	}
	if s.checkpoints == nil {
		return nil
	}
	if err := s.checkpoints.PrepareWrite(id, b.reserveCheckpointPaths(ctx, id)); err != nil {
		return err
	}
	return b.recoverCheckpointEvents(ctx, id)
}

func (b *Bot) reserveCheckpointPaths(ctx context.Context, id string) func([]string) (func(), error) {
	return func(paths []string) (func(), error) {
		_, release, err := filelock.UseWorkspaceWriter(ctx, b.BackgroundStatePath(id), paths)
		return release, err
	}
}

func (b *Bot) rewindCheckpoint(ctx context.Context, turn string) (string, error) {
	if b.sessions.checkpoints == nil || b.sessions.store == nil {
		return "", fmt.Errorf("checkpoint rewind is unavailable")
	}
	id := b.sessions.store.CurrentID()
	result, err := b.sessions.checkpoints.RewindWithWriter(id, turn, b.reserveCheckpointPaths(ctx, id))
	if err != nil {
		var partial *checkpoint.PartialRewindError
		if errors.As(err, &partial) {
			b.invalidateRewindPaths(partial.Changes)
			event := formatPartialRewindEvent(result, err)
			b.sessions.ctxMgr.Add("user", event, types.MessageSourceRuntimeEvent)
			return "", errors.Join(err, b.saveSession())
		}
		return "", err
	}
	b.invalidateRewindPaths(result.Changes)
	event, directories := formatRewindEvent(result)
	b.sessions.ctxMgr.Add("user", event, types.MessageSourceRuntimeEvent)
	if err := b.saveSession(); err != nil {
		return "", fmt.Errorf("persist rewind event: %w", err)
	}
	if err := b.sessions.checkpoints.AcknowledgeRecovered(id, result.RewindID); err != nil {
		logger.Log("checkpoint: defer rewind journal cleanup: %v", err)
	}
	label := result.UserMessage
	if label == "" {
		label = "the selected message"
	}
	return fmt.Sprintf("Rewound to %q: %d files across %d directories.", label, len(result.Changes), len(directories)), nil
}

func (b *Bot) recoverCheckpointEvents(ctx context.Context, sessionID string) error {
	if b.sessions.checkpoints == nil {
		return nil
	}
	pending := b.sessions.checkpoints.Recovered(sessionID)
	if len(pending) == 0 {
		return nil
	}
	recorded, err := b.sessions.rewindReceipts(ctx)
	if err != nil {
		return fmt.Errorf("read rewind receipts: %w", err)
	}
	for _, result := range pending {
		if !recorded[result.RewindID] {
			b.invalidateRewindPaths(result.Changes)
			event, _ := formatRewindEvent(result)
			b.sessions.ctxMgr.Add("user", event, types.MessageSourceRuntimeEvent)
		}
	}
	// A failed save can leave the event in the live transcript tail. Persist
	// that tail before acknowledging the journal even when this retry found it.
	if base, end, _ := b.sessions.ctxMgr.TranscriptPosition(); end > base {
		if err := b.saveSession(); err != nil {
			return fmt.Errorf("persist recovered rewind event: %w", err)
		}
	}
	for _, result := range pending {
		if err := b.sessions.checkpoints.AcknowledgeRecovered(sessionID, result.RewindID); err != nil {
			logger.Log("checkpoint: defer recovered rewind cleanup: %v", err)
		}
	}
	return nil
}

const rewindStart = `<workspace_event type="checkpoint_rewind">`
const workspaceEventEnd = "</workspace_event>"

// A mention in a filename, another event or user text is not a receipt.
// Verify all pending rewinds in a single pass before changing the transcript.
func (s *sessionState) rewindReceipts(ctx context.Context) (map[string]bool, error) {
	recorded := make(map[string]bool)
	err := s.store.ActiveTranscript(s.ctxMgr).Walk(ctx, func(m types.Message) error {
		if m.Source != types.MessageSourceRuntimeEvent || m.Role != "user" {
			return nil
		}
		body, ok := strings.CutPrefix(m.Content, rewindStart)
		if !ok {
			return nil
		}
		body, ok = strings.CutSuffix(body, workspaceEventEnd)
		if !ok {
			return nil
		}
		var receipt struct {
			ID string `json:"rewind_id"`
		}
		if json.Unmarshal([]byte(body), &receipt) == nil && receipt.ID != "" {
			recorded[receipt.ID] = true
		}
		return nil
	})
	return recorded, err
}

func (b *Bot) invalidateRewindPaths(changes []checkpoint.RollbackChange) {
	if ag := b.getAgent(); ag != nil {
		state := ag.ToolExecutionState()
		for _, change := range changes {
			state.FileCache.Invalidate(change.Path)
		}
		state.SnapshotStore = execution.NewSnapshotStore()
	}
}

func formatPartialRewindEvent(result checkpoint.Result, rewindErr error) string {
	payload := struct {
		Turn        string                      `json:"turn"`
		UserMessage string                      `json:"user_message,omitempty"`
		Files       []checkpoint.RollbackChange `json:"possibly_changed_files"`
		Error       string                      `json:"error"`
		Instruction string                      `json:"instruction"`
	}{
		Turn: result.Turn, UserMessage: result.UserMessage, Files: result.Changes, Error: rewindErr.Error(),
		Instruction: "The rewind rollback was incomplete. Treat every listed path as authoritative filesystem state and re-read it before further changes.",
	}
	encoded, _ := json.MarshalIndent(payload, "", "  ")
	return "<workspace_event type=\"checkpoint_rewind_partial\">\n" + string(encoded) + "\n" + workspaceEventEnd
}

func formatRewindEvent(result checkpoint.Result) (string, []string) {
	directorySet := make(map[string]struct{}, len(result.Changes))
	for _, change := range result.Changes {
		directorySet[filepath.Dir(change.Path)] = struct{}{}
	}
	directories := make([]string, 0, len(directorySet))
	for directory := range directorySet {
		directories = append(directories, directory)
	}
	sort.Strings(directories)
	payload := struct {
		RewindID            string                      `json:"rewind_id"`
		Turn                string                      `json:"turn"`
		UserMessage         string                      `json:"user_message,omitempty"`
		Files               []checkpoint.RollbackChange `json:"files"`
		AffectedDirectories []string                    `json:"affected_directories"`
		Instruction         string                      `json:"instruction"`
		Scope               string                      `json:"scope"`
	}{
		RewindID: result.RewindID, Turn: result.Turn, UserMessage: result.UserMessage, Files: result.Changes, AffectedDirectories: directories,
		Instruction: "The filesystem is authoritative. Earlier tool results describing these paths are stale; re-read a file before making further changes.",
		Scope:       "Only the listed files were rolled back. Directory metadata was not restored; directories identify where affected files are located.",
	}
	encoded, _ := json.MarshalIndent(payload, "", "  ")
	return rewindStart + "\n" + string(encoded) + "\n" + workspaceEventEnd, directories
}

func checkpointChangeCounts(turn checkpoint.TurnInfo) (created, modified, deleted int) {
	for _, change := range turn.Changes {
		switch change.Kind {
		case checkpoint.ChangeCreated:
			created++
		case checkpoint.ChangeModified:
			modified++
		case checkpoint.ChangeDeleted:
			deleted++
		}
	}
	return created, modified, deleted
}

// Checkpoints exposes rewind points independently of command-menu formatting.
func (b *Bot) Checkpoints() ([]protocol.CheckpointInfo, error) {
	return b.sessions.checkpointInfos(i18n.English)
}

// Bind the history read to the selected session, independently of bot services.
func (s *sessionState) checkpointInfos(lang i18n.Language) ([]protocol.CheckpointInfo, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.checkpoints == nil || s.store == nil {
		return nil, errors.New("checkpoints unavailable")
	}
	history, err := s.checkpoints.VisibleHistory(s.store.CurrentID())
	if err != nil {
		return nil, err
	}
	points := make([]protocol.CheckpointInfo, 0, len(history))
	for i, turn := range history {
		created, modified, deleted := checkpointChangeCounts(turn)
		label := turn.UserMessage
		position := lang.Text("最近一条消息", "Latest message")
		if label == "" {
			label = lang.Text("检查点 ", "Checkpoint ") + turn.Turn
		}
		if i > 0 {
			position = fmt.Sprintf(lang.Text("%d 条消息前", "%d messages ago"), i)
		}
		points = append(points, protocol.CheckpointInfo{
			ID: turn.Turn, Label: label,
			Description: fmt.Sprintf(lang.Text("%s · %s · %d 个文件 · +%d ~%d -%d", "%s · %s · %d files · +%d ~%d -%d"),
				position, turn.CreatedAt.Local().Format("01-02 15:04"), len(turn.Changes), created, modified, deleted),
		})
	}
	return points, nil
}

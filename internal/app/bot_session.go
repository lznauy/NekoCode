package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nekocode/agent/contextmgr"
	"nekocode/agent/mode"
	"nekocode/agent/policy"
	"nekocode/agent/policy/ledger"
	"nekocode/internal/attachment"
	"nekocode/internal/cleanup"
	"nekocode/internal/command"
	"nekocode/internal/i18n"
	logger "nekocode/internal/logging"
	"nekocode/internal/slash"
	"nekocode/internal/worktree"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/session"
	"nekocode/session/checkpoint"
)

type sessionState struct {
	ctxMgr      *contextmgr.Manager
	goalRunning atomic.Bool
	models      sessionModels // guarded by Bot.mu with the active agent
	// mu binds history reads to one session across context and disk.
	mu          sync.RWMutex
	store       *session.Manager
	checkpoints *checkpoint.Manager
	imageLease  *os.File
	output      sessionOutput
}

func (s *sessionState) openImageStore() error {
	lease, err := attachment.OpenImageStore(func() {
		if err := attachment.ReconcileSessionImages(s.store.HasDurableState); err != nil {
			logger.Log("attachment: reconcile session image storage: %v", err)
		}
	})
	s.imageLease = lease
	return err
}

func (b *Bot) initSessionState(cfg contextmgr.Config) {
	s := &b.sessions
	s.store = session.New(b.cwd)
	s.checkpoints = checkpoint.New("")
	s.setCheckpointView(s.store.Current())
	cfg.Compaction = contextmgr.CompactionHooks{
		SessionID: s.store.CurrentID,
		Backup: func(id string) error {
			if err := b.saveSession(); err != nil {
				return err
			}
			_, err := s.store.BackupCurrent(id)
			return err
		},
		Observe: b.observeCompaction,
		AfterReplace: func() {
			if b.cmd != nil {
				b.cmd.ResetSkill()
			}
		},
	}
	s.ctxMgr = contextmgr.New(cfg)
}

// Resolve the active policy and operation at delivery time. Reload replaces
// both while the session's context manager survives.
func (b *Bot) observeCompaction(ctx context.Context, event protocol.CompactionEvent) {
	if event.Status != protocol.CompactionDelta {
		point := policy.PostCompact
		if event.Status == protocol.CompactionStarted {
			point = policy.PreCompact
		}
		b.policy.Observe(ctx, point, policy.Facts{Tool: policy.ToolFacts{Args: map[string]any{"status": string(event.Status)}}})
	}
	b.operations.compaction(event)
}

func (b *Bot) registerSessionCommands(p *command.Parser) {
	p.RegisterAction("goal", "Manage a persistent session goal", b.goalCommand)
	p.RegisterMenu("goal", b.sessions.goalMenu)
	p.RegisterInfo("fork", "Fork the current conversation into a new session", func(ctx context.Context, argText string) string {
		if argText != "" {
			return "Usage: /fork"
		}
		snapshot, err := b.ForkSession(ctx)
		if err != nil {
			return "Failed to fork session: " + err.Error()
		}
		if protocol.HasCommandStatusDisplay(ctx) {
			return ""
		}
		return fmt.Sprintf("Forked session %s from %s (%d history messages). Workspace files are shared. /sessions %s to return.", snapshot.ID, snapshot.ForkedFrom, snapshot.ForkedAtSeq, snapshot.ForkedFrom)
	})
	p.RegisterInfo("sessions", "Resume a saved session", func(ctx context.Context, argText string) string {
		if err := ctx.Err(); err != nil {
			return "Session command cancelled: " + err.Error()
		}
		if argText == "" {
			return formatSessionList(b.sessions.store.List())
		}
		id, _ := slash.CutWord(argText)
		snapshot, err := b.resumeSession(id)
		if err != nil {
			return fmt.Sprintf("Failed to resume session %s: %v", id, err)
		}
		if protocol.HasCommandStatusDisplay(ctx) {
			return ""
		}
		return fmt.Sprintf("Resumed session %s (%d messages restored).", id, snapshot.TranscriptSeq+len(snapshot.Transcript))
	})
	p.RegisterMenu("sessions", b.sessions.sessionMenu)
	p.RegisterInfo("export", "Export conversation context", b.sessions.exportHistory)
}

func (s *sessionState) sessionMenu(ctx context.Context, argText string) (protocol.CommandMenu, bool) {
	if argText != "" {
		return protocol.CommandMenu{}, false
	}
	lang := i18n.FromContext(ctx, i18n.English)
	current := s.store.CurrentID()
	sessions := s.store.List()
	items := make([]protocol.CommandMenuItem, 0, len(sessions))
	for _, item := range sessions {
		description := fmt.Sprintf(lang.Text("%s · %d 条消息 · %s%s", "%s · %d messages · %s%s"),
			time.Unix(item.CreatedAt, 0).Local().Format("01-02 15:04"), item.MsgCount, filepath.Base(item.CWD), formatSessionSource(item, lang))
		items = append(items, protocol.CommandMenuItem{
			Key:   item.ID,
			Value: "/sessions " + item.ID, Label: item.ID, Tag: item.Name,
			Description: description, Submit: true,
			Current: item.ID == current,
		})
	}
	return protocol.CommandMenu{Title: "Resume session", Empty: "No saved sessions", Items: items}, true
}

func (b *Bot) saveSession() error {
	return b.sessions.persist(b.captureCurrentSession())
}

func (s *sessionState) persist(snapshot *session.Snapshot) error {
	snapshot.TranscriptLazy = true
	if err := s.store.SavePreservingDraft(snapshot); err != nil {
		return protocol.MarkEvidenceIncomplete(err)
	}
	s.ctxMgr.AcknowledgeTranscript(snapshot.TranscriptBase, snapshot.TranscriptSeq)
	return nil
}

func (b *Bot) captureCurrentSession() *session.Snapshot {
	var promptTokens, completionTokens int
	var audit ledger.Snapshot
	if ag := b.getAgent(); ag != nil {
		promptTokens, completionTokens = ag.TokenUsage()
		if gov := ag.Governance(); gov != nil {
			audit = gov.Snapshot()
		}
	}
	var loadedSkills map[string]bool
	if b.ext != nil {
		loadedSkills = b.ext.LoadedSkills()
	}
	live := b.sessions.ctxMgr.Snapshot()
	snapshot := b.sessions.store.CaptureCurrent(live, promptTokens, completionTokens, loadedSkills)
	if snapshot == nil {
		snapshot = b.startSession()
		snapshot.CaptureContext(live, promptTokens, completionTokens, loadedSkills)
	}
	if snapshot.InteractionMode == "" {
		snapshot.InteractionMode = string(mode.Standard)
	}
	if b.sessions.checkpoints != nil {
		snapshot.CheckpointTurns, snapshot.CheckpointNext = b.sessions.checkpoints.SnapshotIndex(snapshot.ID)
	}
	snapshot.Ledger = audit
	return snapshot
}

// CaptureSessionDraft retains an empty conversation without creating saved
// history. The returned callback restores the same identity and settings.
// Call only while the bot is idle; the host owns the callback's lifetime.
func (b *Bot) CaptureSessionDraft() (func() error, error) {
	b.sessions.mu.Lock()
	defer b.sessions.mu.Unlock()
	// Most scoped runs leave a saved conversation. Avoid cloning its
	// transcript, audit and checkpoints to discover it is not a draft.
	if _, end, _ := b.sessions.ctxMgr.TranscriptPosition(); end != 0 || b.sessions.ctxMgr.Len() != 0 {
		return nil, nil
	}
	snapshot := b.captureCurrentSession()
	if !snapshot.IsDraft() {
		return nil, nil
	}
	return func() error {
		b.sessions.mu.Lock()
		defer b.sessions.mu.Unlock()
		// Another window may have saved this identity while it was inactive.
		saved, err := b.sessions.store.HasDurableState(snapshot.ID)
		if err != nil {
			return err
		}
		if saved {
			_, err = b.resumeSessionLocked(snapshot.ID)
		} else {
			_, err = b.activateSessionLocked(snapshot.Clone())
		}
		return err
	}, nil
}

func (b *Bot) CurrentSessionID() string {
	if b.sessions.store == nil {
		return ""
	}
	return b.sessions.store.CurrentID()
}

func (b *Bot) ResumeSession(id string) error {
	_, err := b.resumeSession(id)
	return err
}

func (b *Bot) resumeSession(id string) (*session.Snapshot, error) {
	b.sessions.mu.Lock()
	defer b.sessions.mu.Unlock()
	return b.resumeSessionLocked(id)
}

func (b *Bot) resumeSessionLocked(id string) (*session.Snapshot, error) {
	snapshot, err := b.sessions.store.LoadLazy(id)
	if err != nil {
		return nil, err
	}
	return b.activateSessionLocked(snapshot)
}

func (b *Bot) activateSessionLocked(snapshot *session.Snapshot) (*session.Snapshot, error) {
	id := snapshot.ID
	oldID := b.sessions.store.CurrentID()
	// A history must never silently resume against another project's tools.
	if strings.TrimSpace(snapshot.CWD) == "" {
		return nil, &protocol.SessionError{Code: protocol.SessionCorrupt, Cause: fmt.Errorf("session %s is missing cwd metadata; restore its original absolute cwd in session.json before resuming", id)}
	}
	if b.cwd != "" && !sameProjectDirectory(snapshot.CWD, b.cwd) {
		return nil, fmt.Errorf("session belongs to %q; open that project to resume it", snapshot.CWD)
	}
	saved, err := b.role.resumeContext(snapshot)
	if err != nil {
		return nil, err
	}
	// Bind the projection to the target's permissions and project definitions
	// before releasing the old session.
	b.reloadProject()
	if err := b.reload.lifetime().Err(); err != nil {
		return nil, err
	}
	var role types.RoleIdentity
	var projected *contextmgr.RoleHistory
	b.mu.Lock()
	if b.ag != nil && b.ext != nil {
		role = b.historyScope(b.permissions.modeFor(id), false).Role
		saved.Budget = b.activeRunModel().EffectiveContextWindow()
	}
	b.mu.Unlock()
	if role.ID != "" && hasRoleHistory(&saved) && (saved.ContextRole != role || contextmgr.NeedsHistoryRepair(saved.Messages, role)) {
		projected, err = projectRoleHistory(b.reload.lifetime(), role, saved.Budget, snapshot.SavedTranscript())
		if err != nil {
			return nil, err
		}
	}
	if oldID != id {
		if err := b.toolbox.CloseSession(oldID); err != nil {
			return nil, err
		}
	}
	if err := b.sessions.store.Activate(snapshot); err != nil {
		return nil, err
	}
	b.bindPermissionSession()
	b.sessions.ctxMgr.Restore(saved)
	b.sessions.setCheckpointView(snapshot)
	// Session files may contain a prompt from an older NekoCode version. Keep
	// conversation state, but always pair it with the current stable rules;
	// volatile environment data is injected separately on every Build.
	b.mu.Lock()
	if b.promptBuilder != nil {
		b.sessions.ctxMgr.SetSystemPrompt(b.staticPrompt())
	}
	if b.ag != nil {
		b.ag.RestoreSessionUsage(snapshot.CompletionTokens)
	}
	b.mu.Unlock()
	loaded, audit := snapshot.LoadedSkills, snapshot.Ledger
	if role.ID != "" {
		b.sessions.ctxMgr.SetRole(types.MessageActor{RoleIdentity: role}, projected)
		// An empty draft needs no projected transcript but its markers
		// still belong to the role that captured them.
		if role != saved.ContextRole || projected != nil {
			loaded, audit = nil, ledger.Snapshot{}
		}
	}
	b.restoreActorState(loaded, audit)
	b.bindSessionResources(true)
	if err := b.recoverOnResume(id); err != nil {
		return snapshot, &sessionCommitError{operation: "resume", err: err}
	}
	return snapshot, nil
}

func sameProjectDirectory(left, right string) bool {
	if left == "" || right == "" {
		return false
	}
	a, errA := os.Stat(left)
	b, errB := os.Stat(right)
	if errA == nil && errB == nil {
		return os.SameFile(a, b)
	}
	return filepath.Clean(left) == filepath.Clean(right)
}

func (b *Bot) ListSessions() []session.Meta {
	return b.sessions.store.List()
}

func (b *Bot) NewSession() (*session.Snapshot, error) {
	b.sessions.mu.Lock()
	defer b.sessions.mu.Unlock()
	if err := b.toolbox.CloseSession(b.sessions.store.CurrentID()); err != nil {
		return nil, err
	}
	b.reloadProject()
	if err := b.reload.lifetime().Err(); err != nil {
		return nil, err
	}
	b.clearConversationState()
	return b.startSession(), nil
}

// Create the identity and bind its resources before returning the draft.
// The caller serializes session changes.
func (b *Bot) startSession() *session.Snapshot {
	snapshot := b.sessions.store.StartNew()
	b.sessions.setCheckpointView(snapshot)
	b.bindPermissionSession()
	b.bindSessionResources(false)
	return snapshot
}

// clearConversationState resets the session-owned conversation state together.
func (b *Bot) clearConversationState() {
	b.sessions.ctxMgr.Reset()
	if ag := b.getAgent(); ag != nil {
		ag.RestoreSessionUsage(0)
	}
	b.restoreActorState(nil, ledger.Snapshot{})
}

// EnsureSessionIdentity binds the first foreground submission before it is visible to the TUI.
func (b *Bot) EnsureSessionIdentity() string {
	b.sessions.mu.Lock()
	defer b.sessions.mu.Unlock()
	if b.sessions.store == nil {
		return ""
	}
	if id := b.sessions.store.CurrentID(); id != "" {
		return id
	}
	return b.startSession().ID
}

const worktreeCleanupTimeout = 15 * time.Second

func (b *Bot) DeleteSession(id string) error {
	b.sessions.mu.Lock()
	defer b.sessions.mu.Unlock()
	_, release, err := b.sessions.store.BeginWrite(context.Background(), id)
	if err != nil {
		return err
	}
	defer release()
	deletion, err := session.BeginDeletion(id)
	if err != nil {
		return err
	}
	defer cleanup.Close(deletion)
	// Stop writers first. Keep the current grants until deletion commits:
	// a failed stage cannot reconstruct temporary approvals from history.
	if err := b.toolbox.StopSessionProcesses(id); err != nil {
		return err
	}
	attachmentDelete, err := attachment.BeginSessionDelete(id)
	if err != nil {
		return fmt.Errorf("stage session image attachments: %w", err)
	}
	if err := deletion.Remove(); err != nil {
		return errors.Join(err, attachmentDelete.Rollback())
	}
	if b.toolbox != nil && b.toolbox.Workspace() != nil {
		b.toolbox.Workspace().DropSession(id)
	}
	if b.sessions.store.CurrentID() == id {
		b.clearConversationState()
		b.sessions.store.ClearCurrent()
		b.bindSessionResources(false)
	}
	b.forgetPermissionSession(id)
	var cleanupErrors []error
	// Deletion has committed. Bound the scan while holding the session lock.
	ctx, cancel := context.WithTimeout(context.Background(), worktreeCleanupTimeout)
	rows, pruneErr := worktree.PruneDeleted(ctx, b.cwd, id)
	cancel()
	if pruneErr != nil {
		logger.Log("worktree cleanup incomplete after deleting %s: %v. Review with /worktree prune", id, pruneErr)
	}
	for _, row := range rows {
		if row.Status == "retained" {
			logger.Log("retained worktree %s/%s after session deletion: %s; review with /worktree prune", id, row.Task, row.Reason)
		}
	}
	if err := attachmentDelete.Commit(); err != nil {
		cleanupErrors = append(cleanupErrors, err)
	}
	if b.sessions.checkpoints != nil {
		if err := b.sessions.checkpoints.Delete(id); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("delete checkpoints: %w", err))
		}
	}
	if len(cleanupErrors) > 0 {
		return &sessionCommitError{operation: "delete", err: errors.Join(cleanupErrors...)}
	}
	return nil
}

// sessionCommitError distinguishes a committed session change from a rejected
// operation. Callers still receive the follow-up error and its original cause.
type sessionCommitError struct {
	operation string
	err       error
}

func (e *sessionCommitError) Error() string {
	return fmt.Sprintf("session %s committed, but finalization failed: %v", e.operation, e.err)
}

func (e *sessionCommitError) Unwrap() error           { return e.err }
func (e *sessionCommitError) MutationCommitted() bool { return true }

func formatSessionSource(item session.Meta, lang i18n.Language) string {
	if item.ForkedFrom == "" {
		return ""
	}
	source := lang.Text(" · 源自 ", " · from ") + item.ForkedFrom
	if item.ForkSourceDeleted {
		source += lang.Text(" · 源会话已删除", " · source deleted")
	}
	return source
}

func formatSessionList(sessions []session.Meta) string {
	if len(sessions) == 0 {
		return "No saved sessions."
	}
	var out strings.Builder
	out.WriteString("Saved sessions:\n")
	for _, item := range sessions {
		label := item.ID
		if item.Name != "" {
			label += " [" + item.Name + "]"
		}
		fmt.Fprintf(&out, "  %s  %s  %d msgs  %s%s\n", label, item.Age(), item.MsgCount, item.CWD, formatSessionSource(item, i18n.English))
	}
	out.WriteString("\n/sessions <id> to resume")
	return out.String()
}

// RenameSession updates display metadata without activating the target session.
func (b *Bot) RenameSession(id, name string) error {
	b.sessions.mu.Lock()
	defer b.sessions.mu.Unlock()
	_, release, err := b.sessions.store.BeginWrite(context.Background(), id)
	if err != nil {
		return err
	}
	defer release()
	return b.sessions.store.Rename(id, name)
}

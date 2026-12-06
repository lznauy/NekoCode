package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"nekocode/bot/checkpoint"
	"nekocode/bot/command"
	"nekocode/bot/contextmgr"
	toolcore "nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/extension/tool/runtime/execution"
	"nekocode/bot/extension/tool/runtime/workspace"
	"nekocode/bot/policy/ledger"
	"nekocode/bot/provider/types"
	"nekocode/bot/session"
	"nekocode/logger"
	"nekocode/mode"
	"nekocode/protocol"
	"nekocode/util/attachment"
	"nekocode/util/filelock"
	"nekocode/util/i18n"
)

func (b *Bot) initSession() {
	b.sess = session.New(b.cwd)
	b.ctxMgr.SetSessionIDProvider(b.sess.CurrentID)
	b.ctxMgr.SetBeforeCompaction(func(compactionID string) error {
		if err := b.saveSession(); err != nil {
			return err
		}
		_, err := b.sess.BackupCurrent(compactionID)
		return err
	})
	// Compaction replaces the active history wholesale, so indexes captured
	// against it (selected-skill message ranges) must not survive the swap.
	b.ctxMgr.SetAfterCompaction(func() {
		if b.cmd != nil {
			b.cmd.ResetSkill()
		}
	})
	b.checkpoints = checkpoint.New("")
	b.setCheckpointView(b.sess.Current())
}

func (b *Bot) registerSessionCommands(p *command.Parser) {
	p.RegisterInfo("goal", "Manage a persistent session goal", func(_ context.Context, _ *command.Command) (string, bool) {
		return goalStatus(b.sess.CurrentGoal()), true
	})
	p.RegisterMenu("goal", func(ctx context.Context, cmd *command.Command) (protocol.CommandMenu, bool) {
		if len(cmd.Args) != 0 {
			return protocol.CommandMenu{}, false
		}
		g := b.sess.CurrentGoal()
		lang := i18n.FromContext(ctx, i18n.Chinese)
		menu := protocol.CommandMenu{Title: lang.Text("会话目标", "Session goal")}
		if g != nil {
			menu.Title += " · " + g.Status
			menu.Items = append(menu.Items, protocol.CommandMenuItem{Label: "查看详情", Description: g.Objective, Value: "/goal", Submit: true})
			for _, op := range []string{"pause", "resume", "accept", "confirm", "refine", "check", "delegate", "clear"} {
				if (op == "confirm" && (g.Status != "review" || g.Proposal == "")) || (op == "accept" && g.Status != "review") {
					continue
				}
				menu.Items = append(menu.Items, protocol.CommandMenuItem{Label: op, Value: "/goal " + op, Submit: op != "refine" && op != "check"})
			}
		}
		menu.Items = append(menu.Items, protocol.CommandMenuItem{Label: "设置目标", Value: "/goal set", Description: "输入目标并开始执行"})
		return menu, true
	})
	p.RegisterInfo("fork", "Fork the current conversation into a new session", func(ctx context.Context, cmd *command.Command) (string, bool) {
		if len(cmd.Args) != 0 {
			return "Usage: /fork", true
		}
		snapshot, err := b.ForkSession(ctx)
		if err != nil {
			return "Failed to fork session: " + err.Error(), true
		}
		if protocol.HasCommandStatusDisplay(ctx) {
			return "", true
		}
		return fmt.Sprintf("Forked session %s from %s (%d history messages). Workspace files are shared. /sessions %s to return.", snapshot.ID, snapshot.ForkedFrom, snapshot.ForkedAtSeq, snapshot.ForkedFrom), true
	})
	resume := func(ctx context.Context, cmd *command.Command) (string, bool) {
		if err := ctx.Err(); err != nil {
			return "Session command cancelled: " + err.Error(), true
		}
		if len(cmd.Args) == 0 {
			return formatSessionList(b.sess.List()), true
		}
		id := cmd.Args[0]
		snapshot, err := b.resumeSession(id)
		if err != nil {
			return fmt.Sprintf("Failed to resume session %s: %v", id, err), true
		}
		if protocol.HasCommandStatusDisplay(ctx) {
			return "", true
		}
		return fmt.Sprintf("Resumed session %s (%d messages restored).", id, snapshot.TranscriptSeq+len(snapshot.Transcript)), true
	}
	p.RegisterInfo("sessions", "Resume a saved session", resume)
	p.RegisterInfo("export", "Export conversation context", func(ctx context.Context, _ *command.Command) (string, bool) {
		if err := ctx.Err(); err != nil {
			return "Export cancelled: " + err.Error(), true
		}
		base, tail, _ := b.ctxMgr.TranscriptTail()
		path, count, err := b.sess.ExportHistoryContext(ctx, base, tail, "")
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return "Export cancelled: " + err.Error(), true
		}
		if err != nil {
			return fmt.Sprintf("Failed to %v", err), true
		}
		if protocol.HasCommandStatusDisplay(ctx) {
			return path, true
		}
		return fmt.Sprintf("Context exported to %s (%d messages)", path, count), true
	})
	menu := func(ctx context.Context, cmd *command.Command) (protocol.CommandMenu, bool) {
		if len(cmd.Args) != 0 {
			return protocol.CommandMenu{}, false
		}
		lang := i18n.FromContext(ctx, i18n.English)
		current := b.sess.CurrentID()
		sessions := b.sess.List()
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
	p.RegisterMenu("sessions", menu)
}

func (b *Bot) saveSession() error {
	return b.persistSession(b.captureCurrentSession())
}

func (b *Bot) persistSession(snapshot *session.Snapshot) error {
	snapshot.TranscriptLazy = true
	if err := b.sess.SavePreservingDraft(snapshot); err != nil {
		return protocol.MarkEvidenceIncomplete(err)
	}
	b.ctxMgr.AcknowledgeTranscript(snapshot.TranscriptBase, snapshot.TranscriptSeq)
	return nil
}

func (b *Bot) captureCurrentSession() *session.Snapshot {
	snapshot := b.sess.Current()
	if snapshot == nil {
		snapshot = b.sess.StartNew()
		b.bindPermissionSession()
		b.bindSessionResources()
	}
	promptTokens, completionTokens := 0, 0
	if ag := b.getAgent(); ag != nil {
		promptTokens, completionTokens = ag.TokenUsage()
	}
	var loadedSkills map[string]bool
	if b.ext != nil {
		loadedSkills = b.ext.Snapshot().LoadedSkills
	}
	snapshot.InteractionMode = string(b.InteractionMode())
	snapshot.CaptureContext(b.ctxMgr.Snapshot(), promptTokens, completionTokens, loadedSkills)
	if b.checkpoints != nil {
		snapshot.CheckpointTurns = b.checkpoints.Index(snapshot.ID)
		snapshot.CheckpointNext = b.checkpoints.Next(snapshot.ID)
	}
	snapshot.Ledger = b.ledgerSnapshot()
	return snapshot
}

// CaptureSessionDraft retains an empty conversation without creating saved
// history. The returned callback restores the same identity and settings.
// Call only while the bot is idle; the host owns the callback's lifetime.
func (b *Bot) CaptureSessionDraft() (func() error, error) {
	b.historyMu.Lock()
	defer b.historyMu.Unlock()
	snapshot := b.captureCurrentSession()
	if !snapshot.IsDraft() {
		return nil, nil
	}
	return func() error {
		b.historyMu.Lock()
		defer b.historyMu.Unlock()
		_, err := b.activateSessionLocked(snapshot.Clone())
		return err
	}, nil
}

func (b *Bot) CurrentSessionID() string { return b.sess.CurrentID() }

func (b *Bot) Conversation() contextmgr.ManagerSnapshot {
	b.historyMu.RLock()
	defer b.historyMu.RUnlock()
	if b.ctxMgr == nil {
		return contextmgr.ManagerSnapshot{}
	}
	snap := b.ctxMgr.Snapshot()
	if snap.TranscriptLazy && snap.TranscriptBase > 0 {
		history, err := b.sess.HistoryRange(1, snap.TranscriptBase)
		if err != nil {
			logger.Log("session: read full transcript: %v", err)
		} else {
			snap.Transcript = append(history, snap.Transcript...)
			snap.TranscriptBase = 0
			snap.TranscriptLazy = false
		}
	}
	return snap
}

func (b *Bot) ResumeSession(id string) error {
	_, err := b.resumeSession(id)
	return err
}

func (b *Bot) resumeSession(id string) (*session.Snapshot, error) {
	b.historyMu.Lock()
	defer b.historyMu.Unlock()
	return b.resumeSessionLocked(id)
}

func (b *Bot) resumeSessionLocked(id string) (*session.Snapshot, error) {
	snapshot, err := b.sess.LoadLazy(id)
	if err != nil {
		return nil, err
	}
	return b.activateSessionLocked(snapshot)
}

func (b *Bot) activateSessionLocked(snapshot *session.Snapshot) (*session.Snapshot, error) {
	id := snapshot.ID
	oldID := b.sess.CurrentID()
	// A history must never silently resume against another project's tools.
	if strings.TrimSpace(snapshot.CWD) == "" {
		return nil, &protocol.SessionError{Code: protocol.SessionCorrupt, Cause: fmt.Errorf("session %s is missing cwd metadata; restore its original absolute cwd in session.json before resuming", id)}
	}
	if b.cwd != "" && !sameProjectDirectory(snapshot.CWD, b.cwd) {
		return nil, fmt.Errorf("session belongs to %q; open that project to resume it", snapshot.CWD)
	}
	if err := b.checkRoleMode(mode.ID(snapshot.InteractionMode)); err != nil {
		return nil, fmt.Errorf("resume session %s without --role to change its saved mode: %w", id, err)
	}
	// Bind the historical projection to the target's permissions and current
	// project definitions. Finish reading it before releasing the old session.
	saved := snapshot.ContextSnapshot()
	if (saved.ContextRole.ID == "" || saved.ContextRole.Revision == "") &&
		(saved.TranscriptBase > 0 || len(saved.Transcript) > 0 || len(saved.Messages) > 0 || saved.Archive != "") {
		return nil, &protocol.SessionError{Code: protocol.SessionCorrupt, Cause: fmt.Errorf("session %s has conversation history without a complete context role identity", id)}
	}
	b.reloadProject()
	var role types.RoleIdentity
	var projected *contextmgr.RoleHistory
	if b.ag != nil && b.ext != nil {
		b.mu.Lock()
		role = b.historyRoleWithPermission(b.permissionModeForSessionLocked(id))
		saved.Budget = b.activeRunModel().EffectiveContextWindow()
		b.mu.Unlock()
		if saved.ContextRole != role || contextmgr.NeedsHistoryRepair(saved.Messages, role) {
			var err error
			projected, err = projectRoleHistory(context.Background(), role, saved, snapshot.WalkHistoryContext)
			if err != nil {
				return nil, err
			}
		}
	}
	if oldID != id {
		if err := b.closeSessionRuntime(oldID); err != nil {
			return nil, err
		}
	}
	if err := b.sess.Activate(snapshot); err != nil {
		return nil, err
	}
	b.bindPermissionSession()
	b.storeInteractionMode(snapshot.InteractionMode)
	b.ctxMgr.Restore(saved)
	b.setCheckpointView(snapshot)
	// Session files may contain a prompt from an older NekoCode version. Keep
	// conversation state, but always pair it with the current stable rules;
	// volatile environment data is injected separately on every Build.
	if b.promptBuilder != nil {
		b.mu.Lock()
		b.refreshSystemPrompt()
		b.mu.Unlock()
	}
	if ag := b.getAgent(); ag != nil {
		ag.RestoreSessionUsage(snapshot.CompletionTokens)
	}
	if b.ext != nil {
		b.ext.ClearLoadedSkills()
		for _, name := range snapshot.LoadedSkills {
			b.ext.MarkSkillLoaded(name)
		}
		// The list carries no per-session state, so re-rendering it here
		// reproduces the same bytes as before the reload (and only differs if
		// the registry itself changed) — the restored prefix stays cached.
		b.ext.RefreshSkillList()
	}
	b.restoreLedger(snapshot.Ledger)
	if b.cmd != nil {
		b.cmd.ResetSkill()
	}
	if role.ID != "" {
		b.applyRoleHistory(types.MessageActor{RoleIdentity: role}, projected)
	}
	b.bindSessionResourcesForSnapshot(true)
	if b.checkpoints != nil {
		// Opening a running session is a read. Only recover interrupted
		// rewinds (which can change workspace files) while holding the lease.
		ctx, release, err := b.sess.BeginWrite(context.Background(), id)
		if errors.Is(err, session.ErrForegroundBusy) || errors.Is(err, session.ErrSessionConflict) {
			return snapshot, nil
		}
		if err != nil {
			return snapshot, &sessionCommitError{operation: "resume", err: err}
		}
		defer release()
		if err := b.restoreWriterCheckpoints(ctx, id); err != nil {
			if errors.Is(err, filelock.ErrWorkspaceBusy) {
				return snapshot, nil
			}
			return snapshot, &sessionCommitError{operation: "resume", err: err}
		}
	}
	return snapshot, nil
}

// Bind the saved index now. Disk recovery runs on first write under the
// session lease, where its error can be returned to the submitter.
func (b *Bot) setCheckpointView(snapshot *session.Snapshot) {
	if b.checkpoints != nil {
		b.checkpoints.ActivateView(snapshot.ID, snapshot.CheckpointTurns, snapshot.CheckpointNext)
		b.deferredCheckpointSession = snapshot.ID
	}
}

// Caller holds historyMu and the writer lease for this snapshot.
func (b *Bot) restoreWriterCheckpoints(ctx context.Context, id string) error {
	// Another window may have crashed after this window last opened the
	// same snapshot. Its checkpoint journal can be newer than session.json.
	paths, err := b.checkpoints.RecoveryPaths(id)
	if err != nil {
		return err
	}
	if paths == nil && b.deferredCheckpointSession != id {
		return b.checkpoints.RecoverNewTurns(id)
	}
	if paths != nil {
		_, release, err := filelock.UseWorkspaceWriter(ctx, b.BackgroundStatePath(id), paths)
		if err != nil {
			return err
		}
		defer release()
	}
	snap := b.sess.Current()
	if err = b.checkpoints.ActivateForWrite(id, snap.CheckpointTurns, snap.CheckpointNext); err != nil {
		return err
	}
	if err = b.recoverCheckpointEvents(id); err != nil {
		return err
	}
	b.deferredCheckpointSession = ""
	return nil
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
	return b.sess.List()
}

func (b *Bot) NewSession() (*session.Snapshot, error) {
	_, err := b.resetConversation()
	if err != nil {
		return nil, err
	}
	return b.sess.Current(), nil
}

func (b *Bot) resetConversation() (string, error) {
	b.historyMu.Lock()
	defer b.historyMu.Unlock()
	if err := b.closeSessionRuntime(b.sess.CurrentID()); err != nil {
		return "", err
	}
	b.reloadProject()
	b.clearConversationState()
	newSession := b.sess.StartNew()
	b.bindPermissionSession()
	b.setCheckpointView(newSession)
	b.bindSessionResources()
	return "New session started.", nil
}

// clearConversationState resets the session-owned conversation state together.
func (b *Bot) clearConversationState() {
	b.deferredCheckpointSession = ""
	b.storeInteractionMode("")
	b.ctxMgr.Reset()
	if ag := b.getAgent(); ag != nil {
		ag.RestoreSessionUsage(0)
	}
	if b.ext != nil {
		b.ext.ClearLoadedSkills()
	}
	if b.cmd != nil {
		b.cmd.ResetSkill()
	}
	if b.policy != nil {
		b.policy.Restore(ledger.Snapshot{})
	}
}

// EnsureSessionIdentity binds the first foreground submission before it is visible to the TUI.
func (b *Bot) EnsureSessionIdentity() string { return b.ensureSessionIdentity() }

func (b *Bot) ensureSessionIdentity() string {

	b.historyMu.Lock()
	defer b.historyMu.Unlock()
	if b.sess == nil {
		return ""
	}
	if b.sess.CurrentID() == "" {
		newSession := b.sess.StartNew()
		b.setCheckpointView(newSession)
	}
	b.bindPermissionSession()
	b.bindSessionResources()
	return b.sess.CurrentID()
}

func (b *Bot) DeleteSession(id string) error {
	b.historyMu.Lock()
	defer b.historyMu.Unlock()
	_, release, err := b.sess.BeginWrite(context.Background(), id)
	if err != nil {
		return err
	}
	defer release()
	deletion, err := session.BeginDeletion(id)
	if err != nil {
		return err
	}
	defer deletion.Close()
	if err := b.closeSessionRuntime(id); err != nil {
		return err
	}
	attachmentDelete, err := attachment.BeginSessionDelete(id)
	if err != nil {
		b.bindSessionResources()
		return fmt.Errorf("stage session image attachments: %w", err)
	}
	if err := deletion.Remove(); err != nil {
		b.bindSessionResources()
		return errors.Join(err, attachmentDelete.Rollback())
	}
	if b.sess.CurrentID() == id {
		b.clearConversationState()
		b.sess.ClearCurrent()
		b.bindSessionResources()
	}
	b.forgetPermissionSession(id)
	var cleanupErrors []error
	if err := attachmentDelete.Commit(); err != nil {
		cleanupErrors = append(cleanupErrors, err)
	}
	if b.checkpoints != nil {
		if err := b.checkpoints.Delete(id); err != nil {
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

func (b *Bot) rewindCheckpoint(ctx context.Context, turn string) (string, error) {
	if b.checkpoints == nil || b.sess == nil {
		return "", fmt.Errorf("checkpoint rewind is unavailable")
	}
	id := b.sess.CurrentID()
	result, err := b.checkpoints.RewindWithWriter(id, turn, func(paths []string) (func(), error) {
		_, release, err := filelock.UseWorkspaceWriter(ctx, b.BackgroundStatePath(id), paths)
		return release, err
	})
	if err != nil {
		// A failed rollback may have left a staged journal for the next writer.
		b.historyMu.Lock()
		b.deferredCheckpointSession = id
		b.historyMu.Unlock()
		var partial *checkpoint.PartialRewindError
		if errors.As(err, &partial) {
			b.invalidateRewindPaths(partial.Changes)
			event := formatPartialRewindEvent(result, err)
			b.ctxMgr.Add("user", event, types.MessageSourceRuntimeEvent)
		}
		return "", err
	}
	b.invalidateRewindPaths(result.Changes)
	event, directories := formatRewindEvent(result)
	b.ctxMgr.Add("user", event, types.MessageSourceRuntimeEvent)
	if err := b.saveSession(); err != nil {
		return "", fmt.Errorf("persist rewind event: %w", err)
	}
	if err := b.checkpoints.AcknowledgeRecovered(b.sess.CurrentID(), result.RewindID); err != nil {
		logger.Log("checkpoint: defer rewind journal cleanup: %v", err)
	}
	label := result.UserMessage
	if label == "" {
		label = "the selected message"
	}
	return fmt.Sprintf("Rewound to %q: %d files across %d directories.", label, len(result.Changes), len(directories)), nil
}

func (b *Bot) recoverCheckpointEvents(sessionID string) error {
	if b.checkpoints == nil {
		return nil
	}
	pending := b.checkpoints.Recovered(sessionID)
	if len(pending) == 0 {
		return nil
	}
	for _, result := range pending {
		if !b.hasRewindEvent(result.RewindID) {
			b.invalidateRewindPaths(result.Changes)
			event, _ := formatRewindEvent(result)
			b.ctxMgr.Add("user", event, types.MessageSourceRuntimeEvent)
		}
	}
	// A failed save can leave the event in the live transcript tail. Persist
	// that tail before acknowledging the journal even when this retry found it.
	if base, end, _ := b.ctxMgr.TranscriptPosition(); end > base {
		if err := b.saveSession(); err != nil {
			return fmt.Errorf("persist recovered rewind event: %w", err)
		}
	}
	for _, result := range pending {
		if err := b.checkpoints.AcknowledgeRecovered(sessionID, result.RewindID); err != nil {
			logger.Log("checkpoint: defer recovered rewind cleanup: %v", err)
		}
	}
	return nil
}

func (b *Bot) hasRewindEvent(rewindID string) bool {
	if rewindID == "" {
		return false
	}
	base, tail, _ := b.ctxMgr.TranscriptTail()
	found := false
	check := func(message types.Message) error {
		if message.Source == types.MessageSourceRuntimeEvent && strings.Contains(message.Content, rewindID) {
			found = true
		}
		return nil
	}
	if err := b.sess.WalkHistory(base, check); err != nil {
		logger.Log("session: rewind event history: %v", err)
	}
	for _, message := range tail {
		_ = check(message)
	}
	return found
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
	return "<workspace_event type=\"checkpoint_rewind_partial\">\n" + string(encoded) + "\n</workspace_event>"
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
	return "<workspace_event type=\"checkpoint_rewind\">\n" + string(encoded) + "\n</workspace_event>", directories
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

func (b *Bot) bindSessionResources() { b.bindSessionResourcesForSnapshot(false) }

func (b *Bot) bindSessionResourcesForSnapshot(reloaded bool) {
	if b.sess == nil {
		return
	}
	id := b.sess.CurrentID()
	var actor types.MessageActor
	var mixed bool
	if b.ctxMgr != nil {
		actor, mixed = b.ctxMgr.RoleState()
	}
	dir := ""
	if id != "" {
		var err error
		dir, err = session.RoleOutputDir(id, actor.RoleIdentity)
		if err != nil {
			logger.Log("bind session output: %v", err)
			return
		}

	}
	scopeChanged := b.sessionOutput.store == nil || b.sessionOutput.id != id || b.sessionOutput.dir != dir || b.sessionOutput.mixed != mixed
	if scopeChanged {
		if b.toolbox != nil && b.sessionOutput.id == id {
			b.toolbox.Workspace().DropSession(id)
		}
		b.sessionOutput.id, b.sessionOutput.dir, b.sessionOutput.mixed = id, dir, mixed
		b.sessionOutput.store = toolcore.NewOutputStore(dir)
	}
	if b.ag != nil {
		b.ag.Executor().ExecutionState().OutputStore = b.sessionOutput.store
	}
	if b.ctxMgr != nil {
		b.ctxMgr.SetOutputStore(b.sessionOutput.store)
	}
	if b.policy != nil {
		b.policy.SetSessionID(id)
	}
	if b.toolbox != nil {
		b.toolbox.SetSessionID(id)
		if id != "" {
			if _, err := b.toolbox.Workspace().AddSessionRoot(dir, workspace.AccessReadOnly); err != nil {
				logger.Log("tool output: restore session access: %v", err)
			}
			if dir, err := attachment.ImageDir(id); err == nil && b.role == nil && !mixed {
				if _, err := b.toolbox.Workspace().AddSessionRoot(dir, workspace.AccessReadOnly); err != nil {
					logger.Log("attachment: grant session image directory %s: %v", id, err)
				}
			} else if (reloaded || scopeChanged) && actor.ID != "" && b.ctxMgr != nil {
				if err := b.restoreRoleImages(id, actor.RoleIdentity); err != nil {
					logger.Log("attachment: restore role access: %v", err)
				}
			}
		}
	}
}

// Only host-recorded references from the owning role revision can restore
// a grant. Text envelopes and user-provided workspace paths confer no access.
func (b *Bot) restoreRoleImages(id string, owner types.RoleIdentity) error {
	dir, err := attachment.ImageDir(id)
	if err != nil {
		return err
	}
	paths := make(map[string]bool)
	collect := func(msg types.Message) {
		if msg.Role != "user" || msg.Source != "user" || msg.Actor.RoleIdentity != owner {
			return
		}
		for _, image := range msg.Images {
			paths[image.Path] = true
		}
		for _, path := range msg.ToolImagePaths {
			paths[path] = true
		}
	}
	base, tail, _ := b.ctxMgr.TranscriptTail()
	if err := b.sess.WalkHistory(base, func(msg types.Message) error {
		collect(msg)
		return nil
	}); err != nil {
		return err
	}
	for _, msg := range tail {
		collect(msg)
	}
	for path := range paths {
		if filepath.Dir(path) != dir {
			continue
		}
		canonical, err := attachment.CanonicalSessionFile(id, path)
		if err == nil {
			err = b.toolbox.Workspace().AllowOutputFiles([]string{canonical})
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			logger.Log("attachment: skipped unavailable session image: %v", err)
		}
	}
	return nil
}

func (b *Bot) closeSessionRuntime(id string) error {
	if id == "" || b.toolbox == nil {
		return nil
	}
	return b.toolbox.CloseSession(id)
}

func (b *Bot) ledgerSnapshot() ledger.Snapshot {
	ag := b.getAgent()
	if ag == nil || ag.Governance() == nil {
		return ledger.Snapshot{}
	}
	return ag.Governance().Snapshot()
}

func (b *Bot) restoreLedger(snapshot ledger.Snapshot) {
	ag := b.getAgent()
	if ag != nil && ag.Governance() != nil {
		ag.Governance().Restore(snapshot)
	}
}

// Checkpoints exposes rewind points independently of command-menu formatting.
func (b *Bot) Checkpoints() ([]protocol.CheckpointInfo, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.checkpointInfos(i18n.English)
}

// checkpointInfos is shared with command menus, whose caller holds b.mu.
func (b *Bot) checkpointInfos(lang i18n.Language) ([]protocol.CheckpointInfo, error) {
	if b.checkpoints == nil || b.sess == nil {
		return nil, errors.New("checkpoints unavailable")
	}
	history, err := b.checkpoints.VisibleHistory(b.sess.CurrentID())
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

// RenameSession updates display metadata without activating the target session.
func (b *Bot) RenameSession(id, name string) error {
	b.historyMu.Lock()
	defer b.historyMu.Unlock()
	_, release, err := b.sess.BeginWrite(context.Background(), id)
	if err != nil {
		return err
	}
	defer release()
	return b.sess.Rename(id, name)
}

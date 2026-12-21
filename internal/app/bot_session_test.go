package app

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nekocode/agent"
	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/internal/attachment"
	"nekocode/internal/command"
	"nekocode/internal/filelock"
	"nekocode/internal/fs"
	"nekocode/internal/i18n"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/session"
	"nekocode/session/checkpoint"
	"nekocode/tools/catalog"
	toolcore "nekocode/tools/core"
	"nekocode/tools/shell"
	"nekocode/tools/workspace"
)

var sessionTestActor = types.MessageActor{RoleIdentity: types.RoleIdentity{ID: "builtin/default", Revision: "test"}}

func TestExportCancelledWhileHistoryIsLockedPreservesPreviousFile(t *testing.T) {
	b := newPersistTestBot(t)
	b.sessions.ctxMgr.Add("user", "new message")
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	if err := b.ResumeSession(b.CurrentSessionID()); err != nil {
		t.Fatal(err)
	}
	locks, err := filepath.Glob(filepath.Join(fs.NekocodeDataDir("locks"), "session-*.lock"))
	if err != nil || len(locks) != 1 {
		t.Fatalf("session lock: %v, %v", locks, err)
	}
	release, err := filelock.Acquire(locks[0])
	if err != nil {
		t.Fatal(err)
	}
	oldPath := session.DefaultExportPath
	exportDir := t.TempDir()
	destination := filepath.Join(exportDir, "saved.json")
	session.DefaultExportPath = destination
	defer func() { session.DefaultExportPath = oldPath }()
	if err := os.WriteFile(destination, []byte("previous export"), 0600); err != nil {
		release()
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	var result string
	go func() {
		defer close(done)
		response, err := b.cmd.Parse("/export").Execute(ctx)
		if err != nil {
			t.Error(err)
		}
		result = response.Output
	}()
	defer func() {
		release()
		<-done
	}()
	for deadline := time.Now().Add(3 * time.Second); ; {
		staging, err := filepath.Glob(filepath.Join(exportDir, ".export-*.json"))
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("waiting for export to start: %v", err)
		}
		if len(staging) != 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !b.sessions.mu.TryLock() {
		t.Fatal("export blocked session changes while waiting for history")
	}
	b.sessions.mu.Unlock()
	cancel()
	select {
	case <-done:
		if !strings.Contains(strings.ToLower(result), "cancel") {
			t.Fatalf("export returned %q", result)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled export continued waiting for the session")
	}
	if got, err := os.ReadFile(destination); err != nil || string(got) != "previous export" {
		t.Fatalf("previous export changed: %q, %v", got, err)
	}
	if entries, err := os.ReadDir(exportDir); err != nil || len(entries) != 1 {
		t.Fatalf("unfinished export left behind: %v, %v", entries, err)
	}
}

func TestSyncSessionGrantsReadOnlyAccessToItsImageDirectory(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	manager := session.New(cwd)
	toolbox := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{})
	t.Cleanup(func() { _ = toolbox.Close() })
	b := &Bot{cwd: cwd, sessions: sessionState{store: manager}, toolbox: toolbox}
	b.bindSessionResources(false)

	dir, err := attachment.ImageDir(manager.CurrentID())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "paste.png")
	if _, _, allowed, err := toolbox.Workspace().CheckRead(path); err != nil || !allowed {
		t.Fatalf("session image is not readable: allowed=%v err=%v", allowed, err)
	}
	if _, _, allowed, err := toolbox.Workspace().CheckWrite(path); err != nil || allowed {
		t.Fatalf("session image directory became writable: allowed=%v err=%v", allowed, err)
	}
}

func TestForkAndDeleteNamedSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	manager := session.New(t.TempDir())
	source := manager.Current()
	source.ID = ".notes"
	source.Messages = []types.Message{{Role: "user", Content: "saved message"}}
	source.Transcript = types.CloneMessages(source.Messages)
	if err := manager.Save(source); err != nil {
		t.Fatal(err)
	}
	fork, err := manager.Fork(t.Context(), source.ID)
	if err != nil {
		t.Fatal(err)
	}
	manager.StartNew()
	b := &Bot{sessions: sessionState{store: manager}}
	if err := b.DeleteSession(source.ID); err != nil {
		t.Fatal(err)
	}
	if exists, err := manager.Exists(source.ID); exists || err != nil {
		t.Fatalf("deleted session: exists=%v, err=%v", exists, err)
	}
	saved, err := manager.Load(fork.ID)
	if err != nil || len(saved.Messages) != 1 || saved.Messages[0].Content != "saved message" {
		t.Fatalf("forked history: %+v, %v", saved, err)
	}
}

func TestDeleteSessionKeepsSessionWhenAttachmentCleanupFails(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".nekocode", "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".nekocode", "tmp", "images"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := session.New(t.TempDir())
	id := manager.CurrentID()
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{})
	defer testutil.Cleanup(t, box.Close)
	b := &Bot{sessions: sessionState{ctxMgr: ctxmgr.New(ctxmgr.Config{}), store: manager}, toolbox: box}
	b.bindSessionResources(false)
	temporary := t.TempDir()
	if _, err := box.Workspace().AddSessionRoot(temporary, workspace.AccessReadOnly); err != nil {
		t.Fatal(err)
	}
	revision := box.Workspace().ApprovalRevision()
	if err := b.DeleteSession(id); err == nil || !strings.Contains(err.Error(), "image attachments") {
		t.Fatalf("DeleteSession error = %v", err)
	}
	if manager.CurrentID() != id {
		t.Fatal("session identity was removed despite attachment cleanup failure")
	}
	if _, _, ok, err := box.Workspace().CheckRead(filepath.Join(temporary, "notes.md")); err != nil || !ok || box.Workspace().ApprovalRevision() != revision {
		t.Fatalf("failed delete changed workspace grants: allowed=%v error=%v", ok, err)
	}
	if err := os.Remove(filepath.Join(home, ".nekocode", "tmp", "images")); err != nil {
		t.Fatal(err)
	}
	if err := b.DeleteSession(id); err != nil {
		t.Fatal(err)
	}
	box.SetSessionID(id)
	if _, _, ok, err := box.Workspace().CheckRead(filepath.Join(temporary, "notes.md")); err != nil || ok {
		t.Fatalf("committed deletion retained workspace grant: allowed=%v error=%v", ok, err)
	}
}

func TestRewindMenuShowsUserMessagesAndChangedFiles(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	manager := session.New(cwd)
	cp := checkpoint.New(t.TempDir())
	testutil.Check(t, cp.Activate(manager.CurrentID(), nil, 0))
	empty, err := cp.BeginMessage(manager.CurrentID(), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.Finish(manager.CurrentID()); err != nil {
		t.Fatal(err)
	}
	turn, err := cp.BeginMessage(manager.CurrentID(), "Update the main entrypoint")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(cwd, "main.go")
	if err := os.WriteFile(path, []byte("before"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cp.Capture(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("after"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cp.Finalize(path); err != nil {
		t.Fatal(err)
	}
	if err := cp.Finish(manager.CurrentID()); err != nil {
		t.Fatal(err)
	}
	if _, err := cp.BeginMessage(manager.CurrentID(), "Review the result"); err != nil {
		t.Fatal(err)
	}
	if err := cp.Finish(manager.CurrentID()); err != nil {
		t.Fatal(err)
	}

	contextManager := ctxmgr.New(ctxmgr.Config{})
	b := &Bot{cwd: cwd, sessions: sessionState{ctxMgr: contextManager, store: manager, checkpoints: cp}}
	parser := command.NewParser()
	parser.RegisterInfo("rewind", "", func(context.Context, string) string { return "" })
	b.registerCommandMenus(parser)
	menu, ok := parser.Menu(context.Background(), "/rewind")
	if !ok || len(menu.Items) != 3 || menu.Items[0].Label != "Review the result" ||
		!strings.Contains(menu.Items[0].Description, "Latest message") ||
		!strings.Contains(menu.Items[0].Description, "0 files") ||
		menu.Items[1].Value != "/rewind "+turn || menu.Items[1].Label != "Update the main entrypoint" ||
		!menu.Items[1].Submit || !strings.Contains(menu.Items[1].Description, "1 messages ago") ||
		!strings.Contains(menu.Items[1].Description, "1 files · +0 ~1 -0") ||
		menu.Items[2].Label != "Checkpoint "+empty || !strings.Contains(menu.Items[2].Description, "2 messages ago") {
		t.Fatalf("rewind menu = %+v, %v", menu, ok)
	}
	zh, ok := parser.Menu(i18n.WithLanguage(t.Context(), i18n.Chinese), "/rewind")
	if !ok || len(zh.Items) != 3 || zh.Items[0].Label != menu.Items[0].Label ||
		!strings.Contains(zh.Items[1].Description, "1 条消息前") ||
		!strings.Contains(zh.Items[1].Description, "1 个文件") || zh.Items[2].Label != "检查点 "+empty {
		t.Fatalf("Chinese rewind menu: %+v", zh)
	}

	points, err := b.Checkpoints()
	if err != nil || len(points) != len(menu.Items) {
		t.Fatalf("checkpoints=%+v err=%v", points, err)
	}
	for i, point := range points {
		if point.ID != strings.TrimPrefix(menu.Items[i].Value, "/rewind ") || point.Label != menu.Items[i].Label || point.Description != menu.Items[i].Description {
			t.Fatalf("checkpoint and menu disagree: %+v %+v", point, menu.Items[i])
		}
	}

	message, err := b.rewindCheckpoint(t.Context(), turn)
	if err != nil || !strings.Contains(message, `Rewound to "Update the main entrypoint"`) || !strings.Contains(message, "1 files across 1 directories") {
		t.Fatalf("rewind = %q, %v", message, err)
	}
	messages := contextManager.Snapshot().Messages
	event := messages[len(messages)-1]
	if event.Source != types.MessageSourceRuntimeEvent ||
		!strings.Contains(event.Content, `"rewind_id": ".rewind-`) ||
		!strings.Contains(event.Content, filepath.ToSlash(path)) ||
		!strings.Contains(event.Content, filepath.ToSlash(cwd)) ||
		!strings.Contains(event.Content, `"action": "restored_previous_file"`) {
		t.Fatalf("rewind event = %+v", event)
	}
	if pending := cp.Recovered(manager.CurrentID()); len(pending) != 0 {
		t.Fatalf("persisted rewind journal was not acknowledged: %+v", pending)
	}
}

func TestInitSessionBacksUpSnapshotBeforeCompaction(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := &Bot{cwd: t.TempDir()}
	b.initSessionState(ctxmgr.Config{
		Summarizer: func([]types.Message, string) (string, error) {
			return "<summary>durable summary of the earlier conversation messages</summary>", nil
		},
	})
	for range 8 {
		b.sessions.ctxMgr.Add("user", "old question")
		b.sessions.ctxMgr.Add("assistant", "old answer")
	}
	if applied, err := b.sessions.ctxMgr.Summarize(context.Background()); err != nil || !applied {
		t.Fatalf("compact = %v, %v", applied, err)
	}
	backups, err := filepath.Glob(filepath.Join(fs.NekocodeHome(), "sessions", b.sessions.store.CurrentID(), "backups", "pre-compact-*", "messages.*.json"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("backups = %v, %v", backups, err)
	}
	data, err := os.ReadFile(backups[0])
	if err != nil || !strings.Contains(string(data), `"old question"`) {
		t.Fatalf("pre-compaction backup missing history: %v", err)
	}
	page, err := b.HistoryPage(0, 16, session.HistoryPageBytes)
	if got := b.sessions.ctxMgr.Snapshot(); err != nil || page.Total != 16 || len(page.Messages) != 16 || len(got.Messages) >= 16 {
		t.Fatalf("transcript/context after compaction = %d/%d, %v", len(page.Messages), len(got.Messages), err)
	}
}

type failingSummaryHost struct{ subagentDemoHost }

func (*failingSummaryHost) Step(ev protocol.StepEvent) {
	if ev.Action == protocol.StepActionRunSummary {
		panic("summary receiver failed")
	}
}

func TestRunPanicDoesNotBlockNextCheckpoint(t *testing.T) {
	t.Chdir(t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"choices":[{"index":0,"delta":{"content":"ok"}}]}

data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}

data: [DONE]

`)
	}))
	defer server.Close()
	b := newPersistTestBot(t)
	cfg := b.Configuration()
	cfg.Providers[0].BaseURL = server.URL + "/v1"
	cfg.Providers[0].Protocol = "openai"
	testutil.Check(t, b.ApplyConfiguration(cfg))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	func() {
		defer func() {
			if recovered := recover(); recovered != "summary receiver failed" {
				t.Fatalf("unexpected run outcome: %v", recovered)
			}
		}()
		_, _ = b.Run(ctx, "first", nil, &failingSummaryHost{})
	}()
	if out, err := b.Run(ctx, "second", nil, &subagentDemoHost{}); err != nil || out != "ok" {
		t.Fatalf("next turn after host panic: output=%q err=%v", out, err)
	}
}

func TestCheckpointChangeHelpersDoNotTreatUnknownAsModified(t *testing.T) {
	turn := checkpoint.TurnInfo{Changes: []checkpoint.FileChange{
		{Kind: checkpoint.ChangeCreated},
		{Kind: checkpoint.ChangeModified},
		{Kind: checkpoint.ChangeDeleted},
		{Kind: checkpoint.ChangeKind("renamed")},
	}}
	created, modified, deleted := checkpointChangeCounts(turn)
	if created != 1 || modified != 1 || deleted != 1 {
		t.Fatalf("change counts = +%d ~%d -%d", created, modified, deleted)
	}
}

func sessionWithPendingRewind(t *testing.T) (*session.Manager, string, string, checkpoint.Result) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	checkpointRoot := t.TempDir()
	manager := session.New(cwd)
	sessionID := manager.CurrentID()
	cp := checkpoint.New(checkpointRoot)
	testutil.Check(t, cp.Activate(sessionID, nil, 0))
	path := filepath.Join(cwd, "state.txt")
	if err := os.WriteFile(path, []byte("before"), 0o644); err != nil {
		t.Fatal(err)
	}
	turn, err := cp.BeginMessage(sessionID, "change state")
	if err != nil {
		t.Fatal(err)
	}
	if err := cp.Capture(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("after"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cp.Finalize(path); err != nil {
		t.Fatal(err)
	}
	if err := cp.Finish(sessionID); err != nil {
		t.Fatal(err)
	}
	snapshot := manager.Current()
	snapshot.ContextRole = sessionTestActor.RoleIdentity
	snapshot.Messages = []types.Message{{Role: "user", Actor: sessionTestActor, Content: "change state"}}
	snapshot.CheckpointTurns = cp.Index(sessionID)
	snapshot.CheckpointNext = cp.Next(sessionID)
	if err := manager.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	result, err := cp.Rewind(sessionID, turn)
	if err != nil {
		t.Fatal(err)
	}
	if len(cp.Recovered(sessionID)) != 1 {
		t.Fatal("committed rewind journal was not retained for session recovery")
	}

	return manager, cwd, checkpointRoot, result
}

func hasRewindEvent(t *testing.T, b *Bot, id string) bool {
	t.Helper()
	recorded, err := b.sessions.rewindReceipts(t.Context())
	testutil.Check(t, err)
	return recorded[id]
}

func TestRecoveryRequiresTheCommittedRewindIdentity(t *testing.T) {
	manager, cwd, root, result := sessionWithPendingRewind(t)
	snap := manager.Current()
	cp := checkpoint.New(root)
	testutil.Check(t, cp.Activate(snap.ID, snap.CheckpointTurns, snap.CheckpointNext))
	b := &Bot{cwd: cwd, sessions: sessionState{ctxMgr: ctxmgr.New(ctxmgr.Config{}), store: manager, checkpoints: cp}}
	truncated := snap.ContextSnapshot()
	truncated.TranscriptLazy, truncated.TranscriptBase, truncated.Transcript = true, snap.TranscriptSeq+1, nil
	b.sessions.ctxMgr.Restore(truncated)
	if err := b.recoverCheckpointEvents(t.Context(), snap.ID); err == nil || len(cp.Recovered(snap.ID)) != 1 {
		t.Fatalf("unreadable prefix consumed recovery: %v", err)
	}
	b.sessions.ctxMgr.Restore(snap.ContextSnapshot())
	other := result
	other.RewindID = "another-rewind"
	other.UserMessage = "compare with " + result.RewindID
	event, _ := formatRewindEvent(other)
	b.sessions.ctxMgr.Add("user", event, types.MessageSourceRuntimeEvent)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := b.recoverCheckpointEvents(cancelled, snap.ID); !errors.Is(err, context.Canceled) || len(cp.Recovered(snap.ID)) != 1 {
		t.Fatalf("cancelled scan consumed recovery: %v", err)
	}
	testutil.Check(t, b.recoverCheckpointEvents(t.Context(), snap.ID))
	saved, err := manager.Load(snap.ID)
	testutil.Check(t, err)
	want, _ := formatRewindEvent(result)
	for _, msg := range saved.Transcript {
		if msg.Source == types.MessageSourceRuntimeEvent && msg.Content == want {
			return
		}
	}
	t.Fatal("another event mentioning the rewind ID suppressed the recovery receipt")
}

func TestRecoveredRewindRetriesSessionSaveBeforeAcknowledging(t *testing.T) {
	manager, cwd, root, result := sessionWithPendingRewind(t)
	id := manager.CurrentID()
	cp := checkpoint.New(root)
	snap := manager.Current()
	if err := cp.Activate(id, snap.CheckpointTurns, snap.CheckpointNext); err != nil {
		t.Fatal(err)
	}
	b := &Bot{cwd: cwd, sessions: sessionState{ctxMgr: ctxmgr.New(ctxmgr.Config{}), store: manager, checkpoints: cp}}
	b.sessions.ctxMgr.Restore(snap.ContextSnapshot())

	directory := filepath.Join(fs.NekocodeDataDir("sessions"), id)
	original := directory + ".saved"
	if err := os.Rename(directory, original); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(directory, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := b.recoverCheckpointEvents(t.Context(), id); err == nil || len(cp.Recovered(id)) != 1 {
		t.Fatalf("failed save returned %v, pending = %v", err, cp.Recovered(id))
	}
	if err := os.Remove(directory); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(original, directory); err != nil {
		t.Fatal(err)
	}
	if err := b.recoverCheckpointEvents(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	persisted, err := manager.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, message := range persisted.Transcript {
		if message.Source == types.MessageSourceRuntimeEvent && strings.Contains(message.Content, result.RewindID) {
			count++
		}
	}
	if count != 1 || len(cp.Recovered(id)) != 0 {
		t.Fatalf("durable events = %d, pending = %v", count, cp.Recovered(id))
	}
}

func TestResumePersistsCommittedRewindEventBeforeAcknowledgingJournal(t *testing.T) {
	manager, cwd, checkpointRoot, result := sessionWithPendingRewind(t)
	sessionID := manager.CurrentID()
	reloadedCP := checkpoint.New(checkpointRoot)
	b := &Bot{cwd: cwd, sessions: sessionState{ctxMgr: ctxmgr.New(ctxmgr.Config{}), store: manager, checkpoints: reloadedCP}}
	if _, err := b.resumeSession(sessionID); err != nil {
		t.Fatal(err)
	}
	if !hasRewindEvent(t, b, result.RewindID) {
		t.Fatal("resume did not append the committed rewind workspace event")
	}
	if pending := reloadedCP.Recovered(sessionID); len(pending) != 0 {
		t.Fatalf("recovered journal was not acknowledged: %+v", pending)
	}
	persisted, err := manager.Load(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, message := range persisted.Messages {
		found = found || strings.Contains(message.Content, result.RewindID)
	}
	if !found {
		t.Fatal("recovered rewind event was not persisted in the session")
	}
}

func TestSessionCommandResumesDirectManager(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()

	seed := session.New(cwd)
	target := seed.Current()
	target.ContextRole = sessionTestActor.RoleIdentity
	target.Messages = []types.Message{{Role: "user", Actor: sessionTestActor, Content: "hello"}}
	if err := seed.Save(target); err != nil {
		t.Fatal(err)
	}

	contextManager := ctxmgr.New(ctxmgr.Config{})
	manager := session.New(cwd)

	b := &Bot{sessions: sessionState{ctxMgr: contextManager, store: manager}}
	parser := command.NewParser()
	b.registerSessionCommands(parser)
	menu, ok := parser.Menu(context.Background(), "/sessions")
	if !ok || len(menu.Items) != 1 || menu.Items[0].Key != target.ID || menu.Items[0].Value != "/sessions "+target.ID {
		t.Fatalf("sessions menu = %+v, %v", menu, ok)
	}
	if result, err := parser.Parse("/sessions " + target.ID).Execute(t.Context()); err != nil || result.Action != protocol.CommandHandled {
		t.Fatal("sessions command was not handled")
	}
	if manager.CurrentID() != target.ID {
		t.Fatalf("current session = %q, want %q", manager.CurrentID(), target.ID)
	}
}

func TestSessionCommandsShowForkSourceStatus(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	manager := session.New(t.TempDir())
	source := manager.Current()
	source.Messages = []types.Message{{Role: "user", Content: "source"}}
	if err := manager.Save(source); err != nil {
		t.Fatal(err)
	}
	branch := manager.StartNew()
	branch.ForkedFrom = source.ID
	branch.Messages = []types.Message{{Role: "user", Content: "branch"}}
	if err := manager.Save(branch); err != nil {
		t.Fatal(err)
	}

	b := &Bot{sessions: sessionState{store: manager}}
	parser := command.NewParser()
	b.registerSessionCommands(parser)
	findDescription := func() string {
		t.Helper()
		menu, ok := parser.Menu(context.Background(), "/sessions")
		if !ok {
			t.Fatal("sessions menu was not returned")
		}
		for _, item := range menu.Items {
			if item.Key == branch.ID {
				return item.Description
			}
		}
		t.Fatalf("branch %s missing from menu: %+v", branch.ID, menu.Items)
		return ""
	}
	if description := findDescription(); !strings.Contains(description, "from "+source.ID) || strings.Contains(description, "source deleted") {
		t.Fatalf("existing-source description = %q", description)
	}

	if err := manager.Delete(source.ID); err != nil {
		t.Fatal(err)
	}
	if description := findDescription(); !strings.Contains(description, "from "+source.ID) || !strings.Contains(description, "source deleted") {
		t.Fatalf("deleted-source description = %q", description)
	}
	response, cmdErr := parser.Parse("/sessions").Execute(t.Context())
	if cmdErr != nil || response.Action != protocol.CommandHandled || !strings.Contains(response.Output, "from "+source.ID) || !strings.Contains(response.Output, "source deleted") {
		t.Fatalf("deleted-session text = %q, err=%v", response.Output, cmdErr)
	}
}

func TestEnsureSessionIdentitySyncsManagedProcesses(t *testing.T) {
	manager := session.New(t.TempDir())
	manager.ClearCurrent()
	toolbox := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{})
	t.Cleanup(func() { _ = toolbox.Close() })
	b := &Bot{sessions: sessionState{store: manager}, toolbox: toolbox}

	b.EnsureSessionIdentity()
	if manager.CurrentID() == "" {
		t.Fatal("session identity was not created")
	}
	registered, err := toolbox.Registry.Get("shell")
	if err != nil {
		t.Fatal(err)
	}
	shellTool := registered.(*shell.ShellTool)
	if shellTool.CurrentSessionID() != manager.CurrentID() {
		t.Fatalf("shell owner = %q, session = %q", shellTool.CurrentSessionID(), manager.CurrentID())
	}
}

func TestBotNewAndDeleteSessionResetCurrentConversation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	contextManager := ctxmgr.New(ctxmgr.Config{})
	contextManager.Restore(ctxmgr.ManagerSnapshot{
		Archive: "old summary", Messages: []types.Message{{Role: "user", Content: "old conversation"}},
	})
	manager := session.New(cwd)
	b := &Bot{cwd: cwd, sessions: sessionState{ctxMgr: contextManager, store: manager, checkpoints: checkpoint.New(t.TempDir())}}

	meta, err := b.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if meta.ID == "" || manager.CurrentID() != meta.ID {
		t.Fatalf("new session = %#v, current = %q", meta, manager.CurrentID())
	}
	if got := len(contextManager.Snapshot().Messages); got != 0 {
		t.Fatalf("new session retained %d old messages", got)
	}
	if archive := contextManager.Snapshot().Archive; archive != "" {
		t.Fatalf("new session retained old archive %q", archive)
	}

	if err := b.DeleteSession(meta.ID); err != nil {
		t.Fatal(err)
	}
	if manager.CurrentID() != "" {
		t.Fatalf("deleted session remained current: %q", manager.CurrentID())
	}

	draft := b.captureCurrentSession()
	if draft.ID == "" || draft.ID == meta.ID || b.sessions.output.id != draft.ID {
		t.Fatalf("replacement draft %q: output=%q", draft.ID, b.sessions.output.id)
	}
}

func TestResetConversationStopsOldSessionProcesses(t *testing.T) {
	cwd := t.TempDir()
	manager := session.New(cwd)
	toolbox := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{})
	t.Cleanup(func() { _ = toolbox.Close() })
	oldID := manager.CurrentID()
	toolbox.SetSessionID(oldID)
	b := &Bot{
		cwd: cwd, sessions: sessionState{ctxMgr: ctxmgr.New(ctxmgr.Config{}), store: manager}, toolbox: toolbox,
	}

	registered, err := toolbox.Registry.Get("shell")
	if err != nil {
		t.Fatal(err)
	}
	shellTool := registered.(*shell.ShellTool)
	shellTool.SetInitialWait(200 * time.Millisecond)
	ctx := workspace.WithManager(context.Background(), toolbox.Workspace())
	if _, err := shellTool.Execute(ctx, map[string]any{"command": "sleep 5", "name": "service"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(shellTool.ProcessSummary(), "service(running") {
		t.Fatalf("managed process did not start: %q", shellTool.ProcessSummary())
	}

	if _, err := b.NewSession(); err != nil {
		t.Fatal(err)
	}
	shellTool.SetSessionID(oldID)
	if strings.Contains(shellTool.ProcessSummary(), "(running") {
		t.Fatalf("old session process survived reset: %q", shellTool.ProcessSummary())
	}
}

func TestSessionOutputAccessSurvivesReloadAndSwitchesWithSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	manager := session.New(cwd)
	firstID := manager.CurrentID()
	dir, err := session.RoleOutputDir(firstID, types.RoleIdentity{})
	if err != nil {
		t.Fatal(err)
	}
	path, err := toolcore.NewOutputStore(dir).PreserveOutput("saved evidence")
	if err != nil {
		t.Fatal(err)
	}
	// A fresh toolbox models a process which has no in-memory file grants.
	toolbox := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(cwd, nil)})
	t.Cleanup(func() { _ = toolbox.Close() })
	contextManager := ctxmgr.New(ctxmgr.Config{})
	activeAgent := agent.New(context.Background(), agent.Config{Context: contextManager, Tools: toolbox.Registry})
	b := &Bot{cwd: cwd, sessions: sessionState{ctxMgr: contextManager, store: manager}, toolbox: toolbox, ag: activeAgent}
	b.bindSessionResources(false)
	firstStore := activeAgent.Executor().ExecutionState().OutputStore
	b.bindSessionResources(false)
	if activeAgent.Executor().ExecutionState().OutputStore != firstStore {
		t.Fatal("rebinding the same session replaced its output store")
	}
	activeDir, err := activeAgent.Executor().ExecutionState().OutputStore.Directory()
	if err != nil || activeDir != dir {
		t.Fatal("executor store was not bound to the session")
	}
	contextManager.AddToolResultsBatch([]ctxmgr.ToolResultMsg{{ToolName: "read", Message: types.Message{Content: strings.Repeat("x", 32768), ToolCallID: "call"}}})
	generated := contextManager.Snapshot().Messages[0].ToolOutput.Path
	if filepath.Dir(generated) != dir {
		t.Fatal("context and executor use different output stores")
	}
	if _, _, allowed, err := toolbox.Workspace().CheckRead(path); err != nil || !allowed {
		t.Fatal("reloaded session cannot read its output")
	}
	if _, _, allowed, err := toolbox.Workspace().CheckWrite(path); err != nil || allowed {
		t.Fatal("output store is writable through tool grants")
	}
	// Rebuilding the agent must preserve the store owned by this session.
	b.ag = agent.New(context.Background(), agent.Config{Context: contextManager, Tools: toolbox.Registry})
	b.bindSessionResources(false)
	if b.ag.Executor().ExecutionState().OutputStore != firstStore {
		t.Fatal("agent rebuild replaced the session's output store")
	}
	manager.StartNew()
	b.bindSessionResources(false)
	if _, _, allowed, err := toolbox.Workspace().CheckRead(path); err != nil || allowed {
		t.Fatal("new session can read previous session output")
	}
	newStore := b.ag.Executor().ExecutionState().OutputStore
	if newStore == firstStore {
		t.Fatal("session switch retained previous output store")
	}
	manager.ClearCurrent()
	contextManager.Reset()
	b.bindSessionResources(false)
	if b.ag.Executor().ExecutionState().OutputStore == newStore {
		t.Fatal("clearing the session retained the deleted session's store")
	}
	contextManager.AddToolResultsBatch([]ctxmgr.ToolResultMsg{{ToolName: "read", Message: types.Message{Content: strings.Repeat("x", 32768), ToolCallID: "fallback"}}})
	fallback := contextManager.Snapshot().Messages[0].ToolOutput.Path
	fallbackDir, err := b.ag.Executor().ExecutionState().OutputStore.Directory()
	if err != nil || filepath.Dir(fallback) != fallbackDir || fallbackDir == dir {
		t.Fatal("context and executor did not switch to the same fallback store")
	}
}

func TestSessionCompletionUsageIsRestoredRatherThanAccumulated(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	manager := session.New(cwd)
	first := manager.Current()
	first.ContextRole = sessionTestActor.RoleIdentity
	first.Messages = []types.Message{{Role: "user", Actor: sessionTestActor, Content: "first task"}}
	first.CompletionTokens = 17
	if err := manager.Save(first); err != nil {
		t.Fatal(err)
	}
	second := manager.StartNew()
	second.ContextRole = sessionTestActor.RoleIdentity
	second.Messages = []types.Message{{Role: "user", Actor: sessionTestActor, Content: "second task"}}
	second.CompletionTokens = 41
	if err := manager.Save(second); err != nil {
		t.Fatal(err)
	}
	contextManager := ctxmgr.New(ctxmgr.Config{})
	activeAgent := agent.New(context.Background(), agent.Config{Context: contextManager})
	activeAgent.AddCompletionTokens(100)
	b := &Bot{cwd: cwd, sessions: sessionState{ctxMgr: contextManager, store: manager}, ag: activeAgent}
	for _, snapshot := range []*session.Snapshot{first, first, second, first} {
		if _, err := b.resumeSession(snapshot.ID); err != nil {
			t.Fatal(err)
		}
		if got := activeAgent.Metrics(); got.CompletionTokens != snapshot.CompletionTokens || got.TurnCompletion != 0 {
			t.Fatalf("session %s usage = %d/%d, want %d/0", snapshot.ID, got.CompletionTokens, got.TurnCompletion, snapshot.CompletionTokens)
		}
	}
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	persisted, err := manager.Load(first.ID)
	if err != nil || persisted.CompletionTokens != first.CompletionTokens {
		t.Fatalf("restored usage was persisted incorrectly: %+v %v", persisted, err)
	}
	if _, err := b.NewSession(); err != nil {
		t.Fatal(err)
	}
	if got := activeAgent.Metrics(); got.CompletionTokens != 0 || got.TurnCompletion != 0 {
		t.Fatalf("new session inherited usage: %+v", got)
	}
	activeAgent.AddCompletionTokens(23)
	currentID := manager.CurrentID()
	if err := b.DeleteSession(currentID); err != nil {
		t.Fatal(err)
	}
	if got := activeAgent.Metrics(); got.CompletionTokens != 0 || got.TurnCompletion != 0 {
		t.Fatalf("deleted session retained usage: %+v", got)
	}
}

func TestResumeReportsCommittedStateWhenRewindPersistenceFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires filesystem permission enforcement")
	}
	manager, cwd, checkpointRoot, result := sessionWithPendingRewind(t)
	targetID := manager.CurrentID()
	manager.StartNew()
	dir := filepath.Join(fs.NekocodeHome(), "sessions", targetID)
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	b := &Bot{cwd: cwd, sessions: sessionState{ctxMgr: ctxmgr.New(ctxmgr.Config{}), store: manager, checkpoints: checkpoint.New(checkpointRoot)}}
	snapshot, err := b.resumeSession(targetID)
	var committed interface{ MutationCommitted() bool }
	if !errors.Is(err, os.ErrPermission) || !errors.As(err, &committed) || !committed.MutationCommitted() {
		t.Fatalf("committed restore was reported as an ordinary failure: %v", err)
	}
	if snapshot == nil || snapshot.ID != targetID || manager.CurrentID() != targetID || !hasRewindEvent(t, b, result.RewindID) {
		t.Fatal("committed session and recovered state were lost")
	}
	if len(b.sessions.checkpoints.Recovered(targetID)) != 1 {
		t.Fatal("failed persistence acknowledged the recovery journal")
	}
}

func TestCaptureSessionDraftDoesNotShadowPersistedGoal(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := &Bot{sessions: sessionState{ctxMgr: ctxmgr.New(ctxmgr.Config{}), store: session.New(t.TempDir())}}
	snapshot := b.sessions.store.Current()
	snapshot.Goal = &session.Goal{Objective: "review the release", Status: "paused"}
	if err := b.sessions.store.SavePreservingDraft(snapshot); err != nil {
		t.Fatal(err)
	}
	draft, err := b.CaptureSessionDraft()
	if err != nil {
		t.Fatal(err)
	}
	if draft != nil {
		t.Fatal("goal-only session would be restored from a stale draft instead of its durable record")
	}
}

func TestSessionDraftRestoresChangesSavedInAnotherWindow(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	b.EnsureSessionIdentity()
	restore, err := b.CaptureSessionDraft()
	if err != nil || restore == nil {
		t.Fatalf("capture: %v", err)
	}
	saved := b.sessions.store.Current()
	_, err = b.NewSession()
	testutil.Check(t, err)
	saved.Goal = &session.Goal{Objective: "review the release", Status: "paused"}
	testutil.Check(t, session.New(b.cwd).Save(saved))
	testutil.Check(t, restore())
	got := b.sessions.store.Current()
	if got.ID != saved.ID || got.Goal == nil || got.Goal.Objective != saved.Goal.Objective {
		t.Fatalf("draft hid a newer saved goal: id=%q goal=%v", got.ID, got.Goal)
	}
}

func TestCancelledRunPersistsWithoutStartingTailCompaction(t *testing.T) {
	b := newPersistTestBot(t)
	b.sessions.ctxMgr.ConfigureModel(ctxmgr.ModelContext{Window: 2000, AutoCompactPercent: 1})
	for range 8 {
		b.sessions.ctxMgr.Add("user", "old question")
		b.sessions.ctxMgr.Add("assistant", "old answer")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := b.Run(ctx, "inspect", nil, &subagentDemoHost{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	backups, err := filepath.Glob(filepath.Join(fs.NekocodeHome(), "sessions", b.CurrentSessionID(), "backups", "pre-compact-*"))
	if err != nil || len(backups) != 0 {
		t.Fatalf("cancelled run entered compaction: %v, %v", backups, err)
	}
	saved, err := b.sessions.store.Load(b.CurrentSessionID())
	if err != nil || len(saved.Transcript) < 16 {
		t.Fatalf("history after cancellation: %v, %v", saved, err)
	}
}

func TestAlreadyOpenSessionFindsAnotherWritersUnsavedCheckpoint(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	manager := session.New(t.TempDir())
	id := manager.CurrentID()
	snapshot := manager.Current()
	snapshot.ContextRole = sessionTestActor.RoleIdentity
	snapshot.Messages = []types.Message{{Role: "user", Actor: sessionTestActor, Content: "saved conversation"}}
	if err := manager.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	b := &Bot{sessions: sessionState{store: manager, checkpoints: checkpoint.New(root)}}
	other := checkpoint.New(root)
	if _, err := other.BeginMessage(id, "message before interruption"); err != nil {
		t.Fatal(err)
	}
	// The writer exits without saving the session's new checkpoint index.
	_, release, err := b.beginCurrentWrite(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	turn, err := b.sessions.checkpoints.BeginMessage(id, "continue")
	if err != nil || turn != "2" {
		t.Fatalf("next turn = %q, %v", turn, err)
	}
	history, err := b.sessions.checkpoints.VisibleHistory(id)
	if err != nil || len(history) != 2 || history[1].UserMessage != "message before interruption" {
		t.Fatalf("recovered history = %v, %v", history, err)
	}
}

func TestStartupKeepsImagesDuringSessionRecovery(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	seedPersistConfig(t)
	cwd := t.TempDir()
	manager := session.New(cwd)
	writer := manager.Current()
	imageDir, err := attachment.ImageDir(writer.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(imageDir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(imageDir, "saved.png")
	if err := os.WriteFile(path, []byte("saved image"), 0600); err != nil {
		t.Fatal(err)
	}
	writer.Messages = []types.Message{{Role: "user", Content: "see image", Images: []types.MessageImage{{Path: path}}}}
	writer.Transcript = types.CloneMessages(writer.Messages)
	if err := manager.Save(writer); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(fs.NekocodeDataDir("sessions"), writer.ID, "session.json")); err != nil {
		t.Fatal(err)
	}
	b, err := NewAt(cwd)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, b.Close)
	if err := manager.Save(writer); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "saved image" {
		t.Fatalf("recovered conversation lost its attachment: %q, %v", data, err)
	}
}

func BenchmarkCaptureCurrentSession(b *testing.B) {
	store := session.New(b.TempDir())
	bot := &Bot{sessions: sessionState{ctxMgr: ctxmgr.New(ctxmgr.Config{ContextWindow: 128000}), store: store}}
	snapshot := store.StartNew()
	for range 512 {
		snapshot.Messages = append(snapshot.Messages,
			types.Message{Role: "user", Content: "follow up"},
			types.Message{Role: "assistant", Content: "answer"})
	}
	snapshot.TranscriptLazy = true
	snapshot.TranscriptBase = len(snapshot.Messages)
	snapshot.TranscriptSeq = snapshot.TranscriptBase
	if err := store.Activate(snapshot); err != nil {
		b.Fatal(err)
	}
	bot.sessions.ctxMgr.Restore(snapshot.ContextSnapshot())
	b.ReportAllocs()
	for b.Loop() {
		if len(bot.captureCurrentSession().Messages) != len(snapshot.Messages) {
			b.Fatal("lost message history")
		}
	}
}

package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"nekocode/protocol"
	controlruntime "nekocode/runtime"
	"nekocode/util/attachment"
)

func TestSaveClipboardImageUsesSessionTemporaryDirectory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	runner := &imageSessionRunner{cwd: t.TempDir()}
	rt := controlruntime.New(runner, controlruntime.ServiceGroups{
		Models: controlruntime.ModelsServices{
			ImageAttachmentsEnabled: func() bool { return true },
		},
		Sessions: controlruntime.SessionsServices{
			CurrentSessionID: runner.CurrentSessionID,
			ListSessions:     runner.ListSessions,
			SessionMessages:  runner.SessionMessages,
		},
	})
	app := &App{ctx: context.Background(), rt: rt}
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0, 'I', 'H', 'D', 'R'}

	path, err := app.SaveClipboardImage("data:image/png;base64," + base64.StdEncoding.EncodeToString(png))
	if err != nil {
		t.Fatal(err)
	}
	wantDir := filepath.Join(home, ".nekocode", "tmp", "images", "session_1")
	if filepath.Dir(path) != wantDir {
		t.Fatalf("saved path = %q, want directory %q", path, wantDir)
	}
	if _, ok := app.pendingImages[path]; !ok {
		t.Fatal("saved draft image was not tracked for shutdown cleanup")
	}
	if err := app.DeleteClipboardImage(path); err != nil {
		t.Fatal(err)
	}
	if _, ok := app.pendingImages[path]; ok {
		t.Fatal("deleted draft image remained tracked")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("draft image still exists: %v", err)
	}
}

func TestSaveClipboardImageRequiresConfiguredUnderstandingModel(t *testing.T) {
	runner := &imageSessionRunner{cwd: t.TempDir()}
	rt := controlruntime.New(runner, controlruntime.ServiceGroups{
		Sessions: controlruntime.SessionsServices{
			CurrentSessionID: runner.CurrentSessionID,
			ListSessions:     runner.ListSessions,
			SessionMessages:  runner.SessionMessages,
		},
	})
	app := &App{ctx: context.Background(), rt: rt}
	if _, err := app.SaveClipboardImage("data:image/png;base64,anything"); err == nil || !strings.Contains(err.Error(), "image_understand_models") {
		t.Fatalf("SaveClipboardImage error = %v", err)
	}
}

func TestDeleteClipboardImageRejectsUntrackedSessionImage(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	runner := &imageSessionRunner{cwd: t.TempDir()}
	rt := controlruntime.New(runner, controlruntime.ServiceGroups{
		Sessions: controlruntime.SessionsServices{
			CurrentSessionID: runner.CurrentSessionID,
			ListSessions:     runner.ListSessions,
			SessionMessages:  runner.SessionMessages,
		},
	})
	app := &App{ctx: context.Background(), rt: rt}
	path := filepath.Join(home, ".nekocode", "tmp", "images", "session_1", "sent.png")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("sent image"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := app.DeleteClipboardImage(path); err == nil || !strings.Contains(err.Error(), "active draft") {
		t.Fatalf("DeleteClipboardImage error = %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("untracked session image was deleted: %v", err)
	}
}

func TestAttachmentDraftEventMatchesItsCreatedSession(t *testing.T) {
	app := &App{attachmentDraftSessionID: "draft-session"}
	if app.consumeAttachmentDraftSession("other-session") {
		t.Fatal("unrelated session event consumed the attachment draft marker")
	}
	if !app.consumeAttachmentDraftSession("draft-session") {
		t.Fatal("created attachment session was not marked as a draft event")
	}
	if app.consumeAttachmentDraftSession("draft-session") {
		t.Fatal("attachment draft marker was not consumed exactly once")
	}
}

func TestFailedImageSavePreservesDraftWhileCreatedSessionEventSynchronizes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".nekocode", "tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".nekocode", "tmp", "images"), []byte("blocked"), 0o600); err != nil {
		t.Fatal(err)
	}
	current := ""
	runner := &imageSessionRunner{cwd: t.TempDir()}
	rt := controlruntime.New(runner, controlruntime.ServiceGroups{
		Models: controlruntime.ModelsServices{
			ImageAttachmentsEnabled: func() bool { return true },
		},
		Sessions: controlruntime.SessionsServices{
			CurrentSessionID: func() string { return current },
			ListSessions:     runner.ListSessions,
			SessionMessages:  runner.SessionMessages,
			NewSession: func() (controlruntime.SessionMeta, error) {
				current = "created-session"
				return controlruntime.SessionMeta{ID: current}, nil
			},
		},
	})
	app := &App{ctx: context.Background(), rt: rt}
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0, 'I', 'H', 'D', 'R'}
	if _, err := app.SaveClipboardImage("data:image/png;base64," + base64.StdEncoding.EncodeToString(png)); err == nil {
		t.Fatal("SaveClipboardImage succeeded despite blocked attachment storage")
	}
	if app.attachmentDraftSessionID != "created-session" {
		t.Fatalf("failed image save did not preserve draft event marker: %q", app.attachmentDraftSessionID)
	}
}

func TestSendMessageReturnsStartErrorAndKeepsPendingDraft(t *testing.T) {
	runner := &imageSessionRunner{cwd: t.TempDir()}
	rt := controlruntime.New(runner, controlruntime.ServiceGroups{})
	app := &App{
		ctx:           context.Background(),
		rt:            rt,
		pendingImages: map[string]struct{}{`/tmp/draft.png`: {}},
	}
	err := app.SendMessageIfCurrent("inspect [Image #1]", []controlruntime.ImageAttachment{{
		Label: "[Image #1]", Path: `/tmp/draft.png`,
	}}, rt.CurrentSessionID(), "draft")
	if err == nil || !strings.Contains(err.Error(), "image attachments require") {
		t.Fatalf("SendMessage error = %v", err)
	}
	if _, ok := app.pendingImages[`/tmp/draft.png`]; !ok {
		t.Fatal("failed run start committed the pending image draft")
	}
}

func TestMenuSubmissionRequiresDisplayedSession(t *testing.T) {
	runner := &imageSessionRunner{cwd: t.TempDir()}
	rt := controlruntime.New(runner, controlruntime.ServiceGroups{
		Sessions: controlruntime.SessionsServices{
			CurrentSessionID: runner.CurrentSessionID,
			ListSessions:     runner.ListSessions,
			SessionMessages:  runner.SessionMessages,
		},
	})
	defer rt.Close()
	app := &App{ctx: t.Context(), rt: rt}
	for _, displayed := range []string{"previous", ""} {
		if menu := app.CommandMenuIfCurrent("/", displayed); menu != nil {
			t.Fatalf("displayed session %q received current choices", displayed)
		}
		err := app.SendMessageIfCurrent("/a2a disable writer", nil, displayed, "draft")
		if err == nil || rt.Status().RunStatus != controlruntime.RunIdle {
			t.Fatalf("command from %q: %v, runtime status %s", displayed, err, rt.Status().RunStatus)
		}
	}
	if menu := app.CommandMenuIfCurrent("/", runner.CurrentSessionID()); menu == nil {
		t.Fatal("current session menu unavailable")
	}
	if err := app.SendMessageIfCurrent("/a2a check writer", nil, runner.CurrentSessionID(), "draft"); err != nil {
		t.Fatalf("current session command: %v", err)
	}
}

func TestAcceptedInputCommitsOnlyAcceptedDraftImages(t *testing.T) {
	app := &App{pendingImages: map[string]struct{}{
		`/tmp/accepted.png`:  {},
		`/tmp/preserved.png`: {},
	}}
	app.commitAcceptedImages([]controlruntime.ImageAttachment{{Path: `/tmp/accepted.png`}})
	if _, ok := app.pendingImages[`/tmp/accepted.png`]; ok {
		t.Fatal("accepted image remained part of the editable draft")
	}
	if _, ok := app.pendingImages[`/tmp/preserved.png`]; !ok {
		t.Fatal("unaccepted image was committed")
	}
}

type imageSessionRunner struct {
	cwd string
}

func (*imageSessionRunner) Run(context.Context, string, controlruntime.RunHost) (string, error) {
	return "", nil
}

func (*imageSessionRunner) CurrentSessionID() string { return "session_1" }

func (r *imageSessionRunner) ListSessions() []controlruntime.SessionMeta {
	return []controlruntime.SessionMeta{{ID: "session_1", CWD: r.cwd}}
}

func (*imageSessionRunner) SessionMessages() []controlruntime.DisplayMessage { return nil }

func TestReadImageBase64RejectsOutsideOrOversizedFiles(t *testing.T) {
	cwd := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.png")
	if err := os.WriteFile(outside, []byte("not really an image"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(cwd, "linked.png")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	runner := &imageSessionRunner{cwd: cwd}
	rt := controlruntime.New(runner, controlruntime.ServiceGroups{
		Sessions: controlruntime.SessionsServices{
			CurrentSessionID: runner.CurrentSessionID,
			ListSessions:     runner.ListSessions,
			SessionMessages:  runner.SessionMessages,
		},
	})
	app := &App{ctx: context.Background(), rt: rt}
	if _, err := app.ReadImageBase64(link); err == nil || !strings.Contains(err.Error(), "outside allowed") {
		t.Fatalf("ReadImageBase64 error = %v, want path rejection", err)
	}
	large := filepath.Join(cwd, "large.png")
	if err := os.WriteFile(large, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(large, (20<<20)+1); err != nil {
		t.Fatal(err)
	}
	if uri, err := app.ReadImageBase64(large); err == nil || uri != "" {
		t.Fatal("oversized image was returned as a truncated data URI")
	}
}

func TestCompactConfirmArgsEditUsesV2Fields(t *testing.T) {
	req := controlruntime.ConfirmRequest{
		ToolName: "edit",
		Args: map[string]any{
			"path":       "/tmp/file.go",
			"oldString":  strings.Repeat("a", 250),
			"newString":  "next",
			"replaceAll": true,
			"patch":      "legacy",
			"_preview":   "diff",
		},
		Kind: controlruntime.ConfirmKindPermission,
	}

	got := compactConfirmArgs(req)
	if got["path"] != "/tmp/file.go" {
		t.Fatalf("path = %v", got["path"])
	}
	if _, ok := got["patch"]; ok {
		t.Fatalf("legacy patch should not be exposed: %#v", got)
	}
	if got["replaceAll"] != true {
		t.Fatalf("replaceAll = %v", got["replaceAll"])
	}
	old, _ := got["oldString"].(string)
	if len(old) != 203 || !strings.HasSuffix(old, "...") {
		t.Fatalf("oldString was not truncated: len=%d value=%q", len(old), old)
	}
}

func TestCompactConfirmArgsKeepsApprovalMetadataOutOfToolArgs(t *testing.T) {
	got := compactConfirmArgs(controlruntime.ConfirmRequest{
		ToolName: "shell",
		Args: map[string]any{
			"command": `echo "$(date)"`,
		},
		Approval: &controlruntime.ApprovalContext{Combined: true, Structures: []string{"command_substitution"}},
	})
	if len(got) != 1 || got["command"] == nil {
		t.Fatalf("approval metadata leaked into tool args: %#v", got)
	}
}

func TestReplyConfirmDecisionCarriesUnifiedApproval(t *testing.T) {
	app, id, replies := startApprovalApp(t)

	if err := app.ReplyConfirmDecision(id, true, true); err != nil {
		t.Fatal(err)
	}
	reply := waitConfirmReply(t, replies)
	if !reply.Allowed || !reply.Remember {
		t.Fatalf("reply = %+v, want allowed+remember", reply)
	}
	if err := app.ReplyConfirmDecision(id, true, false); err == nil {
		t.Fatal("stale approval error was hidden from caller")
	}
}

type approvalBot struct {
	replies chan controlruntime.ConfirmReply
}

func (b *approvalBot) Run(_ context.Context, _ string, host controlruntime.RunHost) (string, error) {
	req := protocol.NewApprovalRequest("shell", map[string]any{"command": "go get example.com/pkg"},
		protocol.ConfirmKindPermission, &protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject})
	reply := host.Confirm(req)
	b.replies <- reply
	return "", nil
}

func startApprovalApp(t *testing.T) (*App, string, <-chan controlruntime.ConfirmReply) {
	t.Helper()
	bot := &approvalBot{replies: make(chan controlruntime.ConfirmReply, 1)}
	rt := controlruntime.New(bot, controlruntime.ServiceGroups{})
	t.Cleanup(func() {
		if err := rt.Close(); err != nil {
			t.Error(err)
		}
	})
	app := &App{ctx: context.Background(), rt: rt}

	_, err := rt.StartRun(context.Background(), controlruntime.Input{
		Source: controlruntime.SourceRef{Kind: "test"},
		Text:   "run approval",
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		run, ok := rt.CurrentRun()
		if ok && len(run.Approvals) == 1 {
			return app, run.Approvals[0].ID, bot.replies
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for pending approval")
	return nil, "", nil
}

func waitConfirmReply(t *testing.T, replies <-chan controlruntime.ConfirmReply) controlruntime.ConfirmReply {
	t.Helper()
	select {
	case reply := <-replies:
		return reply
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for confirm reply")
		return controlruntime.ConfirmReply{}
	}
}

func TestReplyQuestionSurfacesInvalidAndExpiredAnswers(t *testing.T) {
	app, _, _ := startApprovalApp(t)
	if err := app.ReplyQuestion("missing", "[]", false); err == nil {
		t.Fatal("expired question error was hidden from frontend")
	}
	if err := app.ReplyQuestion("missing", "invalid-json", false); err == nil {
		t.Fatal("invalid question answer JSON was accepted")
	}
}

func TestExtensionMutationsSurfaceErrors(t *testing.T) {
	app, _, _ := startApprovalApp(t)
	if err := app.ClearSelectedSkill(); err == nil {
		t.Fatal("clear skill failure was hidden from frontend")
	}
	if _, err := app.RefreshSkillManagement(); err == nil {
		t.Fatal("failed refresh returned an apparently valid empty extension list")
	}
}

func TestWorkspaceApprovalIncludesRequestedAccess(t *testing.T) {
	args := compactConfirmArgs(controlruntime.ConfirmRequest{ToolName: "workspace", Args: map[string]any{"path": "/example", "access": "read", "requested_path": "/example/a"}})
	if args["access"] != "read" || args["requested_path"] != "/example/a" || args["path"] != "/example" {
		t.Fatalf("workspace approval fields: %+v", args)
	}
}

func TestInitialSessionSelectionYieldsToNewerSelection(t *testing.T) {
	for _, concurrent := range []bool{false, true} {
		current := ""
		runner := &imageSessionRunner{}
		rt := controlruntime.New(runner, controlruntime.ServiceGroups{Sessions: controlruntime.SessionsServices{
			CurrentSessionID: func() string { return current }, SessionMessages: runner.SessionMessages,
			ListSessions: runner.ListSessions, ResumeSession: func(id string) error { current = id; return nil },
		}})
		t.Cleanup(func() { rt.Close() })
		app := &App{ctx: t.Context(), rt: rt}
		snapshot, err := app.CurrentSessionHistory()
		if err != nil || snapshot["id"] != "" {
			t.Fatalf("initial history %v, %v", snapshot, err)
		}
		want := "archive"
		if concurrent {
			want = "live"
			if err := rt.ResumeSession(want); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := app.SelectSession("archive", true); err != nil || current != want {
			t.Fatalf("startup selected %q, want %q, err %v", current, want, err)
		}
		if _, err := app.SelectSession("archive", false); err != nil || current != "archive" {
			t.Fatalf("manual selection %q, %v", current, err)
		}
	}
}

type submissionFailureRunner struct {
	imageSessionRunner
	reject bool
}

func (r *submissionFailureRunner) BeginSubmission(ctx context.Context, _ string) (context.Context, func(), error) {
	if r.reject {
		return ctx, nil, errors.New("admission failed")
	}
	return ctx, func() {}, nil
}

func (*submissionFailureRunner) Run(context.Context, string, controlruntime.RunHost) (string, error) {
	return "", errors.New("model failed")
}

func TestRunFailureIdentifiesOnlyUnacceptedDraft(t *testing.T) {
	for _, reject := range []bool{true, false} {
		r := &submissionFailureRunner{reject: reject}
		rt := controlruntime.New(r, controlruntime.ServiceGroups{Sessions: controlruntime.SessionsServices{
			CurrentSessionID: r.CurrentSessionID, ListSessions: r.ListSessions, SessionMessages: r.SessionMessages,
		}})
		t.Cleanup(func() { rt.Close() })
		a := &App{ctx: t.Context(), rt: rt}
		if err := a.SendMessageIfCurrent("test draft", nil, r.CurrentSessionID(), "draft-id"); err != nil {
			t.Fatal(err)
		}
		run, ok := rt.CurrentRun()
		if !ok {
			t.Fatal("missing submitted run")
		}
		if err := rt.WaitRun(t.Context(), run.ID); err != nil {
			t.Fatal(err)
		}
		run, ok = rt.LookupRun(run.ID)
		if !ok || run.Status != controlruntime.RunFailed || run.InputAccepted == reject {
			t.Fatalf("run state %+v", run)
		}
		done := a.guiRunResult(run.ID, controlruntime.RunResult{Error: run.Error})
		want := ""
		if reject {
			want = "draft-id"
		}
		if done.RejectedSubmission != want {
			t.Fatalf("rejected submission %q, want %q", done.RejectedSubmission, want)
		}
	}
}

func TestSelectSessionHydrationAndEventOwnedHistory(t *testing.T) {
	current := "first"
	reads, resumes := 0, 0
	runner := &imageSessionRunner{}
	rt := controlruntime.New(runner, controlruntime.ServiceGroups{Sessions: controlruntime.SessionsServices{
		ListSessions:     runner.ListSessions,
		CurrentSessionID: func() string { return current },
		ResumeSession:    func(id string) error { current = id; resumes++; return nil },
		SessionMessages: func() []controlruntime.DisplayMessage {
			reads++
			return []controlruntime.DisplayMessage{{Content: current}}
		},
	}})
	defer rt.Close()
	a := &App{ctx: t.Context(), rt: rt}
	history, err := a.SelectSession("first", false)
	if err != nil || len(history) != 1 || resumes != 0 || reads != 1 {
		t.Fatalf("hydrate: %v %v reads=%d resumes=%d", history, err, reads, resumes)
	}
	history, err = a.SelectSession("second", false)
	if err != nil || history != nil || current != "second" || resumes != 1 || reads != 1 {
		t.Fatalf("switch: %v %v reads=%d resumes=%d", history, err, reads, resumes)
	}
	if snapshot, current := a.sessionChangeMessages("first"); current || snapshot != nil || reads != 1 {
		t.Fatalf("stale event: %v current=%v reads=%d", snapshot, current, reads)
	}
	if snapshot, current := a.sessionChangeMessages("second"); !current || len(snapshot) != 1 || reads != 2 {
		t.Fatalf("committed event: %v current=%v reads=%d", snapshot, current, reads)
	}
	history, err = a.SelectSession("second", false)
	if err != nil || len(history) != 1 || reads != 3 {
		t.Fatalf("snapshot RPC: %v %v reads=%d", history, err, reads)
	}
}

func TestSelectSessionReturnsEmptyCurrentHistoryAndRejectsAChangedSnapshot(t *testing.T) {
	current := "first"
	switchDuringRead := false
	runner := &imageSessionRunner{}
	rt := controlruntime.New(runner, controlruntime.ServiceGroups{Sessions: controlruntime.SessionsServices{
		ListSessions:     runner.ListSessions,
		ResumeSession:    func(id string) error { current = id; return nil },
		CurrentSessionID: func() string { return current },
		SessionMessages: func() []controlruntime.DisplayMessage {
			if switchDuringRead {
				current = "second"
				return []controlruntime.DisplayMessage{{Content: current}}
			}
			return nil
		},
	}})
	defer rt.Close()
	a := &App{ctx: t.Context(), rt: rt}
	history, err := a.SelectSession("first", false)
	if err != nil || history == nil || len(history) != 0 {
		t.Fatalf("empty current history must resolve immediately: %#v, %v", history, err)
	}
	switchDuringRead = true
	if history, err = a.SelectSession("first", false); err == nil || history != nil {
		t.Fatalf("another session's history was returned as first: %#v, %v", history, err)
	}
}

func TestCurrentSessionHistoryUsesTheCommittedSelectionCursor(t *testing.T) {
	current := "first"
	runner := &imageSessionRunner{}
	switchDuringRead := false
	resumes := 0
	rt := controlruntime.New(runner, controlruntime.ServiceGroups{Sessions: controlruntime.SessionsServices{
		ListSessions:     runner.ListSessions,
		CurrentSessionID: func() string { return current },
		ResumeSession:    func(id string) error { current = id; resumes++; return nil },
		SessionMessages: func() []controlruntime.DisplayMessage {
			if switchDuringRead {
				current = "third"
			}
			return []controlruntime.DisplayMessage{{Content: current}}
		},
	}})
	defer rt.Close()
	a := &App{ctx: t.Context(), rt: rt}
	if _, err := a.SelectSession("second", false); err != nil {
		t.Fatal(err)
	}
	changes := rt.EventHistory(controlruntime.EventFilter{Types: []controlruntime.EventType{controlruntime.EventSessionChanged}})
	recovered, err := a.CurrentSessionHistory()
	if err != nil || len(changes) != 1 || recovered["id"] != current || recovered["sequence"] != changes[0].Sequence ||
		recovered["messages"].([]controlruntime.DisplayMessage)[0].Content != "second" || resumes != 1 {
		t.Fatalf("snapshot=%v changes=%v resumes=%d err=%v", recovered, changes, resumes, err)
	}
	switchDuringRead = true
	if mixed, err := a.CurrentSessionHistory(); err == nil || mixed != nil {
		t.Fatalf("accepted history replaced during read: %v %v", mixed, err)
	}
}

func TestGUIToolEventsPreserveCallerAndCallID(t *testing.T) {
	for event, name := range map[controlruntime.EventType]string{
		controlruntime.EventToolStarted:   "agent:tool_start",
		controlruntime.EventToolBlocked:   "agent:tool_start",
		controlruntime.EventToolPreview:   "agent:tool_preview",
		controlruntime.EventToolCompleted: "agent:tool_done",
	} {
		for _, owner := range []string{"", "left", "right"} {
			got, payload := guiToolEvent(event, controlruntime.ToolPayload{SubAgentID: owner, CallID: "repeat", ToolName: "edit", Evidence: protocol.ToolEvidence{Schema: 1, FileChanged: true}})
			if event == controlruntime.EventToolCompleted && payload["fileChanged"] != true {
				t.Errorf("completion omitted file change: %+v", payload)
			}
			if got != name || payload["id"] != "repeat" || payload["subAgentId"] != owner {
				t.Errorf("event %s for %q: got %s %+v", event, owner, got, payload)
			}
		}
		if got, _ := guiToolEvent(event, controlruntime.ToolPayload{SubAgentID: "worker"}); got != "" {
			t.Errorf("unexpected event %s without a call ID", got)
		}
	}
}

func TestApprovalPreservesGenericArgumentsAndFullCommand(t *testing.T) {
	command := "echo " + strings.Repeat("alpha ", 60)
	req := controlruntime.ConfirmRequest{ToolName: "shell", Args: map[string]any{
		"command": command, "timeout": 45, "workdir": "/example", "_preview": "preview", "_sub_callback": func() {},
	}}
	if got, want := compactConfirmArgs(req), map[string]any{"command": command, "timeout": "45", "workdir": "/example"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("displayed arguments differ from the actual call: %#v", got)
	}
}

func TestFileApprovalPreviewTruncatesOnCharacterBoundary(t *testing.T) {
	value := strings.Repeat("文", 100)
	for name, field := range map[string]string{"edit": "newString", "write": "content"} {
		got := compactConfirmArgs(controlruntime.ConfirmRequest{ToolName: name, Args: map[string]any{field: value}})[field].(string)
		if !utf8.ValidString(got) || !strings.HasSuffix(got, "...") || !strings.HasPrefix(value, strings.TrimSuffix(got, "...")) {
			t.Fatalf("%s has broken text: %q", name, got)
		}
	}
}

// Model the Wails JSON round trip through a JavaScript number before rendering.
func TestApprovalDisplaysExactNumericIdentifiers(t *testing.T) {
	req := controlruntime.ConfirmRequest{ToolName: "lookup", Args: map[string]any{
		"filter": map[string]any{"id": json.Number("9007199254740993")},
	}}
	wire, err := json.Marshal(compactConfirmArgs(req))
	if err != nil {
		t.Fatal(err)
	}
	var browser map[string]any
	if err := json.Unmarshal(wire, &browser); err != nil {
		t.Fatal(err)
	}
	display, err := json.Marshal(browser["filter"])
	if err != nil || !strings.Contains(string(display), "9007199254740993") {
		t.Fatalf("identifier changed in browser: %s (%v)", display, err)
	}
}

func TestUnrelatedRuntimeEventsDoNotInvalidateCurrentSessionHistory(t *testing.T) {
	var rt *controlruntime.Runtime
	runner := &imageSessionRunner{}
	rt = controlruntime.New(runner, controlruntime.ServiceGroups{Sessions: controlruntime.SessionsServices{
		CurrentSessionID: runner.CurrentSessionID, ListSessions: runner.ListSessions,
		SessionMessages: func() []controlruntime.DisplayMessage {
			rt.Notify("background notification")
			return []controlruntime.DisplayMessage{{Content: "saved answer"}}
		},
	}})
	defer rt.Close()
	a := &App{ctx: t.Context(), rt: rt}
	got, err := a.CurrentSessionHistory()
	if err != nil || got["messages"].([]controlruntime.DisplayMessage)[0].Content != "saved answer" {
		t.Fatalf("ordinary background event invalidated history: %+v, %v", got, err)
	}
}

func TestRepeatedSessionIDCannotReturnIntermediateHistory(t *testing.T) {
	for _, surface := range []string{"select", "event", "snapshot"} {
		t.Run(surface, func(t *testing.T) {
			current := "original"
			var rt *controlruntime.Runtime
			rt = controlruntime.New(&imageSessionRunner{}, controlruntime.ServiceGroups{Sessions: controlruntime.SessionsServices{
				CurrentSessionID: func() string { return current }, ListSessions: func() []controlruntime.SessionMeta { return nil },
				ResumeSession: func(id string) error { current = id; return nil },
				SessionMessages: func() []controlruntime.DisplayMessage {
					if err := rt.ResumeSession("intermediate"); err != nil {
						t.Fatal(err)
					}
					messages := []controlruntime.DisplayMessage{{Content: current}}
					if err := rt.ResumeSession("original"); err != nil {
						t.Fatal(err)
					}
					return messages
				},
			}})
			defer rt.Close()
			a := &App{ctx: t.Context(), rt: rt}
			switch surface {
			case "select":
				if got, err := a.SelectSession(current, false); err == nil || got != nil {
					t.Fatalf("mixed selection history: %+v, %v", got, err)
				}
			case "event":
				if got, valid := a.sessionChangeMessages(current); valid || got != nil {
					t.Fatalf("mixed event history: %+v", got)
				}
			case "snapshot":
				if got, err := a.CurrentSessionHistory(); err == nil || got != nil {
					t.Fatalf("mixed history snapshot: %+v, %v", got, err)
				}
			}
		})
	}
}

func TestGUIToolEventUsesStructuredArguments(t *testing.T) {
	const input = `{"path":"notes, draft.md"}`
	for _, kind := range []controlruntime.EventType{controlruntime.EventToolStarted, controlruntime.EventToolBlocked, controlruntime.EventToolCompleted} {
		for _, tc := range []struct {
			input []byte
			want  string
		}{{[]byte(input), input}, {nil, "preview"}} {
			_, payload := guiToolEvent(kind, controlruntime.ToolPayload{ToolName: "read", CallID: "c", Args: "preview", Input: tc.input})
			if got := payload["args"]; got != tc.want {
				t.Errorf("%s args=%v want %s", kind, got, tc.want)
			}
		}
	}
}

func TestClipboardImageAtExactSizeLimit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	runner := &imageSessionRunner{cwd: t.TempDir()}
	rt := controlruntime.New(runner, controlruntime.ServiceGroups{
		Models:   controlruntime.ModelsServices{ImageAttachmentsEnabled: func() bool { return true }},
		Sessions: controlruntime.SessionsServices{CurrentSessionID: runner.CurrentSessionID, ListSessions: runner.ListSessions, SessionMessages: runner.SessionMessages},
	})
	app := &App{ctx: t.Context(), rt: rt}
	image := make([]byte, attachment.MaxImageBytes+1)
	copy(image, "\x89PNG\r\n\x1a\n")
	for _, size := range []int{attachment.MaxImageBytes, attachment.MaxImageBytes + 1} {
		path, err := app.SaveClipboardImage("data:image/png;base64," + base64.StdEncoding.EncodeToString(image[:size]))
		if (err == nil) != (size == attachment.MaxImageBytes) {
			t.Errorf("size %d: %v", size, err)
		}
		if path != "" {
			if err := app.DeleteClipboardImage(path); err != nil {
				t.Fatal(err)
			}
		}
	}
}

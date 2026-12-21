package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/internal/attachment"
	"nekocode/internal/i18n"
	controlruntime "nekocode/runtime"
)

func (m *Model) tryLocalCommand(value string) (bool, tea.Cmd) {
	return m.tryLocalCommandForSession(value, m.displayedSession)
}

type failingStartBot struct{ localFakeBot }

func (*failingStartBot) StartRunIfCurrent(context.Context, string, controlruntime.Input) (controlruntime.RunID, error) {
	return "", errors.New("model unavailable")
}

type failingSteerBot struct{ localFakeBot }

func (b *failingSteerBot) SteerRunIfCurrent(context.Context, string, controlruntime.Input) error {
	return errors.New("steer unavailable")
}

// localFakeBot executes "/local" as a during-task-safe command and defers
// "/run" to the run path, tracking whether a run was ever started.
type localFakeBot struct {
	tickFakeBot
	runs int
}

func (b *localFakeBot) ExecuteInteractiveCommandIfCurrent(_ context.Context, _ string, input string) (string, controlruntime.LocalCommandResult, error) {
	fields := strings.Fields(input)
	if len(fields) == 0 {
		return "", controlruntime.LocalCommandNotCommand, nil
	}
	switch fields[0] {
	case "/local":
		return "local ok", controlruntime.LocalCommandExecuted, nil
	case "/run":
		return "", controlruntime.LocalCommandRequiresIdle, nil
	default:
		return "", controlruntime.LocalCommandNotCommand, nil
	}
}

func (b *localFakeBot) StartRunIfCurrent(ctx context.Context, session string, input controlruntime.Input) (controlruntime.RunID, error) {
	b.runs++
	return b.tickFakeBot.StartRunIfCurrent(ctx, session, input)
}

func TestLocalCommandSkipsRunAndShowsOutput(t *testing.T) {
	bot := &localFakeBot{}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}

	if cmd := m.startChat("/local", nil); cmd != nil {
		t.Fatal("local command should not start the spinner/run")
	}
	if bot.runs != 0 {
		t.Fatalf("StartRun called %d times for a local command", bot.runs)
	}
}

func TestLocalCommandPreservesUnsentImageDraft(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path, err := attachment.SaveImage("session_1", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0, 'I', 'H', 'D', 'R'})
	if err != nil {
		t.Fatal(err)
	}
	bot := &localFakeBot{}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.Input.SetValue("/local ")
	m.Input.SetCursorEnd()
	if !m.Input.AddImage(path) {
		t.Fatal("AddImage failed")
	}
	value := m.Input.Value()
	images := inputImageAttachments(m.Input.ImageAttachments())

	if cmd := m.startChat(value, images); cmd != nil {
		t.Fatal("local command should not start the spinner/run")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("local command deleted unsent draft image: %v", err)
	}
	if m.Input.Value() != value || len(m.Input.ImageAttachments()) != 1 {
		t.Fatalf("local command discarded image draft: value=%q images=%#v", m.Input.Value(), m.Input.ImageAttachments())
	}
	if m.Messages.Len() != 0 || m.panel == nil || m.commandNotice == "" {
		t.Fatal("preserved image draft or command result did not receive local feedback")
	}
}

func TestProcessingLocalCommandPreservesUnsentImageDraft(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path, err := attachment.SaveImage("session_1", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0, 'I', 'H', 'D', 'R'})
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewModel(&localFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.transitionTo(stateProcessing)
	m.Input.SetValue("/local ")
	m.Input.SetCursorEnd()
	if !m.Input.AddImage(path) {
		t.Fatal("AddImage failed")
	}
	value := m.Input.Value()

	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("processing local command deleted unsent draft image: %v", err)
	}
	if m.Input.Value() != value || len(m.Input.ImageAttachments()) != 1 {
		t.Fatalf("processing local command discarded image draft: value=%q images=%#v", m.Input.Value(), m.Input.ImageAttachments())
	}
}

func TestStartRunFailurePreservesTextAndImageDraft(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path, err := attachment.SaveImage("session_1", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0, 'I', 'H', 'D', 'R'})
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewModel(&failingStartBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.Input.SetValue("describe ")
	m.Input.SetCursorEnd()
	if !m.Input.AddImage(path) {
		t.Fatal("AddImage failed")
	}
	value := m.Input.Value()
	images := inputImageAttachments(m.Input.ImageAttachments())
	if cmd := m.startChat(value, images); cmd != nil {
		t.Fatal("failed run should not start spinner")
	}
	if m.Input.Value() != value || len(m.Input.ImageAttachments()) != 1 {
		t.Fatalf("draft was not preserved: value=%q images=%#v", m.Input.Value(), m.Input.ImageAttachments())
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("draft image was deleted after start failure: %v", err)
	}
}

func TestHistorySubmissionFailureRestoresSavedImageDraft(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path, err := attachment.SaveImage("session_1", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0, 'I', 'H', 'D', 'R'})
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewModel(&failingStartBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.Input.SetHistory([]string{"older"})
	if !m.Input.AddImage(path) {
		t.Fatal("AddImage failed")
	}
	m.Input.HistoryUp()
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	m.Input.HistoryDown()

	if got := m.Input.Value(); got != "[Image #1]" {
		t.Fatalf("restored draft value = %q", got)
	}
	images := m.Input.ImageAttachments()
	if len(images) != 1 || images[0].Path != path {
		t.Fatalf("restored draft images = %#v", images)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("saved draft image was deleted: %v", err)
	}
}

func TestAcceptedImageInputClearsDraftWithoutDeletingFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path, err := attachment.SaveImage("session_1", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0, 'I', 'H', 'D', 'R'})
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewModel(&localFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.Input.SetValue("describe ")
	m.Input.SetCursorEnd()
	if !m.Input.AddImage(path) {
		t.Fatal("AddImage failed")
	}
	m.startChat(m.Input.Value(), inputImageAttachments(m.Input.ImageAttachments()))
	m.Input.SetValue("next message")
	m.handleRuntimeEvent(controlruntime.Event{
		Type:   controlruntime.EventInputAccepted,
		Source: controlruntime.SourceRef{Kind: "tui"},
		Payload: controlruntime.MessagePayload{
			Content: "describe [Image #1]", Source: controlruntime.SourceRef{Kind: "tui"},
			Images: []controlruntime.ImageAttachment{{Label: "[Image #1]", Path: path}},
		},
	})
	if m.Input.Value() != "next message" || m.queue.awaiting != nil || len(m.Input.ImageAttachments()) != 0 {
		t.Fatalf("acknowledgement changed composer or retained submitted draft: %q %#v", m.Input.Value(), m.Input.ImageAttachments())
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("accepted image file was deleted: %v", err)
	}
}

func TestSteerRunFailurePreservesTextDraft(t *testing.T) {
	m, err := NewModel(&failingSteerBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.transitionTo(stateProcessing)
	m.processingPhase = PhaseWaiting
	started := m.processingStart
	m.Input.SetValue("follow up")
	m.handleKeyPress(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if got := m.Input.Value(); got != "follow up" {
		t.Fatalf("steer failure discarded draft: %q", got)
	}
	if m.processingPhase != PhaseWaiting || !m.processingStart.Equal(started) {
		t.Fatalf("steer failure changed the active phase or its start time: %q %v", m.processingPhase, m.processingStart)
	}
}

func TestRunPathCommandRejectedWhileBusy(t *testing.T) {
	bot := &localFakeBot{}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatalf("NewModel: %v", err)
	}
	m.transitionTo(stateProcessing)

	if handled, _ := m.tryLocalCommand("/run"); !handled {
		t.Fatal("busy run-path command should be handled (rejected), not steered")
	}
	if bot.runs != 0 {
		t.Fatalf("StartRun called %d times", bot.runs)
	}

	// Same command goes through when idle: not handled by the local fork.
	m.transitionTo(stateReady)
	if handled, _ := m.tryLocalCommand("/run"); handled {
		t.Fatal("idle run-path command should fall through to StartRun")
	}
}

type todoReportBot struct {
	localFakeBot
	report string
}

func (b *todoReportBot) ExecuteInteractiveCommandIfCurrent(ctx context.Context, session string, input string) (string, controlruntime.LocalCommandResult, error) {
	if input == "/todos" {
		return b.report, controlruntime.LocalCommandExecuted, nil
	}
	return b.localFakeBot.ExecuteInteractiveCommandIfCurrent(ctx, session, input)
}

func TestTodoPanelUpdatesDuringWork(t *testing.T) {
	bot := &todoReportBot{report: "已完成 0/2\n▸ 1. 检查\n· 2. 验证"}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatal(err)
	}
	m.transitionTo(stateProcessing)
	m.Input.SetValue("/todos")
	m.handleKeyPress(tea.KeyPressMsg{Code: tea.KeyEnter})
	p := m.panel
	if p == nil || p.Title != "/todos" || p.CopyText != bot.report || m.state != stateProcessing {
		t.Fatal("could not inspect active plan during processing")
	}
	bot.report = "已完成 2/2\n✓ 1. 检查\n✓ 2. 验证"
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventTodosUpdated, Payload: []controlruntime.TodoItem{
		{Content: "检查", Status: "completed"}, {Content: "验证", Status: "completed"},
	}})
	if m.panel != p || p.CopyText != bot.report || bot.runs != 0 {
		t.Fatal("open panel did not refresh in place")
	}
	m.handlePanelKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.panel != nil || m.state != stateProcessing {
		t.Fatal("closing checklist interrupted the run")
	}
}

func TestTodoShortcutPreservesDraft(t *testing.T) {
	bot := &todoReportBot{report: "Completed 0/1\n· 1. Verify"}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatal(err)
	}
	key := tea.KeyPressMsg{Code: 'p', Mod: tea.ModAlt}
	for _, state := range []chatState{stateReady, stateProcessing} {
		m.transitionTo(state)
		m.Input.SetValue("draft")
		m.Update(key)
		if m.panel == nil || m.panel.CopyText != bot.report {
			t.Fatal("shortcut did not open the current checklist")
		}
		m.Update(key)
		if m.panel != nil || m.Input.Value() != "draft" || m.state != state || bot.runs != 0 {
			t.Fatal("toggling the checklist changed the draft or run")
		}
	}
}

func TestTodoPanelLayout(t *testing.T) {
	const report = "已完成 2/4\n✓ 1. 测试待办 1\n    测试待办 1 已完成\n✓ 2. 校验配置\n    8 项检查通过\n▸ 10. 验证终端清单在较窄窗口的中文换行效果\n! 11. 发布\n    正在等待审批"
	m, err := NewModel(&localFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.setLanguage(i18n.Chinese)
	m.showCommandResult("/todos", report)
	for _, w := range []int{100, 24, 70} {
		m.Update(tea.WindowSizeMsg{Width: w, Height: 35})
		frame := ansi.Strip(m.View().Content)
		for _, want := range []string{"当前待办  已完成 2/4", "✓  1. 测试待办 1", "      8 项检查通过", "▸ 10. 验证", "! 11. 发布", "      正在等待审批"} {
			if !strings.Contains(frame, want) {
				t.Fatalf("width=%d missing %q:\n%s", w, want, frame)
			}
		}
		if strings.Contains(frame, "测试待办 1 已完成") || m.panel.CopyText != report {
			t.Fatal("redundant detail visible or full copy lost")
		}
		for _, line := range strings.Split(frame, "\n") {
			if ansi.StringWidth(line) > w {
				t.Fatalf("width=%d overflow %q", w, line)
			}
		}
	}
}

func TestLongTodoPopupScrollsWithoutMovingConversation(t *testing.T) {
	m, err := NewModel(&localFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.Update(tea.WindowSizeMsg{Width: 50, Height: 16})
	m.Input.SetValue("saved draft")
	beforeItem, beforeLine := m.Messages.ViewportAnchor()
	var report strings.Builder
	report.WriteString("已完成 0/40")
	for i := 1; i <= 40; i++ {
		fmt.Fprintf(&report, "\n· %d. Check %d", i, i)
	}
	m.showCommandResult("/todos", report.String())
	if view := m.View().Content; strings.Contains(view, "Check 40") || !strings.Contains(view, "Check 1") {
		t.Fatal("long checklist did not open at the first item")
	}
	for range 8 {
		m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	}
	if view := m.View().Content; !strings.Contains(view, "Check 40") {
		t.Fatal("last item is unreachable in the popup")
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	item, line := m.Messages.ViewportAnchor()
	if m.panel != nil || m.Input.Value() != "saved draft" || item != beforeItem || line != beforeLine {
		t.Fatal("closing the checklist lost the conversation position or draft")
	}
}

type btwBot struct {
	busyLocalFakeBot
	session  string
	canceled bool
}

func (b *btwBot) CurrentSessionID() string { return b.session }
func (b *btwBot) PrepareSideQuestion(id, q string) (func(context.Context) (string, error), error) {
	return func(ctx context.Context) (string, error) {
		b.canceled = ctx.Err() != nil
		return id + " " + q + " answer", ctx.Err()
	}, nil
}

func TestBTWPanel(t *testing.T) {
	for _, scenario := range []string{"busy", "idle", "escape", "switched", "view switched"} {
		t.Run(scenario, func(t *testing.T) {
			b := &btwBot{session: "parent"}
			m, err := NewModel(b)
			if err != nil {
				t.Fatal(err)
			}
			if scenario != "idle" {
				m.transitionTo(stateProcessing)
			}
			state := m.state
			m.Input.SetValue("/btw status")
			_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			if cmd == nil || m.panel == nil || !m.panel.Busy || m.state != state || len(b.executed) != 0 {
				t.Fatal("expected independent busy panel")
			}
			if scenario == "escape" {
				queueKey(m, tea.KeyEsc, 0)
				if m.panel != nil {
					t.Fatal("panel still open")
				}
				m.showCommandResult("/context", "replacement")
			}
			if scenario == "switched" {
				b.session = "next"
			}
			if scenario == "view switched" {
				m.displayedSession = "next"
			}
			m.Update(cmd())
			if m.state != state || len(m.queue.items) > 0 {
				t.Fatal("foreground changed")
			}
			switch scenario {
			case "escape":
				if !b.canceled || m.panel.Content != "replacement" {
					t.Fatal("late result replaced panel or request not cancelled")
				}
			case "switched", "view switched":
				if m.panel != nil {
					t.Fatal("cross-session result")
				}
			default:
				if m.panel.Busy || !strings.Contains(m.panel.Content, "parent status answer") {
					t.Fatalf("panel=%q", m.panel.Content)
				}
			}
		})
	}
}

func TestCommandResultBelongsToItsRunAndDismissal(t *testing.T) {
	m, _ := NewModel(&statusFakeBot{})
	m.trackCommand("local", "/worktree diff example")
	p := m.panel
	if p == nil || !p.Busy {
		t.Fatal("diff missing progress panel")
	}
	send := func(id controlruntime.RunID, text string) {
		m.handleRuntimeEvent(controlruntime.Event{RunID: id, Type: controlruntime.EventSystemMessage, Source: controlruntime.SourceRef{Kind: "bot"}, Payload: controlruntime.MessagePayload{Content: text}})
	}
	send("other", "external notice")
	if m.Messages.Len() != 1 || p.Content != "" {
		t.Fatal("unrelated notice routed to panel")
	}
	m.handlePanelKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	m.Input.SetValue("unfinished draft")
	send("local", "patch result")
	m.handleRuntimeEvent(controlruntime.Event{RunID: "local", Type: controlruntime.EventRunDone})
	if m.panel != nil || m.Messages.Len() != 1 || m.Input.Value() != "unfinished draft" || !strings.Contains(m.commandNotice, "patch result") {
		t.Fatal("late command result disturbed chat, panel or draft")
	}
}

func TestAcceptedAgentCommandsKeepTheirOutputInChat(t *testing.T) {
	for _, input := range []string{"/plan inspect", "$review inspect", "/goal inspect"} {
		m, _ := NewModel(&statusFakeBot{})
		m.trackCommand("run", input)
		m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventInputAccepted, RunID: "run", Payload: controlruntime.MessagePayload{Content: input}})
		m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunDone, RunID: "run", Payload: controlruntime.RunResult{Output: "requested result"}})
		if m.panel != nil || m.Messages.Len() != 2 || !strings.Contains(ansi.Strip(m.Messages.Items()[1].Render(80)), "requested result") {
			t.Fatalf("%s lost agent output", input)
		}
	}
}

func TestA2ACheckRestoresAgentRowAndFullDetail(t *testing.T) {
	rt := &commandFakeBot{menus: map[string]controlruntime.CommandMenu{"/a2a": {Items: []controlruntime.CommandMenuItem{{Label: "other"}, {Label: "writer"}}}}}
	m, _ := NewModel(rt)
	m.trackCommand("run", "/a2a check writer")
	m.commandReply("connected\nendpoint details")
	item, ok := m.Suggestions.Selected()
	if !ok || item.Label != "writer" || item.Description != "connected" || m.panel != nil {
		t.Fatal("check did not update selected row")
	}
	m.handleKeyPress(tea.KeyPressMsg{Code: 'v', Text: "v"})
	if m.panel == nil || !strings.Contains(m.panel.Content, "endpoint details") || m.Messages.Len() != 0 {
		t.Fatal("missing full check result")
	}
}

func TestAuthNoticeKeepsServerAndClipboardTarget(t *testing.T) {
	m, _ := NewModel(&statusFakeBot{})
	m.showCommandResult("/MCP --if-match=1 login team  docs", "waiting")
	url := "https://example.invalid/authorize?code=1"
	m.mcpNotice("team docs", "different server")
	if m.panel.Content != "waiting" {
		t.Fatal("notice for a different server replaced the active result")
	}
	m.mcpNotice("team  docs", "authorization\n"+url)
	if m.Messages.Len() != 0 || m.panel.CopyText != url || !strings.Contains(m.panel.Content, url) {
		t.Fatal("asynchronous link was lost")
	}
}

func TestCommandConfirmationUsesCurrentTaskState(t *testing.T) {
	for _, before := range []chatState{stateReady, stateProcessing} {
		bot := &slashInputBot{}
		m, err := NewModel(bot)
		if err != nil {
			t.Fatal(err)
		}
		m.transitionTo(before)
		const input = "/rewind cp-1"
		m.Input.SetValue(input)
		m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if m.panel == nil || m.panel.Confirm == nil {
			t.Fatal("missing confirmation")
		}
		if before == stateReady {
			m.transitionTo(stateProcessing)
		} else {
			m.transitionTo(stateReady)
		}
		m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
		if len(bot.steered) > 0 {
			t.Fatal("confirmed management command was steered into a running task")
		}
		got := bot.submittedInputs()
		if before == stateReady {
			if len(got) != 0 || m.panel == nil || m.Input.Value() != input {
				t.Fatal("new task did not block submission and preserve the draft")
			}
		} else if len(got) != 1 || got[0] != input {
			t.Fatalf("task finished before confirmation, got %v", got)
		}
	}
}

func TestDestructiveCommandsRequireCurrentConfirmation(t *testing.T) {
	for _, input := range []string{"/rewind turn", "/WORKTREE remove task --discard", "/tasks-stop"} {
		m, _ := NewModel(&taskActionRuntime{state: "running"})
		executed := false
		if !m.confirmCommand(input, m.displayedSession, func() tea.Cmd { executed = true; return nil }) {
			t.Fatal(input)
		}
		m.handlePanelKey(tea.KeyPressMsg{Code: tea.KeyEnter})
		m.handlePanelKey(tea.KeyPressMsg{Code: tea.KeyEscape})
		if executed || m.panel != nil {
			t.Fatalf("%s not cancelled", input)
		}
		m.confirmCommand(input, m.displayedSession, func() tea.Cmd { executed = true; return nil })
		m.handlePanelKey(tea.KeyPressMsg{Code: 'y', Text: "y"})
		if !executed {
			t.Fatalf("%s confirmation ignored", input)
		}
	}
}

func TestOrphanDiscardRequiresConfirmation(t *testing.T) {
	m, err := NewModel(&localFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	run := func() tea.Cmd { t.Fatal("unexpected execution"); return nil }
	if m.confirmCommand("/worktree prune", "", run) {
		t.Fatal("read-only preview needs no confirmation")
	}
	if !m.confirmCommand("/worktree prune --discard parent/task", "", run) || m.panel == nil || m.panel.Confirm == nil || !strings.Contains(m.panel.Content, "parent/task") {
		t.Fatal("missing orphan discard confirmation")
	}
}

func TestControlCommandSingleLineUsesInlineNotice(t *testing.T) {
	m, err := newChineseTestModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.trackCommand("run-1", "/sessions 20261220T164340-194307969-2RJA5BSYT5")
	m.commandReply(`Failed to resume session 20261220T164340-194307969-2RJA5BSYT5: session belongs to "/tmp/harness-bench/case2-tomli"; open that project to resume it`)
	if m.panel != nil {
		t.Fatalf("foreign session error opened modal panel: %+v", m.panel)
	}
	if m.noticeCopy != "cd /tmp/harness-bench/case2-tomli" {
		t.Fatalf("noticeCopy = %q", m.noticeCopy)
	}
	if !strings.Contains(m.commandNotice, "会话属于其他项目") || !strings.Contains(m.commandNotice, "Ctrl+Y") || !strings.Contains(m.commandNotice, "cd /tmp/harness-bench/case2-tomli") {
		t.Fatalf("commandNotice = %q", m.commandNotice)
	}
	if cmd := m.handleKeyPress(tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl}); cmd == nil {
		t.Fatal("ctrl+y did not trigger clipboard copy")
	}
	if !strings.Contains(m.commandNotice, "已复制") {
		t.Fatalf("ctrl+y did not confirm copy: %q", m.commandNotice)
	}

	// English + path with spaces should shell-quote the directory.
	m.setLanguage(i18n.English)
	m.trackCommand("run-2", "/sessions s2")
	m.commandReply(`Failed to resume session s2: session belongs to "/tmp/my project/app"; open that project to resume it`)
	if m.panel != nil || m.noticeCopy != "cd '/tmp/my project/app'" || !strings.Contains(m.commandNotice, "Session belongs to another project") {
		t.Fatalf("en foreign session notice mismatch: panel=%v copy=%q notice=%q", m.panel, m.noticeCopy, m.commandNotice)
	}

	// Generic single-line /sessions error also stays inline without opening a panel.
	m.trackCommand("run-3", "/sessions missing")
	m.commandReply("Failed to resume session missing: session not found")
	if m.panel != nil || m.noticeCopy != "" || !strings.Contains(m.commandNotice, "session not found") {
		t.Fatalf("generic single-line error mismatch: panel=%v copy=%q notice=%q", m.panel, m.noticeCopy, m.commandNotice)
	}

	// Multi-line /sessions output still opens the full panel.
	m.trackCommand("run-4", "/sessions")
	m.commandReply("Saved sessions:\n- s1\n- s2")
	if m.panel == nil || !strings.Contains(m.panel.Content, "Saved sessions:") {
		t.Fatalf("multi-line /sessions output did not open panel: %+v", m.panel)
	}
}

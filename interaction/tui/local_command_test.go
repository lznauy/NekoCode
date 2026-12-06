package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	controlruntime "nekocode/runtime"
	"nekocode/util/attachment"
	"nekocode/util/i18n"

	tea "charm.land/bubbletea/v2"
)

type failingStartBot struct{ localFakeBot }

func (b *failingStartBot) StartRun(context.Context, controlruntime.Input) (controlruntime.RunID, error) {
	return "", errors.New("model unavailable")
}

func (b *failingStartBot) StartRunIfCurrent(ctx context.Context, _ string, input controlruntime.Input) (controlruntime.RunID, error) {
	return b.StartRun(ctx, input)
}

type failingSteerBot struct{ localFakeBot }

func (b *failingSteerBot) SteerRun(context.Context, controlruntime.RunID, controlruntime.Input) error {
	return errors.New("steer unavailable")
}

// localFakeBot executes "/local" as a during-task-safe command and defers
// "/run" to the run path, tracking whether a run was ever started.
type localFakeBot struct {
	tickFakeBot
	runs int
}

func (b *localFakeBot) ExecuteLocalCommand(_ context.Context, input string) (string, controlruntime.LocalCommandResult) {
	fields := strings.Fields(input)
	if len(fields) == 0 {
		return "", controlruntime.LocalCommandNotCommand
	}
	switch fields[0] {
	case "/local":
		return "local ok", controlruntime.LocalCommandExecuted
	case "/run":
		return "", controlruntime.LocalCommandRequiresIdle
	default:
		return "", controlruntime.LocalCommandNotCommand
	}
}

func (b *localFakeBot) StartRun(ctx context.Context, input controlruntime.Input) (controlruntime.RunID, error) {
	b.runs++
	return b.tickFakeBot.StartRun(ctx, input)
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
	if m.Messages.Len() != 0 || m.panel == nil || !strings.Contains(m.commandNotice, "图片未发送") {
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

	m.handleProcessingKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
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
	m.handleIdleKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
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
	m.Input.SetValue("follow up")
	m.handleProcessingKey(tea.KeyPressMsg(tea.Key{Code: tea.KeyEnter}))
	if got := m.Input.Value(); got != "follow up" {
		t.Fatalf("steer failure discarded draft: %q", got)
	}
	if m.processingPhase != PhaseWaiting {
		t.Fatalf("steer failure left phase at %q", m.processingPhase)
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

func (b *todoReportBot) ExecuteLocalCommand(ctx context.Context, input string) (string, controlruntime.LocalCommandResult) {
	if input == "/todos" {
		return b.report, controlruntime.LocalCommandExecuted
	}
	return b.localFakeBot.ExecuteLocalCommand(ctx, input)
}

func TestTodoPanelUpdatesDuringWork(t *testing.T) {
	bot := &todoReportBot{report: "已完成 0/2\n▸ 1. 检查\n· 2. 验证"}
	m, err := NewModel(bot)
	if err != nil {
		t.Fatal(err)
	}
	m.transitionTo(stateProcessing)
	m.Input.SetValue("/todos")
	m.handleProcessingKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	p := m.panel
	if p == nil || p.title != "/todos" || p.copyText != bot.report || m.state != stateProcessing {
		t.Fatal("could not inspect active plan during processing")
	}
	bot.report = "已完成 2/2\n✓ 1. 检查\n✓ 2. 验证"
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventTodosUpdated, Payload: []controlruntime.TodoItem{
		{Content: "检查", Status: "completed"}, {Content: "验证", Status: "completed"},
	}})
	if m.panel != p || p.copyText != bot.report || bot.runs != 0 {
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
		if m.panel == nil || m.panel.copyText != bot.report {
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
		if strings.Contains(frame, "测试待办 1 已完成") || m.panel.copyText != report {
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

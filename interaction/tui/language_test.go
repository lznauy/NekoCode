package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	controlruntime "nekocode/runtime"
	"nekocode/util/i18n"
)

func TestLanguageSwitchFromPickerAndAcrossRestarts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	model, err := NewModel(&taskFakeRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	if !model.openCommandMenu("/help") || !strings.Contains(model.Suggestions.View(100), "/language") {
		t.Fatal("language picker missing from command directory")
	}
	model.Input.SetValue("/language")
	model.refreshSuggestions()
	model.handleIdleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(model.Suggestions.View(80), "Interface language") {
		t.Fatal("language menu did not open in English")
	}
	model.Suggestions.SelectValue("/language zh")
	model.handleIdleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if model.language != "zh" || !strings.Contains(model.commandNotice, "简体中文") {
		t.Fatalf("selection did not switch language: %q", model.commandNotice)
	}
	restarted, err := NewModel(&taskFakeRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	restarted.toggleTasks()
	t.Cleanup(restarted.closeTasks)
	if view := ansi.Strip(restarted.taskPanelView(90, 24)); !strings.Contains(view, "子任务") || !strings.Contains(view, "当前会话") {
		t.Fatalf("saved language missing in subtask panel: %s", view)
	}
	// A custom model name and its provider description are display data.
	menu := controlruntime.CommandMenu{Title: "Choose model", Items: []controlruntime.CommandMenuItem{{Label: "工作区", Value: "/model 工作区", Description: "用户配置 / English"}}}
	zh := &Model{language: "zh"}
	got := zh.localizeMenu("/model", menu)
	if got.Title != "选择模型" || got.Items[0].Label != "工作区" || got.Items[0].Description != menu.Items[0].Description {
		t.Fatalf("custom metadata changed: %+v", got)
	}
	restarted.tryLocalCommand("/language fr")
	if restarted.language != "zh" || restarted.panel == nil || !strings.Contains(restarted.panel.content, "用法") {
		t.Fatal("invalid selection changed the preference or lacked usage feedback")
	}
	restarted.tryLocalCommand("/language EN")
	if loadLanguage() != "en" {
		t.Fatal("switching back did not persist")
	}
}

func TestLanguageSaveFailureKeepsCurrentPreference(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.WriteFile(filepath.Join(home, ".nekocode"), []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	m, err := NewModel(&statusFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	if !m.changeLanguage("/language zh") || m.language != "en" || m.panel == nil || !strings.Contains(m.panel.content, "Could not save") {
		t.Fatal("failed save did not preserve the current language and report the error")
	}
}

func TestLanguageSwitchWhileBusyLeavesRunAndDecisionIntact(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	rt := &busyLocalFakeBot{}
	m, err := NewModel(rt)
	if err != nil {
		t.Fatal(err)
	}
	m.transitionTo(stateProcessing)
	m.Input.SetValue("/language ZH")
	m.handleProcessingKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.state != stateProcessing || m.language != "zh" || len(rt.executed) != 0 {
		t.Fatal("language switch reached the runtime or disturbed the running task")
	}
	menu := controlruntime.CommandMenu{Items: []controlruntime.CommandMenuItem{{Value: "/permission full", Submit: true}}}
	for _, tc := range []struct{ lang, warning string }{{"zh", "危险"}, {"en", "Danger"}} {
		m.changeLanguage("/language " + tc.lang)
		row := m.localizeMenu("/permission", menu).Items[0]
		if row.Value != "/permission full" || !row.Submit || !strings.Contains(row.Description, tc.warning) {
			t.Fatalf("incorrect permission choice for %s: %+v", tc.lang, row)
		}
	}
}

// These rendering fixtures assert the Chinese UI independently of the user's preference.
func newChineseTestModel(rt RuntimeClient) (*Model, error) {
	m, err := NewModel(rt)
	if err == nil {
		m.setLanguage("zh")
	}
	return m, err
}

func TestInvalidLanguagePreferenceFallsBackToEnglish(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := languagePath()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("unknown"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := loadLanguage(); got != "en" {
		t.Fatalf("invalid preference selected %q", got)
	}
}

func TestQueuedLanguageSwitchRefreshesOpenPicker(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	m, err := NewModel(&taskFakeRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	m.transitionTo(stateProcessing)
	enqueueText(m, "/language zh")
	m.Input.SetValue("/language")
	m.handleProcessingKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.Update(doneMsg{})
	if m.language != "zh" || !strings.Contains(m.Suggestions.View(80), "界面语言") {
		t.Fatalf("stale picker after queued switch: %s", m.Suggestions.View(80))
	}
	m.Suggestions.SelectValue("/language en")
	m.handleIdleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.language != "en" {
		t.Fatal("selecting English did not switch back")
	}
}

func TestQueueUsesSelectedLanguage(t *testing.T) {
	m, err := NewModel(&tickFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	m.setLanguage("en")
	m.transitionTo(stateProcessing)
	enqueueText(m, "草稿")
	panel, _ := m.queueView()
	if view := ansi.Strip(panel); !strings.Contains(view, "Queued  草稿  Shift+Tab manage") {
		t.Fatalf("queue: %s", view)
	}
	m.setLanguage("zh")
	queueKey(m, tea.KeyTab, tea.ModShift)
	queueKey(m, tea.KeyEnter, 0)
	m.queue.editor.SetValue("")
	panel, _ = m.queueView()
	if !strings.Contains(ansi.Strip(panel), "输入消息") {
		t.Fatalf("editor: %s", panel)
	}
}

func TestEnglishCompletedSubtaskSummary(t *testing.T) {
	m := openedTaskModel(t)
	m.setLanguage("en")
	m.transitionTo(stateProcessing)
	m.taskStates = map[string]string{"example": "completed"}
	m.handleDone(doneMsg{})
	view := ansi.Strip(m.Messages.Render())
	if !strings.Contains(view, "Subtasks Done 1") || !strings.Contains(view, "Ctrl+G") || strings.Contains(view, "子任务") || strings.Contains(view, "查看任务记录") {
		t.Fatalf("completed task: %s", view)
	}
}

func TestHistorySubtaskCountsFollowLanguage(t *testing.T) {
	m, err := NewModel(&tickFakeBot{})
	if err != nil {
		t.Fatal(err)
	}
	history := restoredChatMessages([]controlruntime.DisplayMessage{{Role: "assistant", Blocks: []controlruntime.DisplayBlock{{Summary: true, ToolName: "子任务", Content: "完成 2 · 失败 1 · 未完成 3"}}}})
	m.Messages.AddMessage(history[0])
	for _, tc := range []struct {
		language     i18n.Language
		counts, hint string
	}{{"zh", "子任务 完成 2 · 失败 1 · 未完成 3", "查看任务记录"}, {"en", "Subtasks Done 2 · Failed 1 · Unfinished 3", "view task history"}} {
		m.setLanguage(tc.language)
		view := ansi.Strip(m.Messages.Render())
		if !strings.Contains(view, tc.counts) || !strings.Contains(view, tc.hint) {
			t.Fatalf("%s history: %s", tc.language, view)
		}
	}
}

func TestTaskPromptFailureFollowsDisplayLanguage(t *testing.T) {
	d := &taskDetail{}
	for _, tc := range []struct {
		failure *taskPromptFailure
		en, zh  string
	}{
		{&taskPromptFailure{cause: errors.New("disk error")}, "Could not read the full task prompt: disk error · r retry", "读取完整任务提示词失败：disk error · r 重试"},
		{&taskPromptFailure{start: 42}, "Full prompt for this attempt not found (starting record 42) · r retry", "未找到本轮完整任务提示词（起始记录 42） · r 重试"},
	} {
		d.promptErr = tc.failure
		for lang, want := range map[i18n.Language]string{i18n.English: tc.en, i18n.Chinese: tc.zh} {
			m := Model{language: lang}
			if got := m.taskDetailError(d); got != want {
				t.Errorf("%s: got %q, want %q", lang, got, want)
			}
		}
	}
}

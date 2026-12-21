package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/agent/mode"
	"nekocode/client/tui/internal/commandpanel"
	"nekocode/client/tui/internal/transcript"
	"nekocode/internal/i18n"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

type settingsFakeRuntime struct {
	statusFakeBot
	failure  error
	switches int
	efforts  int
}

func (r *settingsFakeRuntime) SwitchModel(name string) (controlruntime.ModelSelection, error) {
	r.switches++
	if r.failure != nil {
		return r.selection, r.failure
	}
	r.selection.Provider = "test"
	r.selection.Model = name
	return r.selection, nil
}

func (r *settingsFakeRuntime) SetReasoningEffort(effort string) error {
	r.efforts++
	if r.failure != nil {
		return r.failure
	}
	r.selection.ReasoningEffort = effort
	return nil
}

func TestSettingChangesUpdateFooterWithoutMessages(t *testing.T) {
	runtime := &settingsFakeRuntime{statusFakeBot: statusFakeBot{selection: controlruntime.ModelSelection{Provider: "test", Model: "old", ReasoningEffort: "low"}}}
	m, err := NewModel(runtime)
	if err != nil {
		t.Fatal(err)
	}
	before := len(m.Messages.Items())
	for _, value := range []string{" /MODEL next", "/effort high", "/EFFORT AUTO"} {
		if handled, _ := m.tryLocalCommand(value); !handled {
			t.Fatalf("setting not handled: %s", value)
		}
		if len(m.Messages.Items()) != before {
			t.Fatalf("setting added a message: %s", value)
		}
	}
	footer := ansi.Strip(m.Input.View())
	if !strings.Contains(footer, "test/next") || runtime.selection.ReasoningEffort != "" || runtime.switches != 1 || runtime.efforts != 2 {
		t.Fatalf("footer or selection stale: %s %+v", footer, runtime.selection)
	}
}

func TestSettingFailureAndBusyStateRemainVisible(t *testing.T) {
	runtime := &settingsFakeRuntime{failure: errors.New("invalid setting"), statusFakeBot: statusFakeBot{selection: controlruntime.ModelSelection{Model: "old"}}}
	m, _ := newChineseTestModel(runtime)
	before := len(m.Messages.Items())
	m.tryLocalCommand("/model next")
	if m.Messages.Len() != before || m.panel != nil || !strings.Contains(m.commandNotice, "invalid setting") || runtime.selection.Model != "old" {
		t.Fatalf("failure was hidden or opened modal panel: panel=%v notice=%q model=%q", m.panel, m.commandNotice, runtime.selection.Model)
	}
	m.transitionTo(stateProcessing)
	beforeBusy := len(m.Messages.Items())
	m.tryLocalCommand("/effort high")
	if runtime.efforts != 0 || m.Messages.Len() != beforeBusy || m.panel != nil || !strings.Contains(m.commandNotice, "结束") {
		t.Fatalf("busy mutation executed or error hidden: panel=%v notice=%q", m.panel, m.commandNotice)
	}
}

func TestSettingCommandPreservesImageDraftWithoutNotice(t *testing.T) {
	runtime := &settingsFakeRuntime{}
	m, _ := NewModel(runtime)
	m.Input.SetValue("/model next")
	if !m.Input.AddImage("/tmp/setting-draft.png") {
		t.Fatal("cannot add image")
	}
	draft := m.Input.Value()
	before := len(m.Messages.Items())
	m.startChat("/model next", nil)
	if m.Input.Value() != draft || len(m.Input.ImageAttachments()) != 1 || len(m.Messages.Items()) != before {
		t.Fatal("setting lost image draft or added notification")
	}
}

type silentPermissionRuntime struct {
	settingsFakeRuntime
	perm string
}

func (r *silentPermissionRuntime) PermissionMode() string {
	if r.perm != "" {
		return r.perm
	}
	return r.settingsFakeRuntime.PermissionMode()
}

func (r *silentPermissionRuntime) ExecuteInteractiveCommandIfCurrent(_ context.Context, _ string, input string) (string, controlruntime.LocalCommandResult, error) {
	if input == "/permission full" {
		r.perm = "full"
		return "", controlruntime.LocalCommandExecuted, nil
	}
	return "", controlruntime.LocalCommandRequiresIdle, nil
}

func TestPermissionSwitchPreservesImageDraftWithoutNotice(t *testing.T) {
	for _, processing := range []bool{false, true} {
		t.Run(fmt.Sprint(processing), func(t *testing.T) {
			m, err := NewModel(&silentPermissionRuntime{})
			if err != nil {
				t.Fatal(err)
			}
			if processing {
				m.transitionTo(stateProcessing)
			}
			m.Input.SetValue("/permission full")
			if !m.Input.AddImage("/tmp/permission-draft.png") {
				t.Fatal("cannot add image")
			}
			draft, before := m.Input.Value(), len(m.Messages.Items())
			if processing {
				m.Suggestions.OpenMenu("Permission", "", []controlruntime.CommandMenuItem{{Value: "/permission full", Submit: true}})
				m.handleKeyPress(tea.KeyPressMsg{Code: tea.KeyEnter})
			} else {
				m.startChat("/permission full", nil)
			}
			if m.Input.Value() != draft || len(m.Input.ImageAttachments()) != 1 || len(m.Messages.Items()) != before {
				t.Fatal("permission switch lost image draft or added notification")
			}
		})
	}
}

func TestSettingCommandIncludesAllFooterSettings(t *testing.T) {
	for _, input := range []string{"/model next", "/effort high", "/mode plan", "/permission full", "/MODE plan", "  /PERMISSION full"} {
		if !settingCommand(input) {
			t.Errorf("setting not recognized: %q", input)
		}
	}
	for _, input := range []string{"/model", "/effort", "/mode", "/permission", "/local"} {
		if settingCommand(input) {
			t.Errorf("query classified as mutation: %q", input)
		}
	}
}

func TestPermissionAndModeSwitchShowLocalizedNotices(t *testing.T) {
	m, err := NewModel(&silentPermissionRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	m.setLanguage("zh")
	m.startChat("/permission full", nil)
	if m.commandNotice != "权限已切换为 完全权限" {
		t.Fatalf("zh permission notice = %q", m.commandNotice)
	}
	m.setLanguage("en")
	m.startChat("/permission full", nil)
	if m.commandNotice != "Permission set to Full access" {
		t.Fatalf("en permission notice = %q", m.commandNotice)
	}
	m.setLanguage("zh")
	m.setModeNotice(mode.Plan)
	if m.commandNotice != "模式已切换为 规划" {
		t.Fatalf("zh mode notice = %q", m.commandNotice)
	}
	m.setLanguage("en")
	m.setModeNotice(mode.SuperAgent)
	if m.commandNotice != "Mode set to Super" {
		t.Fatalf("en mode notice = %q", m.commandNotice)
	}
}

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
	model.handleKeyPress(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(model.Suggestions.View(80), "Interface language") {
		t.Fatal("language menu did not open in English")
	}
	model.Suggestions.SelectValue("/language zh")
	model.handleKeyPress(tea.KeyPressMsg{Code: tea.KeyEnter})
	if model.language != "zh" || !strings.Contains(model.commandNotice, "简体中文") {
		t.Fatalf("selection did not switch language: %q", model.commandNotice)
	}
	restarted, err := NewModel(&taskFakeRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	restarted.toggleTasks()
	t.Cleanup(restarted.closeTasks)
	if view := ansi.Strip(restarted.tasks.View(90, 24)); !strings.Contains(view, "子任务") || !strings.Contains(view, "当前会话") {
		t.Fatalf("saved language missing in subtask panel: %s", view)
	}
	// A custom model name and its provider description are display data.
	menu := controlruntime.CommandMenu{Title: "Choose model", Items: []controlruntime.CommandMenuItem{{Label: "工作区", Value: "/model 工作区", Description: "用户配置 / English"}}}
	zh := &Model{language: "zh"}
	got := commandpanel.Localize(zh.language, "/model", menu)
	if got.Title != "选择模型" || got.Items[0].Label != "工作区" || got.Items[0].Description != menu.Items[0].Description {
		t.Fatalf("custom metadata changed: %+v", got)
	}
	restarted.tryLocalCommand("/language fr")
	if restarted.language != "zh" || restarted.panel != nil || !strings.Contains(restarted.commandNotice, "用法") {
		t.Fatalf("invalid selection changed the preference or lacked inline usage feedback: panel=%v notice=%q", restarted.panel, restarted.commandNotice)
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
	if !m.changeLanguage("/language zh") || m.language != "en" || m.panel != nil || !strings.Contains(m.commandNotice, "Could not save") {
		t.Fatalf("failed save did not preserve the current language and report inline error: panel=%v notice=%q", m.panel, m.commandNotice)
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
	m.handleKeyPress(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.state != stateProcessing || m.language != "zh" || len(rt.executed) != 0 {
		t.Fatal("language switch reached the runtime or disturbed the running task")
	}
	menu := controlruntime.CommandMenu{Items: []controlruntime.CommandMenuItem{{Value: "/permission full", Submit: true}}}
	for _, tc := range []struct{ lang, warning string }{{"zh", "危险"}, {"en", "Danger"}} {
		m.changeLanguage("/language " + tc.lang)
		row := commandpanel.Localize(m.language, "/permission", menu).Items[0]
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
	m.handleKeyPress(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.Update(doneMsg{})
	if m.language != "zh" || !strings.Contains(m.Suggestions.View(80), "界面语言") {
		t.Fatalf("stale picker after queued switch: %s", m.Suggestions.View(80))
	}
	m.Suggestions.SelectValue("/language en")
	m.handleKeyPress(tea.KeyPressMsg{Code: tea.KeyEnter})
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
	m.taskStates = map[string]protocol.TaskObservation{"example": {Status: "completed"}}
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
	history := transcript.Restore([]controlruntime.DisplayMessage{{Role: "assistant", Blocks: []controlruntime.DisplayBlock{{Summary: true, ToolName: "子任务", Content: "完成 2 · 失败 1 · 未完成 3 · 未知 1"}}}})
	m.Messages.AddMessage(history[0])
	for _, tc := range []struct {
		language     i18n.Language
		counts, hint string
	}{{"zh", "子任务 完成 2 · 失败 1 · 未完成 3 · 未知 1", "查看任务记录"}, {"en", "Subtasks Done 2 · Failed 1 · Unfinished 3 · Unknown 1", "view task history"}} {
		m.setLanguage(tc.language)
		view := ansi.Strip(m.Messages.Render())
		if !strings.Contains(view, tc.counts) || !strings.Contains(view, tc.hint) {
			t.Fatalf("%s history: %s", tc.language, view)
		}
	}
}

type modeFakeRuntime struct {
	statusFakeBot
	session  string
	selected mode.ID
	failure  error
}

func (r *modeFakeRuntime) InteractionMode() controlruntime.InteractionMode {
	return controlruntime.InteractionMode{Selected: r.selected, Options: mode.Definitions()}
}

func (r *modeFakeRuntime) CurrentSessionID() string { return r.session }

func (r *modeFakeRuntime) SetInteractionModeIfCurrent(sessionID string, id mode.ID) error {
	if sessionID != r.session {
		return errors.New("session changed")
	}
	if r.failure != nil {
		return r.failure
	}
	r.selected = id
	return nil
}

func (r *modeFakeRuntime) CommandMenuIfCurrent(_ context.Context, _ string, input string) (controlruntime.CommandMenu, bool) {
	if input != "/mcp" {
		return controlruntime.CommandMenu{}, false
	}
	return controlruntime.CommandMenu{Pending: true, Items: []controlruntime.CommandMenuItem{{Key: "docs", Label: "Docs"}}}, true
}

func TestMCPNoticeRefreshesOnlyItsOwnMenu(t *testing.T) {
	m, err := NewModel(&modeFakeRuntime{selected: mode.Standard})
	if err != nil {
		t.Fatal(err)
	}
	m.Input.SetValue("/mcp")
	m.openCommandMenu("/mcp")
	m.openModePicker()
	m.Suggestions.Cycle(1)
	before, ok := m.Suggestions.Selected()
	if !ok || before.Key == "docs" {
		t.Fatal("mode selection missing")
	}
	m.Update(menuRefreshTick{})
	m.mcpNotice("docs", "connected")
	if after, ok := m.Suggestions.Selected(); !ok || after.Key != before.Key {
		t.Fatalf("MCP notice replaced mode %q with %q", before.Key, after.Key)
	}
	m.handleModeKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	if !m.openCommandMenu("/mcp") {
		t.Fatal("missing MCP menu")
	}
	m.Suggestions.RefreshMenu("loading", "", nil)
	m.mcpNotice("docs", "connected")
	if after, ok := m.Suggestions.Selected(); !ok || after.Key != "docs" {
		t.Fatal("active MCP menu did not refresh")
	}
}

func TestModePickerRejectsSessionSwitchBeforeMutation(t *testing.T) {
	r := &modeFakeRuntime{selected: mode.Standard, session: "first"}
	m, err := NewModel(r)
	if err != nil {
		t.Fatal(err)
	}
	m.openModePicker()
	m.handleModeKey(tea.KeyPressMsg{Code: tea.KeyDown})
	cmd := m.handleModeKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	r.session = "second"
	m.Update(cmd())
	if r.selected != mode.Standard {
		t.Fatal("stale picker changed the second session's mode")
	}
}

func TestModePickerPreservesDraftAndAttachments(t *testing.T) {
	r := &modeFakeRuntime{selected: mode.Standard}
	m, err := newChineseTestModel(r)
	if err != nil {
		t.Fatal(err)
	}
	m.Input.SetValue("unfinished draft")
	if !m.Input.AddImage("/tmp/mode-draft.png") {
		t.Fatal("cannot add image")
	}
	draft := m.Input.Value()
	m.openModePicker()
	if !m.picker.Mode {
		t.Fatal("picker did not open")
	}
	m.handleModeKey(tea.KeyPressMsg{Code: tea.KeyDown})
	cmd := m.handleModeKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("selection produced no mutation")
	}
	m.Update(cmd())
	if r.selected != mode.Plan || m.modeChanging {
		t.Fatal("selection did not settle")
	}
	if m.Input.Value() != draft || len(m.Input.ImageAttachments()) != 1 {
		t.Fatal("mode selection destroyed draft")
	}
	clean := ansi.Strip(m.Input.View())
	if !strings.Contains(clean, "规划") {
		t.Fatalf("selected mode missing from footer: %s", clean)
	}
	r.failure = errors.New("busy")
	m.openModePicker()
	cmd = m.handleModeKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("standard selection produced no mutation")
	}
	m.Update(cmd())
	if r.selected != mode.Plan || !strings.Contains(ansi.Strip(m.Input.View()), "规划") || m.Input.Value() != draft {
		t.Fatal("failed mutation changed displayed mode or draft")
	}
}

func TestModeLabelIsDisplayOnlyAndPickerRespectsBusyLock(t *testing.T) {
	r := &modeFakeRuntime{selected: mode.SuperAgent}
	m, _ := newChineseTestModel(r)
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 35})
	view := strings.Split(ansi.Strip(m.View().Content), "\n")
	actual := -1
	for n, line := range view {
		if strings.Contains(line, "模式：") {
			actual = n
		}
	}
	if actual < 0 {
		t.Fatal("mode label missing")
	}
	if !strings.Contains(view[actual], "模式：协调") || strings.Contains(view[actual], "Super Agent") || strings.Contains(view[actual], "▾") {
		t.Fatalf("unexpected mode label: %s", view[actual])
	}
	m.Update(tea.MouseClickMsg{X: 3, Y: actual, Button: tea.MouseLeft})
	if m.picker.Mode {
		t.Fatal("click opened mode picker")
	}
	m.handleModeKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	m.transitionTo(stateProcessing)
	m.openModePicker()
	if m.picker.Mode {
		t.Fatal("busy picker opened")
	}
}

func TestOneShotPlanDisplaySurvivesStatusAndResetsOnCompletion(t *testing.T) {
	r := &modeFakeRuntime{selected: mode.Standard}
	m, _ := newChineseTestModel(r)
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunStarted})
	plan, _ := mode.Resolve(mode.Plan)
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventInputAccepted, Payload: controlruntime.MessagePayload{Content: "/plan inspect", InteractionMode: plan.Snapshot}})
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventSystemMessage})
	if !strings.Contains(ansi.Strip(m.Input.View()), "规划*") {
		t.Fatal("status refresh lost active policy")
	}
	// Steering has no new policy and must not replace the captured one.
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventInputAccepted, Payload: controlruntime.MessagePayload{Content: "more context"}})
	if !strings.Contains(ansi.Strip(m.Input.View()), "规划*") {
		t.Fatal("steering replaced active policy")
	}
	m.handleRuntimeEvent(controlruntime.Event{Type: controlruntime.EventRunDone})
	if strings.Contains(ansi.Strip(m.Input.View()), "规划") {
		t.Fatal("one-shot mode stuck after completion")
	}
}

func TestPastingWhileModePickerOpenRestoresInputFocus(t *testing.T) {
	m, _ := NewModel(&modeFakeRuntime{selected: mode.Standard})
	m.openModePicker()
	m.Update(tea.PasteMsg{Content: "pasted draft"})
	if m.picker.Mode {
		t.Fatal("paste left focus in hidden mode picker")
	}
	before := m.Input.Value()
	m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	if m.Input.Value() == before {
		t.Fatal("typing remained trapped after paste")
	}
}

func TestLateModeReplyDoesNotOverwriteNewSessionMode(t *testing.T) {
	r := &modeFakeRuntime{selected: mode.Standard}
	m, _ := NewModel(r)
	m.openModePicker()
	m.handleModeKey(tea.KeyPressMsg{Code: tea.KeyDown})
	cmd := m.handleModeKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	reply := cmd()             // Mutation completed in session A; reply is still queued.
	r.selected = mode.Standard // Another client activates session B.
	m.load.generation++
	m.Input.SetValue("session B draft")
	m.refreshRuntimeStatus()
	m.Update(reply)
	if strings.Contains(ansi.Strip(m.Input.View()), "规划") {
		t.Fatal("late session A reply overwrote session B mode")
	}
	if m.Input.Value() != "session B draft" || m.modeChanging {
		t.Fatal("late reply lost draft or left input locked")
	}
}

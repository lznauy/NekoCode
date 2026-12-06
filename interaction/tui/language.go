package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"nekocode/interaction/tui/components/processing"
	controlruntime "nekocode/runtime"
	"nekocode/util/fs"
	"nekocode/util/i18n"
)

func languagePath() string { return filepath.Join(fs.NekocodeHome(), "tui-language") }

func loadLanguage() i18n.Language {
	data, err := fs.ReadRegularFile(context.Background(), languagePath(), 32)
	if err == nil && strings.TrimSpace(string(data)) == string(i18n.Chinese) {
		return i18n.Chinese
	}
	return i18n.English
}

func (m *Model) setLanguage(language i18n.Language) {
	m.language = language
	m.ConfirmBar.Language = language
	m.QuestionBar.Language = language
	m.Splash.Language = language
	m.Header.Language = language
	m.Suggestions.Language = language
	m.Input.SetLanguage(language)
	m.Messages.SetLanguage(language)
	m.Messages.UpdateProcessing(func(item *processing.ProcessingItem) {
		if summary := m.taskSummary(); summary != "" {
			item.SetSubagentSummary(summary + " · Ctrl+G")
		}
	})
	if m.queue.editor != nil {
		m.queue.editor.SetLanguage(language)
	}
	if m.tasks != nil {
		m.tasks.renderedView = ""
		if m.tasks.detail != nil {
			m.tasks.detail.list.Invalidate()
			m.rebuildTaskDetail()
		}
	}
	if m.Suggestions.IsMenu() && m.browsePage != "" && !m.modePicker {
		if !m.loadCommandMenu(m.browsePage, true) {
			m.closeSessionPickers()
		}
	} else if m.Suggestions.Visible() && !m.Suggestions.IsMenu() {
		selected, ok := m.Suggestions.Selected()
		m.refreshSuggestions()
		if ok {
			m.Suggestions.SelectValue(selected.Value)
		}
	}
}

func (m *Model) languageMenu() controlruntime.CommandMenu {
	return controlruntime.CommandMenu{
		Title: m.language.Text("界面语言", "Interface language"),
		Items: []controlruntime.CommandMenuItem{
			{Value: "/language en", Label: "English", Current: m.language != i18n.Chinese, Submit: true},
			{Value: "/language zh", Label: "简体中文", Current: m.language == i18n.Chinese, Submit: true},
		},
	}
}

func (m *Model) changeLanguage(input string) bool {
	fields := strings.Fields(input)
	if len(fields) == 0 || !strings.EqualFold(fields[0], "/language") {
		return false
	}
	var language i18n.Language
	if len(fields) == 2 {
		language = i18n.Language(strings.ToLower(fields[1]))
	}
	if language != i18n.English && language != i18n.Chinese {
		m.showCommandResult(input, m.language.Text("用法：/language zh 或 /language en", "Usage: /language zh or /language en"))
		return true
	}
	path := languagePath()
	err := os.MkdirAll(filepath.Dir(path), 0700)
	if err == nil {
		err = fs.WritePrivateAtomic(path, []byte(string(language)+"\n"))
	}
	if err != nil {
		m.showCommandResult(input, m.language.Text("无法保存语言设置：", "Could not save language preference: ")+err.Error())
		return true
	}
	m.setLanguage(language)
	m.commandNotice = m.language.Text("界面语言已切换为简体中文", "Interface language set to English")
	return true
}

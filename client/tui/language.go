package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"nekocode/client/tui/components/processing"
	"nekocode/internal/fs"
	"nekocode/internal/i18n"
	"nekocode/internal/slash"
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
	if m.panel != nil && m.panel.Activity != nil {
		m.panel.Activity.Language = language
	}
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
		m.tasks.SetLanguage(language)
	}
	m.refreshOpenSuggestions()
}

func (m *Model) changeLanguage(input string) bool {
	name, args := slash.Split(input)
	if name != "/language" {
		return false
	}
	language := i18n.Language(strings.ToLower(args))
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

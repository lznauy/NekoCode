package tui

import (
	"fmt"
	"strings"

	"nekocode/internal/slash"
	"nekocode/runtime/api"
)

type modelSwitcher interface {
	SwitchModel(string) (api.ModelSelection, error)
}

type effortSwitcher interface{ SetReasoningEffort(string) error }

// settingCommand identifies mutations whose successful result is already
// visible in the input footer. Queries and usage feedback keep their normal UI.
func settingCommand(value string) bool {
	name, args := slash.Split(value)
	return args != "" && (name == "/model" || name == "/effort" || name == "/mode" || name == "/permission")
}

func (m *Model) changeModelSetting(value string) bool {
	name, args := slash.Split(value)
	if args == "" {
		return false
	}
	var change func() error
	switch name {
	case "/model":
		source, ok := m.Runtime.(modelSwitcher)
		if !ok {
			return false
		}
		change = func() error { _, err := source.SwitchModel(strings.Join(strings.Fields(args), " ")); return err }
	case "/effort":
		source, ok := m.Runtime.(effortSwitcher)
		if !ok {
			return false
		}
		change = func() error {
			effort, extra := slash.CutWord(args)
			if extra != "" {
				return fmt.Errorf("usage: /effort <value>")
			}
			effort = strings.ToLower(effort)
			if effort == "auto" {
				effort = ""
			}
			return source.SetReasoningEffort(effort)
		}
	default:
		return false
	}
	if m.state == stateProcessing {
		m.showCommandResult(value, m.language.Text("请在当前任务结束后执行此命令", "Wait for the current task to finish before running this command."))
		return true
	}
	if err := change(); err != nil {
		m.showCommandResult(value, err.Error())
	}
	m.refreshRuntimeStatus()
	m.resizeMessages()
	return true
}

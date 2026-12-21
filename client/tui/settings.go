package tui

import (
	"fmt"
	"strings"

	"nekocode/agent/mode"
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

func (m *Model) setPermissionNotice(perm string) {
	tr := m.language.Text
	var label string
	switch strings.ToLower(strings.TrimSpace(perm)) {
	case "manual":
		label = tr("手动审批", "Manual")
	case "auto":
		label = tr("自动审批", "Automatic")
	case "full":
		label = tr("完全权限", "Full access")
	default:
		label = strings.TrimSpace(perm)
	}
	if label == "" {
		return
	}
	m.noticeCopy = ""
	m.commandNotice = tr("权限已切换为 ", "Permission set to ") + label
}

func (m *Model) setModeNotice(id mode.ID) {
	tr := m.language.Text
	var label string
	switch id {
	case mode.Standard:
		label = tr("标准", "Standard")
	case mode.Plan:
		label = tr("规划", "Plan")
	case mode.SuperAgent:
		label = tr("协调", "Super")
	default:
		label = strings.TrimSpace(string(id))
	}
	if label == "" {
		return
	}
	m.noticeCopy = ""
	m.commandNotice = tr("模式已切换为 ", "Mode set to ") + label
}

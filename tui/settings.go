package tui

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"nekocode/agent/mode"
	"nekocode/internal/slash"
	"nekocode/runtime/api"
)

type modelSwitcher interface {
	SwitchModel(string) (api.ModelSelection, error)
}

type effortSwitcher interface{ SetReasoningEffort(string) error }

type modelOptionsReader interface {
	ModelOptions() ([]api.ModelOption, string)
}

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
		change = func() error {
			return m.applyModelSetting(source, strings.Join(strings.Fields(args), " "))
		}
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

func (m *Model) applyModelSetting(source modelSwitcher, full string) error {
	if reader, ok := m.Runtime.(modelOptionsReader); ok {
		if options, active := reader.ModelOptions(); len(options) > 0 {
			for _, opt := range options {
				if opt.Name == full {
					_, err := source.SwitchModel(full)
					return err
				}
			}
			if i := strings.LastIndexByte(full, ' '); i > 0 {
				candidateName, candidateEffort := full[:i], full[i+1:]
				for _, opt := range options {
					if opt.Name != candidateName {
						continue
					}
					effort, ok := parseSettingEffort(candidateEffort)
					if !ok || !optionSupportsEffort(opt, effort) {
						return fmt.Errorf("model %q supports reasoning effort: %v", cmp.Or(opt.Model, opt.Name), optionEffortValues(opt))
					}
					effortSource, ok := m.Runtime.(effortSwitcher)
					if !ok {
						return fmt.Errorf("reasoning effort switching is unavailable")
					}
					if opt.Name == active {
						return effortSource.SetReasoningEffort(effort)
					}
					selection, err := source.SwitchModel(opt.Name)
					if err != nil {
						return err
					}
					if canonicalSettingEffort(selection.ReasoningEffort) == effort {
						return nil
					}
					return effortSource.SetReasoningEffort(effort)
				}
			}
			_, err := source.SwitchModel(full)
			return err
		}
	}

	modelName, effort, hasEffort := splitModelSettingArgs(full)
	if !hasEffort {
		_, err := source.SwitchModel(full)
		return err
	}
	effortSource, ok := m.Runtime.(effortSwitcher)
	if !ok {
		_, err := source.SwitchModel(full)
		return err
	}
	selection, err := source.SwitchModel(modelName)
	if err != nil {
		// If a custom model name happens to end with an effort keyword,
		// fall back to switching with the full name.
		if _, fallbackErr := source.SwitchModel(full); fallbackErr == nil {
			return nil
		}
		return err
	}
	if canonicalSettingEffort(selection.ReasoningEffort) == effort {
		return nil
	}
	return effortSource.SetReasoningEffort(effort)
}

func optionSupportsEffort(opt api.ModelOption, effort string) bool {
	if effort == "" {
		return true
	}
	return slices.Contains(opt.ReasoningEfforts, effort)
}

func optionEffortValues(opt api.ModelOption) []string {
	values := make([]string, 1, len(opt.ReasoningEfforts)+1)
	values[0] = "auto"
	return append(values, opt.ReasoningEfforts...)
}

func splitModelSettingArgs(args string) (modelName, effort string, hasEffort bool) {
	i := strings.LastIndexByte(args, ' ')
	if i <= 0 {
		return args, "", false
	}
	parsed, ok := parseSettingEffort(args[i+1:])
	if !ok {
		return args, "", false
	}
	return args[:i], parsed, true
}

func parseSettingEffort(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto", "default":
		return "", true
	case "none", "off", "disabled":
		return "none", true
	case "minimal", "low", "medium", "high", "xhigh", "max":
		return strings.ToLower(strings.TrimSpace(raw)), true
	default:
		return "", false
	}
}

func canonicalSettingEffort(raw string) string {
	if parsed, ok := parseSettingEffort(raw); ok {
		return parsed
	}
	return strings.ToLower(strings.TrimSpace(raw))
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

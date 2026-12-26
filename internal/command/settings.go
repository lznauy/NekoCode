package command

import (
	"context"
	"fmt"
	"strings"

	"nekocode/internal/config"
	"nekocode/internal/i18n"
	"nekocode/protocol"
	"nekocode/tools/permission"
)

func registerModel(p *Parser, deps Deps) {
	p.RegisterInfo("model", "Choose model and reasoning effort", func(ctx context.Context, argText string) string {
		if deps.CurrentModel == nil {
			return "Model selection is unavailable."
		}
		current := func() string {
			model := deps.CurrentModel()
			return model.Provider + "/" + model.Model
		}
		if argText == "" {
			var sb strings.Builder
			fmt.Fprintf(&sb, "Current: %s\n", current())
			if deps.SelectableModels != nil {
				models, _ := deps.SelectableModels()
				sb.WriteString("Available:\n")
				for _, model := range models {
					fmt.Fprintf(&sb, "  %s\n", model.Name)
				}
			}
			sb.WriteString("\n/model <name> [effort] to switch")
			return sb.String()
		}
		var models []config.ModelConfig
		if deps.SelectableModels != nil {
			models, _ = deps.SelectableModels()
		}
		name, effortArg, targetModel, hasTarget := parseModelCommandArgs(argText, models)
		var effort string
		if effortArg != "" {
			if deps.SetReasoningEffort == nil {
				return "Reasoning effort switching is unavailable."
			}
			parsed, ok := config.ParseReasoningEffort(effortArg)
			if !ok {
				if hasTarget {
					return "Usage: /model " + name + " [" + strings.Join(config.ReasoningCapabilityFor(targetModel).Values(), "|") + "]"
				}
				return "Unsupported reasoning effort: " + effortArg
			}
			if hasTarget {
				capability := config.ReasoningCapabilityFor(targetModel)
				if !capability.Supports(parsed) {
					return "Usage: /model " + name + " [" + strings.Join(capability.Values(), "|") + "]"
				}
			}
			effort = parsed
		}
		// The visible selection can be temporary. Only the settings owner
		// knows whether an explicit choice still needs to be saved.
		if deps.SwitchModel == nil {
			return "Model switching is unavailable."
		}
		if err := deps.SwitchModel(name); err != nil {
			return err.Error()
		}
		if effortArg != "" {
			if !hasTarget {
				capability := config.ReasoningCapabilityFor(deps.CurrentModel())
				if !capability.Supports(effort) {
					return "Usage: /model " + name + " [" + strings.Join(capability.Values(), "|") + "]"
				}
			}
			if err := deps.SetReasoningEffort(effort); err != nil {
				return "Failed to switch reasoning effort: " + err.Error()
			}
			return settingFeedback(ctx, "Switched to "+current()+" (Effort: "+displayReasoningEffort(effort)+")")
		}
		return settingFeedback(ctx, "Switched to "+current())
	})

	p.RegisterMenu("model", func(ctx context.Context, argText string) (protocol.CommandMenu, bool) {
		if argText != "" || deps.SelectableModels == nil {
			return protocol.CommandMenu{}, false
		}
		language := i18n.FromContext(ctx, "")
		models, active := deps.SelectableModels()
		items := make([]protocol.CommandMenuItem, 0, len(models))
		for _, model := range models {
			item := protocol.CommandMenuItem{
				Value:       "/model " + model.Name,
				Label:       model.Name,
				Description: model.Provider + " / " + model.Model,
				Submit:      true,
				Current:     model.Name == active,
			}
			levels := config.ReasoningCapabilityFor(model).Values()
			if len(levels) > 1 {
				currentLevel := normalizedEffortMenuValue(model.ReasoningEffort)
				actions := make([]protocol.CommandMenuAction, 0, len(levels))
				for _, level := range levels {
					actions = append(actions, protocol.CommandMenuAction{
						Label:   effortMenuLabel(level, language),
						Value:   "/model " + model.Name + " " + level,
						Current: level == currentLevel,
					})
				}
				item.Actions = actions
			}
			items = append(items, item)
		}
		return protocol.CommandMenu{Title: "Choose model", Empty: "No models configured", Items: items}, true
	})
}

func parseModelCommandArgs(argText string, models []config.ModelConfig) (name, effortArg string, target config.ModelConfig, found bool) {
	full := strings.Join(strings.Fields(argText), " ")
	for _, model := range models {
		if model.Name == full {
			return full, "", model, true
		}
	}
	if i := strings.LastIndexByte(full, ' '); i > 0 {
		candidateName := full[:i]
		candidateEffort := full[i+1:]
		for _, model := range models {
			if model.Name == candidateName {
				return candidateName, candidateEffort, model, true
			}
		}
		if len(models) == 0 {
			if _, ok := config.ParseReasoningEffort(candidateEffort); ok {
				return candidateName, candidateEffort, config.ModelConfig{}, false
			}
		}
	}
	return full, "", config.ModelConfig{}, false
}

func normalizedEffortMenuValue(effort string) string {
	parsed, ok := config.ParseReasoningEffort(effort)
	if !ok {
		return strings.ToLower(strings.TrimSpace(effort))
	}
	if parsed == "" {
		return "auto"
	}
	return parsed
}

func effortMenuLabel(level string, language i18n.Language) string {
	label := level
	switch level {
	case "auto":
		label = "Auto"
	case "none":
		label = "Off"
	}
	return language.Option(label)
}

func registerEffort(p *Parser, deps Deps) {
	p.RegisterInfo("effort", "Choose the reasoning effort", func(ctx context.Context, argText string) string {
		if deps.CurrentModel == nil {
			return "Reasoning effort is unavailable."
		}
		model := deps.CurrentModel()
		if argText == "" {
			return "Effort: " + displayReasoningEffort(model.ReasoningEffort)
		}
		capability := config.ReasoningCapabilityFor(model)
		effort, ok := config.ParseReasoningEffort(argText)
		if !ok || !capability.Supports(effort) {
			return "Usage: /effort [" + strings.Join(capability.Values(), "|") + "]"
		}
		if deps.SetReasoningEffort == nil {
			return "Reasoning effort switching is unavailable."
		}
		if err := deps.SetReasoningEffort(effort); err != nil {
			return "Failed to switch reasoning effort: " + err.Error()
		}
		return settingFeedback(ctx, "Effort: "+displayReasoningEffort(effort))
	})

	p.RegisterMenu("effort", func(ctx context.Context, argText string) (protocol.CommandMenu, bool) {
		if argText != "" || deps.CurrentModel == nil {
			return protocol.CommandMenu{}, false
		}
		model := deps.CurrentModel()
		currentValue := model.ReasoningEffort
		capability := config.ReasoningCapabilityFor(model)
		language := i18n.FromContext(ctx, "")
		notice := capability.ReferenceNotice()
		// Clients without a language preference retain the original reference notice.
		if notice != "" && language == i18n.English {
			notice = fmt.Sprintf("(based on %s; unconfirmed by this provider)", capability.Reference)
		}
		levels := capability.Values()
		currentValue = normalizedEffortMenuValue(currentValue)
		items := make([]protocol.CommandMenuItem, 0, len(levels))
		for _, level := range levels {
			description := reasoningEffortDescription(level, language)
			if notice != "" {
				description += " " + notice
			}
			items = append(items, protocol.CommandMenuItem{
				Value: "/effort " + level, Label: effortMenuLabel(level, language),
				Description: description,
				Submit:      true, Current: level == currentValue,
			})
		}
		return protocol.CommandMenu{Title: language.Text("推理强度", "Reasoning effort"), Items: items}, true
	})
}

func displayReasoningEffort(effort string) string {
	trimmed := strings.ToLower(strings.TrimSpace(effort))
	if trimmed == "" || trimmed == "auto" {
		return "Auto"
	}
	return trimmed
}

func reasoningEffortDescription(effort string, language i18n.Language) string {
	switch effort {
	case "auto":
		return language.Text("使用服务商或模型的默认设置", "Use the provider/model default")
	case "none":
		return language.Text("在支持的模型上关闭推理", "Disable reasoning when supported")
	case "minimal":
		return language.Text("使用最低推理预算", "Minimum reasoning budget")
	case "low":
		return language.Text("优先速度，减少推理", "Faster, lighter reasoning")
	case "medium":
		return language.Text("平衡速度和推理深度", "Balanced reasoning")
	case "high":
		return language.Text("深入推理", "Deeper reasoning")
	case "xhigh":
		return language.Text("在支持的模型上使用极高推理强度", "Extra-high reasoning when supported")
	default:
		return language.Text("在支持的模型上使用最高推理强度", "Maximum reasoning when supported")
	}
}

func registerPermission(p *Parser, deps Deps) {
	p.RegisterLocalInfo("permission", "Show or switch the permission mode", func(ctx context.Context, argText string) string {
		if deps.PermissionOptions == nil || deps.SetPermissionMode == nil {
			return "Permission mode is unavailable."
		}
		if argText == "" {
			current, _ := deps.PermissionOptions()
			return permissionModeStatus(current)
		}
		var mode permission.Mode
		var message string
		switch strings.ToLower(argText) {
		case "manual":
			mode, message = permission.ModeManual, "已切回手动审批模式。"
		case "auto":
			if _, canAuto := deps.PermissionOptions(); !canAuto {
				return "auto 模式不可用（未接入判定引擎）。"
			}
			mode, message = permission.ModeAuto, autoModeWarning()
		case "full":
			mode, message = permission.ModeFull, fullAccessWarning()
		default:
			return "Usage: /permission [manual|auto|full]"
		}
		// The owner rechecks availability while changing the mode. A rejected
		// request must leave the previous mode and any live approval intact.
		if !deps.SetPermissionMode(mode) {
			if mode == permission.ModeAuto {
				return "auto 模式不可用（判定引擎已关闭）。"
			}
			return "Permission mode is unavailable."
		}
		return settingFeedback(ctx, message)
	})

	p.RegisterMenu("permission", func(_ context.Context, argText string) (protocol.CommandMenu, bool) {
		if argText != "" || deps.PermissionOptions == nil || deps.SetPermissionMode == nil {
			return protocol.CommandMenu{}, false
		}
		access, canAuto := deps.PermissionOptions()
		manualDesc := "Prompt for approval on guarded commands (default)"
		fullDesc := "Run ALL commands with no approval — DANGEROUS"
		items := []protocol.CommandMenuItem{
			{Value: "/permission manual", Label: "manual", Description: manualDesc, Submit: true, Current: access == permission.ModeManual},
		}
		if canAuto {
			items = append(items, protocol.CommandMenuItem{Value: "/permission auto", Label: "auto", Description: "Jev 优先判定 shell 指令，安全直接执行，可疑弹授权", Submit: true, Current: access == permission.ModeAuto})
		}
		items = append(items, protocol.CommandMenuItem{Value: "/permission full", Label: "full (全接管)", Description: fullDesc, Submit: true, Current: access == permission.ModeFull})
		return protocol.CommandMenu{Title: "Permission mode", Items: items}, true
	})
}

func permissionModeStatus(mode permission.Mode) string {
	switch mode {
	case permission.ModeFull:
		return "Permission: FULL（全接管）· /permission manual 恢复审批"
	case permission.ModeAuto:
		return "Permission: auto · 未匹配规则的 shell 指令经 Jev 判定，安全则直接执行 · /permission [manual|auto|full] 切换"
	default:
		return "Permission: manual · /permission [manual|auto|full] 切换"
	}
}

func settingFeedback(ctx context.Context, message string) string {
	if protocol.HasCommandStatusDisplay(ctx) {
		return ""
	}
	return message
}

// autoModeWarning is the note shown on entering auto mode. Jev judging is
// fail-closed here: unavailable or uncertain always falls back to prompting.
func autoModeWarning() string {
	return "已切换 auto 模式：shell 指令由 Jev 优先判定，安全直接执行，" +
		"危险、不确定或 Jev 不可用均弹授权（sudo 等硬拒绝规则除外）。/permission manual 关闭。"
}

// fullAccessWarning is the one-line risk note shown on entering full-takeover
// mode. The persistent reminder lives in the status bar (Perm: FULL), so the
// command output stays short.
func fullAccessWarning() string {
	return "⚠ 全接管已开启：所有命令免审批直接执行（deny 规则仍生效），重启自动恢复。/permission manual 关闭。"
}

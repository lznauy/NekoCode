package extension

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"nekocode/bot/command"
	"nekocode/bot/extension/mcp"
	"nekocode/protocol"
	"nekocode/util/i18n"
)

func (m *Manager) RegisterCommands(handler *command.Handler) {
	m.mu.Lock()
	m.commands = handler
	m.syncSkillCommandsLocked()
	m.mu.Unlock()
	p := handler.Parser()
	if m.packageRole {
		return
	}
	p.RegisterInfo("a2a", "Manage external A2A agents, check connectivity and inspect session tasks", func(ctx context.Context, cmd *command.Command) (string, bool) {
		if m.taskRole != nil && len(cmd.Args) > 0 && (cmd.Args[0] == "tasks" || cmd.Args[0] == "status") {
			ctx = protocol.WithTaskRole(ctx, m.taskRole())
		}
		return m.a2a.Command(ctx, cmd.Args), true
	})
	p.SetLocalSubcommands("a2a", "enable", "disable")
	p.RegisterMenu("a2a", func(ctx context.Context, cmd *command.Command) (protocol.CommandMenu, bool) {
		if m.taskRole != nil && !protocol.HasTaskRole(ctx) {
			ctx = protocol.WithTaskRole(ctx, m.taskRole())
		}
		return m.a2a.Menu(ctx, cmd.Args)
	})
	p.RegisterLocalInfo("skills", "Show skills and load errors", func(ctx context.Context, _ *command.Command) (string, bool) {
		return m.skillReport(i18n.FromContext(ctx, i18n.English)), true
	})
	p.RegisterMenu("skills", func(ctx context.Context, cmd *command.Command) (protocol.CommandMenu, bool) {
		if len(cmd.Args) != 0 {
			return protocol.CommandMenu{}, false
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		lang := i18n.FromContext(ctx, i18n.Chinese)
		menu := protocol.CommandMenu{Title: lang.Text("技能", "Skills"), Empty: lang.Text("没有可用技能", "No skills available")}
		loaded := m.skills.LoadedSet()
		for _, sk := range m.skills.List() {
			item := protocol.CommandMenuItem{Label: sk.Name, Key: sk.Name, Description: sk.Description, Value: "$" + sk.Name, Submit: true}
			if loaded[sk.Name] {
				item.Tag = lang.Text("已加载", "Loaded")
				item.Current = true
			}
			menu.Items = append(menu.Items, item)
		}
		if n := len(m.skills.LoadErrors()); n > 0 {
			menu.Items = append(menu.Items, protocol.CommandMenuItem{Label: fmt.Sprintf(lang.Text("加载错误 · %d", "Load errors · %d"), n), Value: "/skills", Submit: true})
		}
		return menu, true
	})
	for _, action := range []string{"login", "logout", "cancel"} {
		// Hidden: the /mcp menu drives these on the user's behalf (login is
		// its only entry point in interactive UIs), but they stay executable
		// for text transports without a picker.
		p.RegisterHiddenInfo("mcp-"+action, "MCP OAuth "+action, func(ctx context.Context, cmd *command.Command) (string, bool) {
			if len(cmd.Args) == 0 {
				return "Usage: /mcp-" + action + " <server>", true
			}
			return m.mcpOAuthCommand(ctx, mcpCommandTail(cmd, 0), action, ""), true
		})
	}
	p.RegisterLocalInfo("mcp", "查看 MCP 服务器并启用或停用连接", func(ctx context.Context, cmd *command.Command) (string, bool) {
		if len(cmd.Args) == 0 {
			return m.mcpStatus(), true
		}
		args, revision, skip := cmd.Args, "", 0
		if value, ok := strings.CutPrefix(args[0], "--if-match="); ok {
			if value == "" {
				return "MCP 菜单已过期，请重新打开 /mcp", true
			}
			args, revision, skip = args[1:], value, 1
		}
		if len(args) < 2 {
			return "用法：/mcp [enable|disable <服务器名>]", true
		}
		name := mcpCommandTail(cmd, skip+1)
		action := args[0]
		if revision != "" && (action == "login" || action == "logout" || action == "cancel") {
			return m.mcpOAuthCommand(ctx, name, action, revision), true
		}
		if action != "enable" && action != "disable" {
			return "用法：/mcp [enable|disable <服务器名>]", true
		}
		if m.setMCPEnabled == nil {
			return "当前运行时不支持修改 MCP 配置", true
		}
		enabled := action == "enable"
		if err := m.setMCPEnabled(ctx, name, enabled, revision); err != nil {
			return err.Error(), true
		}
		if protocol.HasCommandStatusDisplay(ctx) {
			return "", true
		}
		if enabled {
			return name + " 已启用。", true
		}
		return name + " 已停用。", true
	})
	p.RegisterMenu("mcp", m.mcpMenu)
}

// Strip command words from the original input, preserving whitespace within a name.
func mcpCommandTail(cmd *command.Command, skip int) string {
	raw := strings.TrimSpace(cmd.Raw)
	if raw == "" {
		return strings.Join(cmd.Args[skip:], " ")
	}
	for _, word := range strings.Fields(raw)[:1+skip] {
		raw = strings.TrimSpace(strings.TrimPrefix(raw, word))
	}
	return raw
}

func (m *Manager) mcpOAuthCommand(ctx context.Context, name, action, revision string) string {
	if err := m.MCPAuthorizationAction(name, action, revision); err != nil {
		return err.Error()
	}
	if action == "login" {
		return name + " 授权已启动，链接生成后将通知；也可用 /mcp 查看或取消。"
	}
	if protocol.HasCommandStatusDisplay(ctx) {
		return ""
	}
	return "MCP " + action + " done. Use /mcp to check status."
}

func (m *Manager) mcpMenu(ctx context.Context, cmd *command.Command) (protocol.CommandMenu, bool) {
	if len(cmd.Args) > 0 {
		return protocol.CommandMenu{}, false
	}
	lang := i18n.FromContext(ctx, i18n.Chinese)
	health, definitions, names := m.mcpInventory()
	if len(names) == 0 {
		return protocol.CommandMenu{Title: lang.Text("MCP 服务器", "MCP servers"), Empty: lang.Text("未连接任何 MCP 服务器", "No connected MCP servers")}, true
	}
	pending := false
	items := make([]protocol.CommandMenuItem, 0, len(names))
	for _, name := range names {
		h, running := health[name]
		definition, configured := definitions[name]
		source, sourceDetail := mcpDisplaySource(definition, configured, h, lang)
		if configured && m.setMCPEnabled != nil && definition.Revision != "" {
			label, operation := lang.Text("启用", "Enable"), "enable"
			tag := lang.Text("已停用", "Disabled")
			detail := sourceDetail
			if definition.Enabled {
				label, operation, tag = lang.Text("停用", "Disable"), "disable", lang.Text("已启用", "Enabled")
				state := lang.Text("未加载", "Not loaded")
				switch h.Status {
				case mcp.StatusReady:
					state = fmt.Sprintf(lang.Text("已就绪 · %d 个工具", "Ready · %d tools"), h.ToolCount)
				case mcp.StatusStarting:
					pending = true
					state = lang.Text("连接中", "Connecting")
				case mcp.StatusError:
					state = lang.Text("连接失败 · ", "Connection failed · ") + h.Error
				case mcp.StatusAuthRequired:
					state = lang.Text("需要授权", "Authorization required")
				case mcp.StatusAuthorizing:
					state = lang.Text("等待浏览器授权", "Waiting for browser authorization")
				}
				detail = state + " · " + detail
			}
			prefix := "/mcp --if-match=" + definition.Revision + " "
			toggle := protocol.CommandMenuAction{Label: label, Value: prefix + operation + " " + name, RefreshMenu: "/mcp"}
			row := protocol.CommandMenuItem{Key: name, Label: name, Description: detail, Tag: tag, Value: toggle.Value, Submit: true, Actions: []protocol.CommandMenuAction{toggle}}
			if definition.Enabled && (h.Status == mcp.StatusAuthRequired || h.Status == mcp.StatusAuthorizing || (h.Status == mcp.StatusError && definition.URL != "")) {
				row.Actions = append(row.Actions, protocol.CommandMenuAction{Label: lang.Text("授权", "Authorize"), Value: prefix + "login " + name})
			}
			if definition.Enabled && h.Status == mcp.StatusAuthorizing {
				row.Actions = append(row.Actions, protocol.CommandMenuAction{Label: lang.Text("取消授权", "Cancel authorization"), Value: prefix + "cancel " + name})
			}
			if definition.Enabled && m.mcp.HasStoredCredential(name) {
				row.Actions = append(row.Actions, protocol.CommandMenuAction{Label: lang.Text("退出登录", "Sign out"), Value: prefix + "logout " + name})
			}
			items = append(items, row)
			continue
		}
		description := sourceDetail
		if description == source {
			description = ""
		}
		// Logout only makes sense for servers that actually hold a stored
		// OAuth credential; stdio and never-authorized remotes omit the row.
		logout := m.mcp.HasStoredCredential(name)
		if configured && !definition.Enabled {
			items = append(items, protocol.CommandMenuItem{
				Label: name + lang.Text(" · 已禁用 · ", " · Disabled · ") + source, Description: description,
				Value: "/mcp", Current: true,
			})
			continue
		}
		if !running {
			items = append(items, protocol.CommandMenuItem{
				Label: name + lang.Text(" · 未加载 · ", " · Not loaded · ") + source, Description: description,
				Value: "/mcp", Current: true,
			})
			continue
		}
		switch h.Status {
		case mcp.StatusReady:
			// Green and inert: nothing to do for an authorized server.
			items = append(items, protocol.CommandMenuItem{
				Label:       fmt.Sprintf(lang.Text("%s · 已就绪（%d 个工具） · %s", "%s · Ready (%d tools) · %s"), name, h.ToolCount, source),
				Description: description, Value: "/mcp", Current: true,
			})
			if logout {
				items = append(items, logoutItem(name, lang))
			}
		case mcp.StatusAuthRequired:
			items = append(items, protocol.CommandMenuItem{
				Label: name + lang.Text(" · 需要授权 · ", " · Authorization required · ") + source, Description: lang.Text("回车获取授权链接 · ", "Press Enter for the authorization link · ") + description,
				Value: "/mcp-login " + name, Submit: true,
			})
			if logout {
				items = append(items, logoutItem(name, lang))
			}
		case mcp.StatusAuthorizing:
			items = append(items, protocol.CommandMenuItem{
				Label: name + lang.Text(" · 等待浏览器授权 · ", " · Waiting for browser authorization · ") + source, Description: lang.Text("回车重新显示授权链接 · ", "Press Enter to show the authorization link again · ") + description,
				Value: "/mcp-login " + name, Submit: true,
			})
			items = append(items, protocol.CommandMenuItem{
				Label: name + lang.Text(" · 取消授权", " · Cancel authorization"), Description: lang.Text("放弃等待中的浏览器授权", "Cancel pending browser authorization"),
				Value: "/mcp-cancel " + name, Submit: true,
			})
		case mcp.StatusError:
			item := protocol.CommandMenuItem{
				Label: name + lang.Text(" · 连接失败 · ", " · Connection failed · ") + source, Description: strings.TrimSpace(h.Error + " · " + description),
				Value: "/mcp", Current: true,
			}
			if mcpIsRemote(definition, configured, h) {
				item.Value = "/mcp-login " + name
				item.Current = false
				item.Submit = true
			}
			items = append(items, item)
			if logout {
				items = append(items, logoutItem(name, lang))
			}
		default:
			items = append(items, protocol.CommandMenuItem{
				Label: name + lang.Text(" · 连接中 · ", " · Connecting · ") + source, Description: description, Value: "/mcp", Current: true,
			})
		}
	}
	return protocol.CommandMenu{Title: lang.Text("MCP 服务器", "MCP servers"), Empty: lang.Text("未连接任何 MCP 服务器", "No connected MCP servers"), Items: items, Pending: pending}, true
}

// logoutItem offers credential deletion for a connected server.
func logoutItem(name string, lang i18n.Language) protocol.CommandMenuItem {
	return protocol.CommandMenuItem{
		Label: name + lang.Text(" · 退出登录", " · Sign out"), Description: lang.Text("删除本机保存的授权凭据", "Delete the saved credentials on this device"),
		Value: "/mcp-logout " + name, Submit: true,
	}
}

// mcpStatus merges user-visible host definitions with runtime health. This
// keeps disabled or failed-to-register workspace entries visible; plugin and
// session servers are described by their runtime owner label.
func (m *Manager) mcpStatus() string {
	health, definitions, names := m.mcpInventory()
	if len(names) == 0 {
		return "未连接任何 MCP 服务器。"
	}
	ready := 0
	var b strings.Builder
	for _, name := range names {
		h := health[name]
		if h.Status == mcp.StatusReady {
			ready++
		}
		definition, configured := definitions[name]
		fmt.Fprintf(&b, "  %-20s %s\n", name, strings.Join(mcpStatusParts(name, h, definition, configured, m.mcp.HasStoredCredential(name)), " · "))
		if h.AuthURL != "" {
			fmt.Fprintf(&b, "    授权链接：%s\n", h.AuthURL)
		}
	}
	return fmt.Sprintf("MCP 服务器 · %d/%d 已就绪\n%s", ready, len(names), strings.TrimRight(b.String(), "\n"))
}

func (m *Manager) mcpInventory() (map[string]mcp.Health, map[string]ConfiguredMCP, []string) {
	m.mu.Lock()
	definitions := make(map[string]ConfiguredMCP, len(m.configuredMCP)+len(m.configMCP))
	for _, definition := range m.configuredMCP {
		definitions[definition.Name] = definition
	}
	for name, cfg := range m.configMCP {
		if _, exists := definitions[name]; !exists {
			definitions[name] = ConfiguredMCP{Name: name, Source: "配置", URL: cfg.URL, Command: cfg.Command, Args: append([]string(nil), cfg.Args...), Enabled: true}
		}
	}
	m.mu.Unlock()
	health := m.mcp.Health()
	namesByValue := make(map[string]struct{}, len(health)+len(definitions))
	for name := range health {
		namesByValue[name] = struct{}{}
	}
	for name := range definitions {
		namesByValue[name] = struct{}{}
	}
	names := make([]string, 0, len(namesByValue))
	for name := range namesByValue {
		names = append(names, name)
	}
	sort.Strings(names)
	return health, definitions, names
}

func mcpStatusParts(name string, h mcp.Health, definition ConfiguredMCP, configured, storedCredential bool) []string {
	status := h.Status
	if status == "" {
		status = "未加载"
		if configured && !definition.Enabled {
			status = "已禁用"
		}
	}
	parts := []string{status}
	remote := mcpIsRemote(definition, configured, h)
	switch {
	case h.Status == mcp.StatusReady:
		parts = append(parts, fmt.Sprintf("%d tools", h.ToolCount))
	case h.Status == mcp.StatusAuthRequired:
		// The SDK error behind this state is noise; the actionable hint is
		// the command. Once a login flow starts, the URL line appears above.
		if remote {
			parts = append(parts, fmt.Sprintf("运行 /mcp-login %s 完成授权", name))
		}
	case h.Status == mcp.StatusAuthorizing:
		if remote {
			parts = append(parts, fmt.Sprintf("运行 /mcp-cancel %s 取消授权", name))
		}
		if h.Error != "" {
			parts = append(parts, h.Error)
		}
	case h.Error != "":
		parts = append(parts, h.Error)
	}
	if h.Status == mcp.StatusError && remote {
		parts = append(parts, fmt.Sprintf("运行 /mcp-login %s 重新连接", name))
	}
	if remote && storedCredential {
		parts = append(parts, fmt.Sprintf("运行 /mcp-logout %s 删除已保存凭据", name))
	}
	source, detail := mcpDisplaySource(definition, configured, h, i18n.Chinese)
	parts = append(parts, source)
	if detail != "" && detail != source {
		parts = append(parts, detail)
	}
	if definition.Command != "" {
		parts = append(parts, strings.TrimSpace(definition.Command+" "+strings.Join(definition.Args, " ")))
	}
	return parts
}

// Configured definitions are authoritative for transport type. OAuth health
// identifies remote plugin/session servers that have no host definition.
func mcpIsRemote(definition ConfiguredMCP, configured bool, h mcp.Health) bool {
	if configured {
		return definition.URL != ""
	}
	return h.AuthURL != "" || h.Status == mcp.StatusAuthRequired || h.Status == mcp.StatusAuthorizing
}

func mcpDisplaySource(definition ConfiguredMCP, configured bool, h mcp.Health, lang i18n.Language) (string, string) {
	if !configured || definition.Source == "" {
		source := mcpOwnerLabel(h.Owner, lang)
		return source, source
	}
	if definition.Source == "配置" {
		source := lang.Text("配置", "Configuration")
		return source, source
	}
	return lang.Text("工作区", "Workspace"), definition.Source
}

// mcpOwnerLabel turns a lifecycle owner ID into a short source label.
func mcpOwnerLabel(owner string, lang i18n.Language) string {
	prefix, rest, found := strings.Cut(owner, ":")
	if !found {
		return owner
	}
	switch prefix {
	case "config":
		return lang.Text("配置", "Configuration")
	case "session":
		name, _, _ := strings.Cut(rest, ":")
		if name == "" {
			return prefix
		}
		return lang.Text("会话 ", "Session ") + name
	default:
		return owner
	}
}

func (m *Manager) skillReport(lang i18n.Language) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out strings.Builder
	out.WriteString(lang.Text("技能：\n", "Skills:\n"))
	for _, sk := range m.skills.List() {
		fmt.Fprintf(&out, "- $%s", sk.Name)
		if sk.DisableModelInvocation {
			out.WriteString(lang.Text("（仅手动调用）", " (manual-only)"))
		}
		out.WriteString("\n")
	}
	errors := m.skills.LoadErrors()
	paths := make([]string, 0, len(errors))
	for path := range errors {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	if len(paths) > 0 {
		out.WriteString(lang.Text("\n技能加载错误：\n", "\nSkill load errors:\n"))
	}
	for _, path := range paths {
		fmt.Fprintf(&out, "- %s: %s\n", path, errors[path])
	}
	return out.String()
}

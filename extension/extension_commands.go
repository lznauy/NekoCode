package extension

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"nekocode/extension/mcp"
	"nekocode/internal/i18n"
	"nekocode/internal/slash"
	"nekocode/protocol"
)

// CommandRegistrar lets a host provide its own command routing. RegisterSkills
// replaces the dynamic skill list whenever the extension catalog changes.
type CommandRegistrar interface {
	RegisterInfo(name, description string, run func(context.Context, string) string)
	RegisterLocalInfo(name, description string, run func(context.Context, string) string)
	RegisterHiddenInfo(name, description string, run func(context.Context, string) string)
	RegisterMenu(name string, menu func(context.Context, string) (protocol.CommandMenu, bool))
	RegisterSkills(names []string, load func(string) (string, bool))
}

func (m *Manager) RegisterCommands(p CommandRegistrar) {
	m.bindCommands(p)
	if m.packageRole {
		return
	}
	p.RegisterInfo("a2a", "Manage external A2A agents, check connectivity and inspect session tasks", func(ctx context.Context, argText string) string {
		args := strings.Fields(argText)
		if m.taskRole != nil && len(args) > 0 && (args[0] == "tasks" || args[0] == "status") {
			ctx = protocol.WithTaskRole(ctx, m.taskRole())
		}
		return m.a2a.Command(ctx, args)
	})
	p.RegisterMenu("a2a", func(ctx context.Context, argText string) (protocol.CommandMenu, bool) {
		args := strings.Fields(argText)
		if m.taskRole != nil && len(args) == 1 && args[0] == "tasks" {
			ctx = protocol.WithTaskRole(ctx, m.taskRole())
		}
		return m.a2a.Menu(ctx, args)
	})
	p.RegisterLocalInfo("skills", "Show skills and load errors", func(ctx context.Context, _ string) string {
		return m.skillReport(i18n.FromContext(ctx, i18n.English))
	})
	p.RegisterMenu("skills", m.skillMenu)
	for _, action := range []string{"login", "logout", "cancel"} {
		// Hidden: the /mcp menu drives these on the user's behalf (login is
		// its only entry point in interactive UIs), but they stay executable
		// for text transports without a picker.
		p.RegisterHiddenInfo("mcp-"+action, "MCP OAuth "+action, func(ctx context.Context, argText string) string {
			if argText == "" {
				return "Usage: /mcp-" + action + " <server>"
			}
			return m.mcpOAuthCommand(ctx, argText, action, "")
		})
	}
	p.RegisterLocalInfo("mcp", "查看 MCP 服务器并启用或停用连接", m.mcpCommand)
	p.RegisterMenu("mcp", m.mcpMenu)
}

func (m *Manager) bindCommands(p CommandRegistrar) {
	m.ops.Lock()
	defer m.ops.Unlock()
	m.commands = p
	m.publishSkills()
}

func (m *Manager) mcpCommand(ctx context.Context, argText string) string {
	if argText == "" {
		return m.mcpStatus()
	}
	req := slash.ParseMCP(argText)
	if req.EmptyRevision {
		return "MCP 菜单已过期，请重新打开 /mcp"
	}
	if req.Revision != "" && req.Server != "" {
		switch req.Verb {
		case "login", "logout", "cancel":
			return m.mcpOAuthCommand(ctx, req.Server, req.Verb, req.Revision)
		}
	}
	if req.Server == "" || !req.Toggle() {
		return "用法：/mcp [enable|disable <服务器名>]"
	}
	if m.setMCPEnabled == nil {
		return "当前运行时不支持修改 MCP 配置"
	}
	enabled := req.Verb == "enable"
	if err := m.setMCPEnabled(ctx, req.Server, enabled, req.Revision); err != nil {
		return err.Error()
	}
	if protocol.HasCommandStatusDisplay(ctx) {
		return ""
	}
	if enabled {
		return req.Server + " 已启用。"
	}
	return req.Server + " 已停用。"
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

// A disabled host definition and a transport can share a name. Only the
// actual owner contributes connection state and authorization actions.
type mcpEntry struct {
	ConfiguredMCP
	health mcp.Health
}

func (m *Manager) mcpInventory() []mcpEntry {
	m.mu.Lock()
	defer m.mu.Unlock()
	health := m.mcp.Health()
	entries := make([]mcpEntry, 0, max(len(health), len(m.hostMCP)))
	for i := range m.hostMCP {
		def := &m.hostMCP[i]
		name := def.name
		entry := mcpEntry{ConfiguredMCP: def.view(name)}
		if h := health[name]; h.Owner == "config:"+name {
			entry.health = h
			delete(health, name)
		}
		entries = append(entries, entry)
	}
	if len(health) == 0 {
		return entries
	}
	for name, h := range health {
		entries = append(entries, mcpEntry{ConfiguredMCP: ConfiguredMCP{Name: name, Enabled: true}, health: h})
	}
	slices.SortStableFunc(entries, func(a, b mcpEntry) int { return strings.Compare(a.Name, b.Name) })
	return entries
}

func (e mcpEntry) source(lang i18n.Language) (string, string) {
	switch e.Source {
	case "":
		return mcpOwnerLabel(e.health.Owner, lang), ""
	case "配置":
		return lang.Text("配置", "Configuration"), ""
	default:
		return lang.Text("工作区", "Workspace"), e.Source
	}
}

func (e mcpEntry) remote() bool { return e.URL != "" || e.health.Remote }

func (e mcpEntry) canLogin() bool {
	switch e.health.Status {
	case mcp.StatusAuthRequired, mcp.StatusAuthorizing, mcp.StatusError:
		return e.remote()
	}
	return false
}

func (e mcpEntry) state(lang i18n.Language) string {
	if !e.Enabled {
		return lang.Text("已禁用", "Disabled")
	}
	switch e.health.Status {
	case mcp.StatusReady:
		return fmt.Sprintf(lang.Text("已就绪 · %d 个工具", "Ready · %d tools"), e.health.ToolCount)
	case mcp.StatusStarting:
		return lang.Text("连接中", "Connecting")
	case mcp.StatusError:
		return lang.Text("连接失败", "Connection failed")
	case mcp.StatusAuthRequired:
		return lang.Text("需要授权", "Authorization required")
	case mcp.StatusAuthorizing:
		return lang.Text("等待浏览器授权", "Waiting for browser authorization")
	default:
		return lang.Text("未加载", "Not loaded")
	}
}

func (m *Manager) mcpMenu(ctx context.Context, argText string) (protocol.CommandMenu, bool) {
	if argText != "" {
		return protocol.CommandMenu{}, false
	}
	lang := i18n.FromContext(ctx, i18n.Chinese)
	menu := protocol.CommandMenu{Title: lang.Text("MCP 服务器", "MCP servers"), Empty: lang.Text("未连接任何 MCP 服务器", "No connected MCP servers")}
	for _, e := range m.mcpInventory() {
		menu.Pending = menu.Pending || e.health.Status == mcp.StatusStarting
		logout := e.remote() && e.health.Owner != "" && m.mcp.HasStoredCredential(e.Name)
		if m.setMCPEnabled != nil && e.Revision != "" {
			menu.Items = append(menu.Items, e.toggleRow(lang, logout))
		} else {
			menu.Items = e.appendStatusRows(menu.Items, lang, logout)
		}
	}
	return menu, true
}

func (e mcpEntry) toggleRow(lang i18n.Language, logout bool) protocol.CommandMenuItem {
	source, detail := e.source(lang)
	if detail == "" {
		detail = source
	}
	verb, label, tag := "enable", lang.Text("启用", "Enable"), lang.Text("已停用", "Disabled")
	if e.Enabled {
		verb, label, tag = "disable", lang.Text("停用", "Disable"), lang.Text("已启用", "Enabled")
		state := e.state(lang)
		if e.health.Status == mcp.StatusError {
			state += " · " + e.health.Error
		}
		detail = state + " · " + detail
	}
	prefix := "/mcp " + slash.RevisionFlag + e.Revision + " "
	toggle := protocol.CommandMenuAction{Label: label, Value: prefix + verb + " " + e.Name, RefreshMenu: "/mcp"}
	row := protocol.CommandMenuItem{Key: e.Name, Label: e.Name, Description: detail, Tag: tag, Value: toggle.Value, Submit: true, Actions: []protocol.CommandMenuAction{toggle}}
	if e.canLogin() {
		row.Actions = append(row.Actions, protocol.CommandMenuAction{Label: lang.Text("授权", "Authorize"), Value: prefix + "login " + e.Name})
	}
	if e.health.Status == mcp.StatusAuthorizing {
		row.Actions = append(row.Actions, protocol.CommandMenuAction{Label: lang.Text("取消授权", "Cancel authorization"), Value: prefix + "cancel " + e.Name})
	}
	if logout {
		row.Actions = append(row.Actions, protocol.CommandMenuAction{Label: lang.Text("退出登录", "Sign out"), Value: prefix + "logout " + e.Name})
	}
	return row
}

func (e mcpEntry) appendStatusRows(items []protocol.CommandMenuItem, lang i18n.Language, logout bool) []protocol.CommandMenuItem {
	source, detail := e.source(lang)
	var hint string
	switch e.health.Status {
	case mcp.StatusAuthRequired:
		hint = lang.Text("回车获取授权链接", "Press Enter for the authorization link")
	case mcp.StatusAuthorizing:
		hint = lang.Text("回车重新显示授权链接", "Press Enter to show the authorization link again")
	case mcp.StatusError:
		hint = e.health.Error
	}
	if hint != "" {
		if detail != "" {
			hint += " · " + detail
		}
		detail = hint
	}
	row := protocol.CommandMenuItem{Label: e.Name + " · " + e.state(lang) + " · " + source, Description: detail, Value: "/mcp", Current: true}
	if e.canLogin() {
		row.Value, row.Submit, row.Current = "/mcp-login "+e.Name, true, false
	}
	items = append(items, row)
	switch {
	case e.health.Status == mcp.StatusAuthorizing:
		items = append(items, protocol.CommandMenuItem{
			Label: e.Name + lang.Text(" · 取消授权", " · Cancel authorization"), Description: lang.Text("放弃等待中的浏览器授权", "Cancel pending browser authorization"),
			Value: "/mcp-cancel " + e.Name, Submit: true,
		})
	case logout && e.health.Status != mcp.StatusStarting:
		items = append(items, protocol.CommandMenuItem{
			Label: e.Name + lang.Text(" · 退出登录", " · Sign out"), Description: lang.Text("删除本机保存的授权凭据", "Delete the saved credentials on this device"),
			Value: "/mcp-logout " + e.Name, Submit: true,
		})
	}
	return items
}

func (m *Manager) mcpStatus() string {
	entries := m.mcpInventory()
	if len(entries) == 0 {
		return "未连接任何 MCP 服务器。"
	}
	ready := 0
	var b strings.Builder
	for _, e := range entries {
		if e.health.Status == mcp.StatusReady {
			ready++
		}
		logout := e.remote() && e.health.Owner != "" && m.mcp.HasStoredCredential(e.Name)
		fmt.Fprintf(&b, "  %-20s %s\n", e.Name, strings.Join(e.statusParts(logout), " · "))
		if e.health.AuthURL != "" {
			fmt.Fprintf(&b, "    授权链接：%s\n", e.health.AuthURL)
		}
	}
	return fmt.Sprintf("MCP 服务器 · %d/%d 已就绪\n%s", ready, len(entries), strings.TrimRight(b.String(), "\n"))
}

func (e mcpEntry) statusParts(storedCredential bool) []string {
	h := e.health
	status := h.Status
	if status == "" {
		status = e.state(i18n.Chinese)
	}
	parts := []string{status}
	switch h.Status {
	case mcp.StatusReady:
		parts = append(parts, fmt.Sprintf("%d tools", h.ToolCount))
	case mcp.StatusAuthRequired:
		// The SDK error behind this state is noise. The link is shown below.
		if e.canLogin() {
			parts = append(parts, fmt.Sprintf("运行 /mcp-login %s 完成授权", e.Name))
		}
	default:
		if h.Status == mcp.StatusAuthorizing && e.remote() {
			parts = append(parts, fmt.Sprintf("运行 /mcp-cancel %s 取消授权", e.Name))
		}
		if h.Error != "" {
			parts = append(parts, h.Error)
		}
		if h.Status == mcp.StatusError && e.canLogin() {
			parts = append(parts, fmt.Sprintf("运行 /mcp-login %s 重新连接", e.Name))
		}
	}
	if e.remote() && storedCredential {
		parts = append(parts, fmt.Sprintf("运行 /mcp-logout %s 删除已保存凭据", e.Name))
	}
	source, detail := e.source(i18n.Chinese)
	parts = append(parts, source)
	if detail != "" {
		parts = append(parts, detail)
	}
	if e.Command != "" {
		parts = append(parts, strings.TrimSpace(e.Command+" "+strings.Join(e.Args, " ")))
	}
	return parts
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
		encoded, _, _ := strings.Cut(rest, ":")
		name, err := url.QueryUnescape(encoded)
		if err != nil || name == "" {
			return prefix
		}
		return lang.Text("会话 ", "Session ") + name
	default:
		return owner
	}
}

func (m *Manager) skillMenu(ctx context.Context, argText string) (protocol.CommandMenu, bool) {
	if argText != "" {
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
	paths := slices.Sorted(maps.Keys(errors))
	if len(paths) > 0 {
		out.WriteString(lang.Text("\n技能加载错误：\n", "\nSkill load errors:\n"))
	}
	for _, path := range paths {
		fmt.Fprintf(&out, "- %s: %s\n", path, errors[path])
	}
	return out.String()
}

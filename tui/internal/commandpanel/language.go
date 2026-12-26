package commandpanel

import (
	"slices"
	"strings"

	"nekocode/internal/i18n"
	"nekocode/runtime/api"
)

// Commands retain their executable spelling in both languages.
type menuText struct{ zh, en string }

var commandDescriptions = map[string]menuText{
	"/im":             {"消息渠道", "Manage messaging channels"},
	"/language":       {"切换界面语言", "Switch interface language"},
	"/btw":            {"旁路提问，不影响主任务", "Ask a read-only side question"},
	"/help":           {"查看可用命令", "Show available commands"},
	"/todos":          {"查看当前计划的全部待办", "View all steps in the active checklist"},
	"/context":        {"查看上下文用量", "Show context usage"},
	"/compact":        {"立即压缩上下文", "Compact context now"},
	"/new":            {"开始新会话", "Start a new conversation"},
	"/rewind":         {"将文件恢复到指定消息的检查点", "Restore files to a user message"},
	"/model":          {"选择模型与推理强度", "Choose model and reasoning effort"},
	"/effort":         {"选择推理强度", "Choose the reasoning effort"},
	"/permission":     {"查看或切换权限模式", "Show or switch the permission mode"},
	"/mode":           {"选择会话工作模式", "Select the session work mode"},
	"/plan":           {"在修改前制定计划", "Plan before making changes"},
	"/index":          {"查看或重建项目索引", "Inspect or rebuild the project index"},
	"/goal":           {"管理会话目标", "Manage a persistent session goal"},
	"/fork":           {"从当前对话创建分支会话", "Fork the current conversation into a new session"},
	"/sessions":       {"恢复已保存的会话", "Resume a saved session"},
	"/export":         {"导出会话上下文", "Export conversation context"},
	"/a2a":            {"管理外部 A2A 智能体、检查连接并查看会话任务", "Manage external A2A agents, check connectivity and inspect session tasks"},
	"/skills":         {"查看技能及加载错误", "Show skills and load errors"},
	"/mcp":            {"查看 MCP 服务器并启用或停用连接", "Manage MCP servers and connections"},
	"/hooks":          {"查看生命周期事件与当前激活的 Hook", "Inspect lifecycle events and active hooks"},
	"/workspace":      {"查看或重新加载项目配置", "Show project configuration; /workspace reload to refresh"},
	"/worktree":       {"查看、比较、应用或删除工作树改动", "Manage isolated task results: list, diff, verify, apply, remove, prune"},
	"/connect":        {"配置或连接消息渠道", "Configure or connect a messaging channel"},
	"/disconnect":     {"断开消息渠道", "Disconnect a messaging channel"},
	"/inbox":          {"查看需求收件箱与重启恢复状态", "View the request inbox and recovery status"},
	"/demand-resume":  {"继续尚未开始的恢复需求", "Resume a recovered request"},
	"/demand-discard": {"忽略恢复需求记录", "Discard a recovered request"},
	"/task-add":       {"向指定任务追加指示", "Append instructions to a task"},
	"/task-stop":      {"停止指定后台任务", "Stop a background task"},
	"/task-find":      {"搜索指定任务的输出", "Search task output"},
	"/task-export":    {"将指定任务的输出导出到文件", "Export task output to a file"},
	"/task-review":    {"重新排队验收", "Queue a task for review again"},
	"/tasks-stop":     {"停止协调轮次、后台任务和排队需求", "Stop coordination, background tasks and queued requests"},
	"/turns":          {"查看主 Agent 轮次与工具调用 · Alt+T", "View main agent turns and tool calls · Alt+T"},
	"/tasks":          {"查看子任务执行记录 · Ctrl+G", "View subtask history · Ctrl+G"},
}

// Only translate application-owned choices. Rows naming models, skills,
// servers, sessions and tasks contain user or provider data.
var menuChoices = map[string]struct{ label, description menuText }{
	"/index status":        {menuText{"查看状态", "Status"}, menuText{"查看文件、语言、同步时间和监听状态", "Show files, languages, last sync and watcher health"}},
	"/index rebuild":       {menuText{"重建索引", "Rebuild"}, menuText{"备份并重建项目索引", "Back up and rebuild the project index"}},
	"/workspace":           {menuText{"查看配置", "View configuration"}, menuText{"查看项目配置", "Show project configuration"}},
	"/workspace reload":    {menuText{"重新加载", "Reload"}, menuText{"刷新项目配置", "Refresh project configuration"}},
	"/worktree list":       {menuText{"当前会话", "Current session"}, menuText{"列出保留的工作树", "List retained worktrees"}},
	"/worktree list --all": {menuText{"全部会话", "All sessions"}, menuText{"查看所有会话保留的工作树", "Inspect retained worktrees across sessions"}},
	"/worktree diff":       {menuText{"查看差异", "Diff"}, menuText{"查看任务的改动", "Show task changes"}},
	"/worktree verify":     {menuText{"检查补丁", "Verify"}, menuText{"检查补丁与主工作区的匹配情况", "Check patch against main working copy"}},
	"/worktree apply":      {menuText{"应用改动", "Apply"}, menuText{"应用任务的改动", "Apply task changes"}},
	"/worktree prune":      {menuText{"清理预览", "Prune preview"}, menuText{"预览已删除会话的工作树清理结果", "Preview orphan worktree cleanup"}},
	"/worktree remove":     {menuText{"移除工作树", "Remove"}, menuText{"移除保留的工作树", "Remove a retained worktree"}},
	"/permission manual":   {menuText{"手动审批", "Manual"}, menuText{"执行受限命令前请求批准（默认）", "Prompt for approval on guarded commands (default)"}},
	"/permission auto":     {menuText{"自动审批", "Automatic"}, menuText{"由 Jev 检查命令，可疑命令仍需批准", "Let Jev check commands and ask for approval when needed"}},
	"/permission full":     {menuText{"完全权限", "Full access"}, menuText{"危险操作 · 执行命令免审批", "Danger · Skip approval for commands"}},
	"/mode standard":       {menuText{"标准", "Standard"}, menuText{"按当前权限分析并执行任务", "Analyze and execute tasks under the current permissions"}},
	"/mode plan":           {menuText{"规划", "Plan"}, menuText{"只读探索并制定计划，禁用命令执行、修改和委派", "Read-only exploration and planning; no shell, changes or delegation"}},
	"/mode super-agent":    {menuText{"协调", "Super"}, menuText{"读取已知文件，协调后台任务", "Read known files and coordinate background work"}},
}

var menuHeadings = []menuText{
	{"命令目录", "Commands"}, {"消息渠道", "Messaging channels"}, {"暂无可用命令", "No commands available"}, {"技能", "Skills"}, {"没有可用技能", "No skills available"},
	{"项目索引", "Project index"}, {"工作区", "Workspace"}, {"管理工作树", "Manage worktrees"}, {"工作树任务", "Worktree tasks"},
	{"本会话没有保留的工作树", "No retained worktrees in this session"}, {"选择模型", "Choose model"}, {"尚未配置模型", "No models configured"},
	{"权限模式", "Permission mode"}, {"推理强度", "Reasoning effort"}, {"工作模式", "Work mode"}, {"恢复会话", "Resume session"}, {"暂无已保存的会话", "No saved sessions"},
	{"回退到消息", "Rewind to message"}, {"暂无可用检查点", "No rewind points available"}, {"选择连接器", "Choose connector"}, {"尚未注册连接器", "No connectors registered"},
	{"断开连接器", "Disconnect connector"}, {"暂无活动连接器", "No active connectors"}, {"后台任务", "Background tasks"}, {"暂无后台任务", "No background tasks"},
	{"需求收件箱", "Request inbox"}, {"暂无排队需求记录", "No queued requests"}, {"MCP 服务器", "MCP servers"}, {"未连接任何 MCP 服务器", "No connected MCP servers"},
	{"外部 Agent · A2A", "External agents · A2A"}, {"会话目标", "Session goal"}, {"Telegram 操作", "Telegram actions"}, {"飞书操作", "Feishu actions"}, {"企业微信操作", "WeCom actions"}, {"QQ 机器人操作", "QQBot actions"}, {"尚未配置账号", "No profiles configured"},
}

// Keys are executable paths. Profile names in the rows below these menus are user data.
var connectorChoiceTitles = map[string]menuText{
	"/im connect qqbot sandbox":   {"QQ 机器人运行环境", "QQBot environment"},
	"/im connect telegram use":    {"切换 Telegram 配置", "Switch Telegram profile"},
	"/im connect telegram pair":   {"配对 Telegram 配置", "Pair Telegram profile"},
	"/im connect telegram unpair": {"取消 Telegram 配对", "Unpair Telegram profile"},
	"/im connect telegram remove": {"移除 Telegram 配置", "Remove Telegram profile"},
	"/im connect telegram delete": {"删除 Telegram 配置", "Delete Telegram profile"},
}

var connectorNames = map[string]menuText{
	"telegram": {"Telegram", "Telegram"}, "feishu": {"飞书", "Feishu"},
	"wecom": {"企业微信", "WeCom"}, "qqbot": {"QQ 机器人", "QQBot"},
}

var connectorStates = []menuText{
	{"已注册", "registered"}, {"运行中", "running"}, {"已停止", "stopped"},
	{"未配置", "unconfigured"}, {"错误", "error"},
}

func translateMenuText(l i18n.Language, value string, catalog []menuText) string {
	for _, text := range catalog {
		if value == text.zh || value == text.en {
			return l.Text(text.zh, text.en)
		}
	}
	return value
}

func Localize(lang i18n.Language, input string, menu api.CommandMenu) api.CommandMenu {
	menu.Title = translateMenuText(lang, menu.Title, menuHeadings)
	if title, ok := connectorChoiceTitles[menu.Title]; ok && strings.EqualFold(input, menu.Title) {
		menu.Title = lang.Text(title.zh, title.en)
	}
	menu.Empty = translateMenuText(lang, menu.Empty, menuHeadings)
	menu.Items = slices.Clone(menu.Items)
	for i := range menu.Items {
		item := &menu.Items[i]
		key := strings.TrimSpace(item.Value)
		if input == "/" {
			if key == "/mcp" && item.Description == "查看当前角色绑定的 MCP 服务" {
				item.Description = lang.Text(item.Description, "View MCP servers bound to the current role")
			} else if text, ok := commandDescriptions[key]; ok && (item.Description == "" || item.Description == text.zh || item.Description == text.en) {
				item.Description = lang.Text(text.zh, text.en)
				if key == "/todos" {
					item.Description += " · Alt+P"
				}
			}
		} else if choice, ok := menuChoices[key]; ok && strings.Fields(key)[0] == input {
			item.Label = lang.Text(choice.label.zh, choice.label.en)
			item.Description = lang.Text(choice.description.zh, choice.description.en)
		} else {
			localizeMenuRow(lang, input, item)
		}
	}
	return menu
}

// Runtime menus can also contain extension metadata. Match built-in menu text
// exactly and leave unknown labels and descriptions in their original language.
var actionText = []menuText{
	{"已加载", "Loaded"}, {"已启用", "Enabled"}, {"已停用", "Disabled"}, {"已就绪", "Ready"}, {"启用", "Enable"}, {"停用", "Disable"}, {"检查", "Check"}, {"授权", "Authorize"}, {"取消授权", "Cancel authorization"}, {"退出登录", "Sign out"},
	{"配置示例", "Configuration example"}, {"本会话任务", "Session tasks"}, {"选择已派发的任务，查询远端进度", "Select a dispatched task to check its progress"}, {"重新加载配置", "Reload configuration"},
	{"查看详情", "View details"}, {"设置目标", "Set goal"}, {"输入目标并开始执行", "Enter a goal and start work"},
	{"暂停", "pause"}, {"继续", "resume"}, {"接受结果", "accept"}, {"确认提案", "confirm"}, {"调整目标", "refine"}, {"检查进度", "check"}, {"委派任务", "delegate"}, {"清除目标", "clear"},
	{"连接", "connect"}, {"添加", "add"}, {"添加令牌", "token"}, {"配置列表", "profiles"}, {"列出配置", "list"}, {"切换配置", "use"}, {"配对", "pair"}, {"取消配对", "unpair"}, {"移除", "remove"}, {"删除", "delete"}, {"重置", "reset"}, {"状态", "status"}, {"断开连接", "disconnect"}, {"停止", "stop"}, {"启动", "start"}, {"沙箱", "sandbox"},
	{"使用当前配置连接", "Connect using the active profile"}, {"使用已保存的配置连接", "Connect using saved configuration"}, {"添加机器人：[名称] <机器人令牌>", "Add a bot: [name] <bot-token>"}, {"列出机器人配置", "List bot profiles"}, {"切换当前配置", "Switch active profile"}, {"配对指定配置（默认使用当前配置）", "Pair a profile (active by default)"}, {"取消配对（默认使用当前配置）", "Unpair a profile (active by default)"}, {"移除配置", "Remove a profile"},
	{"重置 Telegram 配置", "Reset Telegram configuration"}, {"查看连接状态", "Show connector status"}, {"停止连接器", "Stop the connector"}, {"启动连接器", "Start the connector"},
	{"保存应用凭据：<应用 ID> <密钥>", "Save app credentials: <app-id> <app-secret>"}, {"配对飞书账号", "Pair your Feishu account"}, {"取消飞书账号配对", "Unpair your Feishu account"}, {"重置飞书配置", "Reset Feishu configuration"},
	{"保存机器人凭据：<机器人 ID> <密钥>", "Save bot credentials: <bot-id> <secret>"}, {"配对企业微信账号", "Pair your WeCom account"}, {"取消企业微信账号配对", "Unpair your WeCom account"}, {"重置企业微信配置", "Reset WeCom configuration"},
	{"保存应用凭据：<应用 ID> <密钥>", "Save app credentials: <appid> <appsecret>"}, {"重置 QQ 机器人凭据和设置", "Reset QQBot credentials and settings"}, {"选择沙箱或生产环境", "Select sandbox or production"},
}

func localizeMenuRow(lang i18n.Language, input string, item *api.CommandMenuItem) {
	switch {
	case input == "/im":
		switch item.Value {
		case "/im connect":
			item.Label = lang.Text("连接或配置渠道", "Connect or configure")
		case "/im disconnect":
			item.Label = lang.Text("断开渠道", "Disconnect")
		}
	case input == "/im connect" || input == "/im disconnect" || input == "/connect" || input == "/disconnect":
		if name, ok := connectorNames[item.Label]; ok {
			item.Label = lang.Text(name.zh, name.en)
		}
		item.Description = translateMenuText(lang, item.Description, connectorStates)
	case input == "/im connect qqbot sandbox":
		switch item.Value {
		case "/im connect qqbot sandbox on":
			item.Label = lang.Text("沙箱环境", "Sandbox")
		case "/im connect qqbot sandbox off":
			item.Label = lang.Text("生产环境", "Production")
		}
	case strings.HasPrefix(input, "/im connect ") && len(strings.Fields(input)) == 3, strings.HasPrefix(input, "/connect ") && len(strings.Fields(input)) == 2:
		item.Label = translateMenuText(lang, item.Label, actionText)
		item.Description = translateMenuText(lang, item.Description, actionText)
	case input == "/goal":
		item.Label = translateMenuText(lang, item.Label, actionText)
		if item.Value == "/goal set" {
			item.Description = translateMenuText(lang, item.Description, actionText)
		}
	case input == "/skills", input == "/mcp", input == "/a2a":
		item.Tag = translateMenuText(lang, item.Tag, actionText)
		item.Actions = slices.Clone(item.Actions)
		for i := range item.Actions {
			item.Actions[i].Label = translateMenuText(lang, item.Actions[i].Label, actionText)
		}
		if item.Value == "/a2a setup" || item.Value == "/a2a tasks" || item.Value == "/a2a reload" {
			item.Label = translateMenuText(lang, item.Label, actionText)
			if item.Value == "/a2a tasks" {
				item.Description = translateMenuText(lang, item.Description, actionText)
			}
		}
	}
}

func Description(lang i18n.Language, value string) string {
	text := commandDescriptions[value]
	return lang.Text(text.zh, text.en)
}

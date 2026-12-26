// confirm_bar.go — 确认弹窗栏（上下键选择 + Enter 确认）。
package components

import (
	"fmt"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/internal/i18n"
	"nekocode/internal/interaction"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
	"nekocode/tui/styles"
)

type ConfirmBar struct {
	Language                i18n.Language
	req                     *controlruntime.ConfirmRequest
	action                  *actionConfirmation
	sty                     *styles.Styles
	selected                int
	detailPage, detailPages int
	respond                 func(ok bool, remember bool) bool
}

type actionConfirmation struct {
	title       string
	description string
	acceptLabel string
}

func NewConfirmBar(sty *styles.Styles) *ConfirmBar {
	return &ConfirmBar{sty: sty, selected: 0}
}

func (c *ConfirmBar) SetRequest(req *controlruntime.ConfirmRequest, respond func(ok bool, remember bool)) {
	c.SetRequestWithResult(req, func(ok, remember bool) bool {
		if respond != nil {
			respond(ok, remember)
		}
		return true
	})
}

// SetRequestWithResult keeps the selection available if delivery fails.
func (c *ConfirmBar) SetRequestWithResult(req *controlruntime.ConfirmRequest, respond func(ok, remember bool) bool) {
	c.req = req
	c.action = nil
	c.selected = 0
	c.detailPage, c.detailPages = 0, 0
	c.respond = respond
}

// SetDestructive asks for confirmation of a local destructive UI action.
// Unlike permission requests, it deliberately offers only delete and cancel.
// Cancel is selected by default; options use a row when space permits.
func (c *ConfirmBar) SetDestructive(title, description, acceptLabel string, respond func(ok bool)) {
	c.req = nil
	c.detailPage, c.detailPages = 0, 0
	c.action = &actionConfirmation{title: title, description: description, acceptLabel: acceptLabel}
	c.selected = 0 // Default to the safe choice: cancel.
	if respond == nil {
		c.respond = nil
	} else {
		c.respond = func(ok bool, _ bool) bool {
			respond(ok)
			return true
		}
	}
}

func (c *ConfirmBar) Clear() {
	c.req = nil
	c.action = nil
	c.respond = nil
}

func (c *ConfirmBar) Selected() int {
	if c.req == nil && c.action == nil {
		return 0
	}
	return c.selected
}

func (c *ConfirmBar) IsDestructive() bool { return c.action != nil }

func (c *ConfirmBar) Move(delta int) {
	if c.req == nil && c.action == nil {
		return
	}
	n := len(c.options())
	if n == 0 {
		return
	}
	c.selected = (c.selected + delta + n) % n
}

func (c *ConfirmBar) Submit() bool {
	opts := c.options()
	if len(opts) == 0 {
		return false
	}
	if c.selected >= len(opts) {
		c.selected = 0
	}
	option := opts[c.selected]
	return c.Respond(option.Allowed, option.Remember)
}

func (c *ConfirmBar) Respond(ok bool, remember bool) bool {
	if c.respond != nil && !c.respond(ok, remember) {
		return false
	}
	c.Clear()
	return true
}

// CanRemember reports whether every part of this approval can be persisted.
// A once-only command or capability keeps the merged decision once-only.
func (c *ConfirmBar) CanRemember() bool {
	if c.req == nil || c.action != nil {
		return false
	}
	return c.req.Approval.CanRemember()
}

// options builds one canonical decision set. When the request includes
// predicted sandbox capabilities, the same decision atomically covers the
// command and the capabilities shown in the card.
func (c *ConfirmBar) options() []confirmOption {
	if c.action != nil {
		acceptLabel := c.action.acceptLabel
		if acceptLabel == "" {
			acceptLabel = c.Language.Text("确认", "Confirm")
		}
		// Cancel first: the safe default sits at index 0 and the destructive
		// accept action renders last, in the danger palette.
		return []confirmOption{
			{Label: c.Language.Text("取消", "Cancel")},
			{Label: acceptLabel, Danger: true, Allowed: true},
		}
	}
	if c.req == nil {
		return nil
	}
	var opts []confirmOption
	for _, option := range c.req.Approval.DecisionOptions() {
		opts = append(opts, confirmOption{Label: c.decisionLabel(option.Label), Allowed: option.Allowed, Remember: option.Remember})
	}
	return opts
}

type confirmOption struct {
	Label             string
	Danger            bool
	Allowed, Remember bool
}

func confirmMaxLines(termHeight int) int {
	n := termHeight / 3
	if n < 6 {
		n = 6
	}
	return n
}

func (c *ConfirmBar) Height(width, termHeight int) int {
	if c.req == nil && c.action == nil {
		return 0
	}
	return lipgloss.Height(c.View(width, termHeight))
}

func (c *ConfirmBar) View(width, termHeight int) string {
	if c.req == nil && c.action == nil {
		return ""
	}
	// Leave a small gutter on both sides and keep prose readable on wide terminals.
	if width < 3 {
		return ansi.Truncate(c.titleText(), max(0, width), "")
	}
	inset := min(2, (width-3)/2)
	frameW := min(104, width-2*inset)
	padding := ""
	if frameW >= 8 {
		padding = " "
	}
	contentW := frameW - 2 - 2*len(padding)
	indent := strings.Repeat(" ", inset)
	border := lipgloss.RoundedBorder()
	if styles.Horizontal == "-" {
		border = lipgloss.ASCIIBorder()
	}
	frame := c.sty.Subtle
	edge := frame.Render(border.Left)
	row := func(text string) string {
		text = ansi.Truncate(text, contentW, "…")
		return indent + edge + padding + text + strings.Repeat(" ", contentW-lipgloss.Width(text)) + padding + edge
	}
	titleStyle := c.sty.Base.Bold(true)
	if c.action != nil {
		titleStyle = c.sty.Red.Bold(true)
	}
	title := c.titleText()
	var lines []string
	if lipgloss.Width(title)+6 <= frameW {
		prefix := border.TopLeft + border.Top + " "
		ruleW := frameW - lipgloss.Width(prefix) - lipgloss.Width(title) - 2
		lines = append(lines, indent+frame.Render(prefix)+titleStyle.Render(title)+" "+
			frame.Render(strings.Repeat(border.Top, ruleW)+border.TopRight))
	} else {
		lines = append(lines, indent+frame.Render(border.TopLeft+strings.Repeat(border.Top, frameW-2)+border.TopRight))
		for _, line := range wrapText(title, contentW) {
			lines = append(lines, row(titleStyle.Render(line)))
		}
	}
	pageSize := confirmMaxLines(termHeight)
	details := c.descriptionRows(contentW, pageSize)
	c.detailPages = max(1, (len(details)+pageSize-1)/pageSize)
	pageIndex := min(c.detailPage, c.detailPages-1)
	if len(details) > 0 {
		if termHeight >= 30 {
			lines = append(lines, row(""))
		}
		start := pageIndex * pageSize
		page := details[start:min(start+pageSize, len(details))]
		for _, line := range page {
			lines = append(lines, row(line))
		}
		if c.detailPages > 1 {
			for i := len(page); i < pageSize; i++ {
				lines = append(lines, row(""))
			}
		}
	}
	lines = append(lines, row(""))
	opts := c.options()
	var buttons []string
	if c.action != nil {
		for i, opt := range opts {
			buttons = append(buttons, c.optionLine(opt, i == c.selected, true, opt.Label))
		}
	}
	inline := strings.Join(buttons, "  ")
	navigation := "↑↓"
	if inline != "" && lipgloss.Width(inline) <= contentW {
		navigation = "←→"
		lines = append(lines, row(inline))
	} else {
		for i, opt := range opts {
			for j, line := range wrapText(opt.Label, max(1, contentW-2)) {
				lines = append(lines, row(c.optionLine(opt, i == c.selected, j == 0, line)))
			}
		}
	}
	if termHeight >= 30 {
		lines = append(lines, row(""))
	}
	escape := c.Language.Text("拒绝", "deny")
	if c.action != nil {
		escape = c.Language.Text("取消", "cancel")
	}
	actions := [][2]string{
		{navigation, c.Language.Text("选择", "select")},
		{"Enter", c.Language.Text("确认", "confirm")},
		{"Esc", escape},
	}
	if c.detailPages > 1 {
		actions = append(actions, [2]string{"Tab", fmt.Sprintf(c.Language.Text("详情 %d/%d", "details %d/%d"), pageIndex+1, c.detailPages)})
	}
	var hints string
	for _, action := range actions {
		key := c.sty.Muted.Render(action[0])
		hint := key + " " + c.sty.Subtle.Render(action[1])
		if lipgloss.Width(hint) > contentW {
			hint = key
		}
		if hints != "" && lipgloss.Width(hints)+2+lipgloss.Width(hint) > contentW {
			lines = append(lines, row(hints))
			hints = ""
		}
		if hints != "" {
			hints += "  "
		}
		hints += hint
	}
	lines = append(lines, row(hints))
	lines = append(lines, indent+frame.Render(border.BottomLeft+strings.Repeat(border.Bottom, frameW-2)+border.BottomRight))

	if len(lines) > termHeight {
		return c.compactView(width, termHeight, opts)
	}
	c.detailPage = pageIndex
	if len(lines)+2 > termHeight {
		return strings.Join(lines, "\n")
	}
	// This spacing belongs to the card and is included in Height, so history
	// keeps its distance without pushing the input beyond the terminal frame.
	return "\n" + strings.Join(lines, "\n") + "\n"
}

// On short terminals, use the border and margin rows for details. Keep
// every choice and its selection pointer fixed while Tab pages the text.
func (c *ConfirmBar) compactView(width, height int, opts []confirmOption) string {
	title := c.titleText()
	details := c.descriptionRows(width, confirmMaxLines(height))
	if lipgloss.Width(title) > width {
		details = append(wrapText(title, width), details...)
		title = ansi.Truncate(title, width, "…")
	}
	choices := make([]string, 0, len(opts))
	for i, opt := range opts {
		label := opt.Label
		if lipgloss.Width(label) > width-2 {
			// Include the full scope even when a rule label needs many rows.
			details = append(details, wrapText(label, width)...)
			label = ansi.Truncate(label, width-2, "…")
		}
		choices = append(choices, c.optionLine(opt, i == c.selected, true, label))
	}
	// A title, navigation hints and a stable page counter surround the detail window.
	size := max(1, height-len(choices)-3)
	c.detailPages = max(1, (len(details)+size-1)/size)
	c.detailPage = min(c.detailPage, c.detailPages-1)
	start := c.detailPage * size
	titleStyle := c.sty.Base.Bold(true)
	if c.action != nil {
		titleStyle = c.sty.Red.Bold(true)
	}
	lines := []string{titleStyle.Render(title)}
	lines = append(lines, details[start:min(start+size, len(details))]...)
	if c.detailPages > 1 {
		for len(lines) < size+1 {
			lines = append(lines, "")
		}
		counter := fmt.Sprintf("Tab %d/%d", c.detailPage+1, c.detailPages)
		lines = append(lines, c.sty.Muted.Render(ansi.Truncate(counter, width, "…")))
	}
	lines = append(lines, choices...)
	keys := "↑↓  Enter  Esc"
	if width < lipgloss.Width(keys) {
		keys = "↑↓ ↵ Esc"
	}
	lines = append(lines, c.sty.Muted.Render(ansi.Truncate(keys, width, "")))
	return strings.Join(lines, "\n")
}

// NextDetails cycles through the available rows without changing the decision.
func (c *ConfirmBar) NextDetails() {
	if c.detailPages > 1 {
		c.detailPage = (c.detailPage + 1) % c.detailPages
	}
}

func (c *ConfirmBar) descriptionRows(width, maxLines int) []string {
	if !c.isPermissionConfirm() {
		return wrapText(c.formatDesc(), width)
	}
	// Align permission details with the option text after its selection pointer.
	inset := strings.Repeat(" ", min(2, max(0, width-2)))
	metadata := c.permissionRows(width - len(inset))
	for i := range metadata {
		metadata[i] = inset + metadata[i]
	}
	command, _ := c.req.Args["command"].(string)
	if !c.isExecutionApproval() || command == "" {
		return metadata
	}
	budget := max(2, maxLines-len(metadata)-1)
	commandLines := formatCommandLines(formatCommandPreview(command, 600), max(1, width-2), budget)
	if len(commandLines) > budget {
		commandLines = append(commandLines[:budget-1], c.Language.Text("… 命令较长，预览已省略", "… Long command preview truncated"))
	}
	var rows []string
	for i, line := range commandLines {
		if i == 0 {
			rows = append(rows, c.sty.Muted.Render("$ ")+c.sty.Base.Render(line))
		} else if op, rest, ok := cutChainOperator(line); ok {
			rows = append(rows, "  "+c.sty.Yellow.Render(op)+c.sty.Base.Render(rest))
		} else {
			rows = append(rows, c.sty.Base.Render("  "+line))
		}
	}
	if len(metadata) > 0 && len(rows) > 0 {
		rows = append(rows, "")
	}
	return append(rows, metadata...)
}

// Short labels share a column. A long label gets its own row rather than
// squeezing the value into an unreadable column on a narrow terminal.
func (c *ConfirmBar) permissionRows(width int) []string {
	fields := c.permissionFields()
	column := 0
	for _, field := range fields {
		if w := lipgloss.Width(field.label); w <= min(16, width/3) {
			column = max(column, w)
		}
	}
	var rows []string
	for _, field := range fields {
		indent := column + 2
		prefix := c.sty.Muted.Render(field.label)
		if w := lipgloss.Width(field.label); w <= column {
			prefix += strings.Repeat(" ", indent-w)
		} else {
			for _, part := range wrapText(field.label, width) {
				rows = append(rows, c.sty.Muted.Render(part))
			}
			indent = min(2, width-1)
			prefix = strings.Repeat(" ", indent)
		}
		for _, line := range wrapText(field.value, max(1, width-indent)) {
			rows = append(rows, prefix+c.sty.Base.Render(line))
			prefix = strings.Repeat(" ", indent)
		}
	}
	return rows
}

// Reserve the pointer column even on unfocused options and continuation lines.
func (c *ConfirmBar) optionLine(opt confirmOption, focused, first bool, label string) string {
	pointer := "  "
	style := c.sty.Base
	if focused {
		style = c.sty.Primary.Bold(true)
		if first {
			pointer = "▸ "
		}
	}
	if opt.Danger {
		style = c.sty.Red.Bold(focused)
	}
	return style.Render(pointer + label)
}

func (c *ConfirmBar) titleText() string {
	if c.action != nil {
		return c.action.title
	}
	tool := c.req.ToolName
	if c.networkQuestion() {
		return fmt.Sprintf(c.Language.Text("允许 %s 访问网络？", "Allow %s to access the network?"), tool)
	}
	if cmd, _ := c.req.Args["command"].(string); cmd != "" && c.isExecutionApproval() {
		return c.Language.Text("允许执行这条命令？", "Allow this command to run?")
	}
	if tool != "" {
		return fmt.Sprintf(c.Language.Text("允许运行 %s？", "Allow %s to run?"), tool)
	}
	return c.Language.Text("是否允许本次操作？", "Allow this action?")
}

func (c *ConfirmBar) networkQuestion() bool {
	a := c.req.Approval
	cmd, _ := c.req.Args["command"].(string)
	return a != nil && c.req.ToolName != "" && cmd == "" && len(a.Structures) == 0 &&
		len(a.Capabilities) == 1 && a.Capabilities[0] == "net.outbound" &&
		(a.OutboundDomains == nil || len(a.OutboundDomains) > 0)
}

func (c *ConfirmBar) formatDesc() string {
	if c.action != nil {
		return c.action.description
	}
	switch c.req.ToolName {
	case "shell":
		if cmd, ok := c.req.Args["command"].(string); ok && cmd != "" {
			return formatCommandPreview(cmd, 600)
		}
	case "write":
		if p, ok := c.req.Args["path"].(string); ok && p != "" {
			return "write " + p
		}
	case "edit":
		if p, ok := c.req.Args["path"].(string); ok && p != "" {
			return "edit " + p
		}
	}
	if p, ok := c.req.Args["path"].(string); ok && p != "" {
		return c.req.ToolName + " " + p
	}
	return c.req.ToolName
}

func (c *ConfirmBar) isPermissionConfirm() bool {
	return c.req != nil && c.req.Approval != nil
}

func (c *ConfirmBar) isCombinedApproval() bool {
	return c.req != nil && c.req.Approval != nil && c.req.Approval.Combined
}

func (c *ConfirmBar) isExecutionApproval() bool {
	return c.isCombinedApproval() ||
		(c.req != nil && c.req.Approval != nil && len(c.req.Approval.Structures) > 0)
}

type permissionField struct{ label, value string }

func (c *ConfirmBar) permissionFields() []permissionField {
	approval := c.req.Approval
	var fields []permissionField
	add := func(label, value string) { fields = append(fields, permissionField{label, value}) }
	approvalReason := approval.Risk
	if approvalReason == "" {
		approvalReason = approval.Reason
	}
	network := c.networkQuestion()
	if approval.Rule != "" && (!network || approval.Rule != c.req.ToolName+"()") {
		add(c.Language.Text("触发规则", "Rule"), approval.Rule)
	}
	if label := c.permissionReasonLabel(approvalReason); label != "" {
		add(c.Language.Text("原因", "Reason"), label)
	}
	if reason := approval.Reason; reason != "" && reason != approvalReason {
		add(c.Language.Text("原因", "Reason"), c.friendlyPermissionReason(reason))
	}
	if path, ok := c.req.Args["path"].(string); ok && path != "" {
		add(c.Language.Text("路径", "Path"), path)
	}
	reqPath, _ := c.req.Args["requested_path"].(string)
	if reqPath != "" && reqPath != c.req.Args["path"] {
		add(c.Language.Text("请求", "Requested"), reqPath)
	}
	if len(approval.Capabilities) > 0 && !network {
		add(c.Language.Text("权限", "Permissions"), c.friendlyCapabilities(strings.Join(approval.Capabilities, ", ")))
	}
	opts := approval.DecisionOptions()
	onceLabeled := approval.Scope == protocol.ApprovalScopeOnce && len(opts) == 2 && opts[0].Label == "仅本次允许" && opts[0].Scope == "once" && !opts[1].Allowed
	if approval.Scope != "" && !onceLabeled {
		add(c.Language.Text("范围", "Scope"), c.friendlyPermissionScope(string(approval.Scope)))
	}
	if approval.OutboundDomains != nil {
		domains := strings.Join(approval.OutboundDomains, c.Language.Text("、", ", "))
		if domains == "" {
			domains = c.Language.Text("禁止联网", "Network blocked")
		}
		add(c.Language.Text("网络域名", "Network domains"), domains)
	}
	if len(approval.DeniedDomains) > 0 {
		add(c.Language.Text("禁止域名", "Denied domains"), strings.Join(approval.DeniedDomains, c.Language.Text("、", ", ")))
	}
	if len(approval.WritePaths) > 0 {
		add(c.Language.Text("可写路径", "Writable paths"), strings.Join(approval.WritePaths, c.Language.Text("、", ", ")))
	}
	if approval.Workspace != "" {
		label := interaction.WorkspaceApprovalLabel(approval.WorkspaceTarget)
		if c.Language != i18n.Chinese {
			switch approval.WorkspaceTarget {
			case "file":
				label = "This file only"
			case "directory":
				label = "Directory and contents"
			default:
				label = "Workspace"
			}
		}
		add(label, approval.Workspace)
	}
	// Decisions come first: what the user has to decide is the only part that
	// changes the outcome. Reusable grants are grouped behind it as context.
	persistent, session := splitRememberRules(approval.RememberRules)
	if len(persistent) > 0 {
		add(c.Language.Text("待确认", "Pending"), c.formatRuleList(persistent))
	}
	if len(session) > 0 {
		add(c.Language.Text("本会话", "This session"), c.formatRuleList(session)+c.Language.Text("（会话结束后失效）", " (expires with this session)"))
	}
	if len(approval.ApprovedRules) > 0 {
		add(c.Language.Text("通过", "Approved"), c.formatRuleList(approval.ApprovedRules))
	}
	if approval.CanRemember() && (len(persistent) > 0 || len(approval.Capabilities) > 0 || approval.Source == "workspace") && approval.RememberWorkspace != "" {
		add(c.Language.Text("长期授权生效项目", "Project for persistent grants"), approval.RememberWorkspace)
	}
	if approval.CanRemember() && len(approval.Capabilities) > 0 {
		add(c.Language.Text("同时记住", "Also remember"), c.Language.Text("目录与网络范围", "directory and network scopes"))
	}
	return fields
}

// splitRememberRules separates grants that will be written to the project
// permissions file from those only valid for the current session.
func splitRememberRules(rules []protocol.ApprovalRememberRule) (persistent, session []protocol.ApprovalRememberRule) {
	for _, rule := range rules {
		if rule.Session() {
			session = append(session, rule)
			continue
		}
		persistent = append(persistent, rule)
	}
	return persistent, session
}

// maxListedSpecs bounds how many specifiers a summary line spells out. Long
// scripts produce dozens of units, and grouping by tool alone would let one
// tool's list grow without limit: the count is what matters past a few.
const maxListedSpecs = 3

// formatRuleList renders rules compactly: reusable entries of the same tool
// share one pair of parentheses, exact statements collapse to a short summary
// (the full script is already shown as the command preview above), and long
// lists collapse into a count.
func (c *ConfirmBar) formatRuleList(rules []protocol.ApprovalRememberRule) string {
	if len(rules) == 0 {
		return ""
	}
	var parts []string
	grouped := map[string][]string{}
	var order []string
	omitted := 0
	flush := func() {
		for _, tool := range order {
			specs := grouped[tool]
			if len(specs) > maxListedSpecs {
				omitted += len(specs) - maxListedSpecs
				specs = specs[:maxListedSpecs]
			}
			parts = append(parts, tool+"("+strings.Join(specs, ", ")+")")
		}
		grouped = map[string][]string{}
		order = nil
	}
	exact := 0
	for _, rule := range rules {
		if rule.Literal != "" || rule.Specifier == "" {
			flush()
			exact++
			continue
		}
		if _, ok := grouped[rule.Tool]; !ok {
			order = append(order, rule.Tool)
		}
		grouped[rule.Tool] = append(grouped[rule.Tool], rule.Specifier)
	}
	flush()
	if exact == 1 {
		parts = append(parts, c.Language.Text("整段脚本", "full script"))
	} else if exact > 1 {
		parts = append(parts, fmt.Sprintf(c.Language.Text("%d 段脚本", "%d scripts"), exact))
	}
	if len(parts) > maxListedSpecs {
		omitted += len(parts) - maxListedSpecs
		parts = parts[:maxListedSpecs]
	}
	out := strings.Join(parts, c.Language.Text("、", ", "))
	if omitted > 0 {
		// The count names the whole set, matching the "N 条" wording used on
		// the remember button for the same rules.
		out += fmt.Sprintf(c.Language.Text(" 等 %d 项", " (%d items total)"), omitted+shownSpecs(parts))
	}
	return out
}

// shownSpecs counts the specifiers actually spelled out in the rendered parts,
// including the ones folded into a per-tool group.
func shownSpecs(parts []string) int {
	count := 0
	for _, part := range parts {
		if strings.HasSuffix(part, "段脚本") {
			count++
			continue
		}
		count += strings.Count(part, ", ") + 1
	}
	return count
}

func (c *ConfirmBar) friendlyPermissionReason(reason string) string {
	if paths, ok := strings.CutPrefix(reason, "send local images "); ok {
		if i := strings.LastIndex(paths, " to "); i > 0 {
			return fmt.Sprintf(c.Language.Text("将本地图片 %s 发送到 %s", "Send local images %s to %s"), paths[:i], paths[i+4:])
		}
	}
	switch strings.TrimSpace(reason) {
	case "command contains dynamic shell syntax that cannot be safely persisted":
		return c.Language.Text("运行时生成内容，无法记住", "Generated at runtime; cannot be remembered")
	case "dynamic shell execution":
		return c.Language.Text("运行时生成内容", "Generated at runtime")
	case "explicit ask rule requires approval on every call":
		return c.Language.Text("你要求每次确认", "You requested approval for every call")
	case "command requires public network access":
		return c.Language.Text("需要访问公网", "Public network access required")
	case "jev: judged dangerous":
		return c.Language.Text("风险判定不安全", "Risk check flagged this action")
	case "jev: judgment failed":
		return c.Language.Text("风险判定失败", "Risk check failed")
	case "jev: URL judged risky by the risk judge":
		return c.Language.Text("网址风险判定不安全", "Risk check flagged this URL")
	}
	return reason
}

// permissionReasonLabel renders a reason as a short field value. It returns
// an empty string for reasons that carry no information a user can act on.
func (c *ConfirmBar) permissionReasonLabel(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return ""
	}
	return c.friendlyPermissionReason(reason)
}

func (c *ConfirmBar) friendlyCapabilities(caps string) string {
	parts := strings.Split(caps, ",")
	var out []string
	for _, part := range parts {
		cap := strings.TrimSpace(part)
		if cap == "" {
			continue
		}
		switch cap {
		case "net.outbound":
			out = append(out, c.Language.Text("出站网络", "Outbound network"))
		case "fs.write.cache":
			out = append(out, c.Language.Text("写入缓存", "Write cache"))
		case "fs.write.path":
			out = append(out, c.Language.Text("写入外部目录", "Write external directories"))
		case "process.host":
			out = append(out, c.Language.Text("主机执行", "Execute on host"))
		default:
			out = append(out, cap)
		}
	}
	return strings.Join(out, c.Language.Text("、", ", "))
}

func (c *ConfirmBar) friendlyPermissionScope(scope string) string {
	switch strings.TrimSpace(scope) {
	case "once":
		return c.Language.Text("仅本次，不会记住", "This action only")
	case "project":
		return c.Language.Text("当前工作区，可选择记住", "Current workspace; may be remembered")
	case "":
		return ""
	}
	return scope
}

func wrapText(text string, maxW int) []string {
	if maxW <= 0 {
		return []string{text}
	}
	var lines []string
	for text != "" {
		// Measure a single row, without rescanning the entire remaining
		// question or separating the code points of a displayed character.
		cut, cells, space := 0, 0, -1
		for cut < len(text) && text[cut] != '\n' {
			cluster, w := ansi.FirstGraphemeCluster(text[cut:], ansi.GraphemeWidth)
			if cells+w > maxW {
				break
			}
			if cluster == " " {
				space = cut
			}
			cut += len(cluster)
			cells += w
		}
		switch {
		case cut == len(text):
			return append(lines, text)
		case text[cut] == '\n':
			lines = append(lines, text[:cut])
			text = text[cut+1:]
		default:
			if space > 0 {
				cut = space
			} else if cut == 0 {
				// A wide character still occupies a row in a one-cell column.
				cluster, _ := ansi.FirstGraphemeCluster(text, ansi.GraphemeWidth)
				cut = len(cluster)
			}
			lines = append(lines, strings.TrimRight(text[:cut], " "))
			text = strings.TrimPrefix(text[cut:], " ")
		}
	}
	return lines
}

func formatCommandLines(preview string, width, budget int) []string {
	if preview == "" || width <= 0 {
		return nil
	}
	if lipgloss.Width(preview) <= width {
		return []string{preview}
	}
	if strings.Contains(preview, " && ") {
		parts := strings.Split(preview, " && ")
		var structured []string
		for i, part := range parts {
			if i > 0 {
				part = "&& " + part
			}
			structured = append(structured, wrapCommandLine(part, width)...)
		}
		if len(structured) <= budget {
			return structured
		}
	}
	return wrapCommandLine(preview, width)
}

func cutChainOperator(line string) (string, string, bool) {
	for _, op := range []string{"&& ", "|| "} {
		if strings.HasPrefix(line, op) {
			return op, strings.TrimPrefix(line, op), true
		}
	}
	return "", "", false
}

// wrapCommandLine wraps shell commands while avoiding orphan short prefixes
// (such as "$ cd" alone before a long path) by breaking long tokens at '/'.
func wrapCommandLine(text string, maxW int) []string {
	if text == "" || maxW <= 0 {
		return nil
	}
	var lines []string
	remaining := []rune(text)
	for len(remaining) > 0 {
		if lipgloss.Width(string(remaining)) <= maxW {
			lines = append(lines, string(remaining))
			break
		}
		cut, w, lastSpace, lastSlash := 0, 0, -1, -1
		for i, r := range remaining {
			rw := lipgloss.Width(string(r))
			if w+rw > maxW {
				break
			}
			w += rw
			cut = i + 1
			switch r {
			case ' ':
				lastSpace = i
			case '/':
				lastSlash = i + 1
			}
		}
		if lastSpace > 0 && lastSpace < cut && lastSpace > 4 {
			cut = lastSpace
		} else if lastSlash > 0 && lastSlash < cut {
			cut = lastSlash
		} else if lastSpace > 0 && lastSpace < cut {
			cut = lastSpace
		}
		if cut == 0 {
			cut = 1
		}
		lines = append(lines, strings.TrimRight(string(remaining[:cut]), " "))
		remaining = remaining[cut:]
		if len(remaining) > 0 && remaining[0] == ' ' {
			remaining = remaining[1:]
		}
	}
	return lines
}

// Translate only labels generated by the built-in approval UI. A host can
// supply its own decision text and the rule specifier can contain any command.
func (c *ConfirmBar) decisionLabel(label string) string {
	if c.Language == i18n.Chinese {
		return label
	}
	switch label {
	case "仅本次允许":
		return "Allow once"
	case "本次会话允许":
		return "Allow for this session"
	case "拒绝":
		return "Deny"
	case "审批请求缺少选项，拒绝":
		return "Missing approval options; deny"
	}
	base, mixed := strings.CutSuffix(label, "，并在本会话允许精确脚本")
	result := "Always allow"
	if base != "始终允许" {
		rules, ok := strings.CutPrefix(base, "始终允许（记住 ")
		if !ok || !strings.HasSuffix(rules, "）") {
			return label
		}
		rules = strings.TrimSuffix(rules, "）")
		if count, ok := strings.CutSuffix(rules, " 条规则"); ok {
			if _, err := strconv.Atoi(count); err == nil {
				rules = count + " rules"
			}
		}
		result += " (remember " + rules + ")"
	}
	if mixed {
		result += ", and allow exact scripts for this session"
	}
	return result
}

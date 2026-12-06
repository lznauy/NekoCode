package tui

import (
	"fmt"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"mvdan.cc/sh/v3/syntax"
	"nekocode/interaction/tui/styles"
	"nekocode/protocol"
)

type shellProcessReader interface {
	ShellProcesses(session, detail string) []protocol.ShellProcess
	StopShellProcess(session, id string) error
}

const shellPageSize = 50

type shellProcessPage struct {
	offset, total int
	pendingOffset int
	loading       bool
	request       uint64
	full          *protocol.ShellProcess
	loadError     string
	rows          []protocol.ShellProcess
	selected      string
	detail        bool
	log           viewport.Model
	follow        bool
	notice        string
	confirm       *protocol.ShellProcess
	stopping      bool
}

type shellStoppedMsg struct {
	page *shellProcessPage
	err  error
}

func (p *shellProcessPage) index() int {
	for i := range p.rows {
		if p.rows[i].ID == p.selected {
			return i
		}
	}
	return -1
}

func (p *shellProcessPage) current() *protocol.ShellProcess {
	if p.detail && p.full != nil && p.full.ID == p.selected {
		return p.full
	}
	if i := p.index(); i >= 0 {
		return &p.rows[i]
	}
	return nil
}

type shellPageLoaded struct {
	page       *shellProcessPage
	request    uint64
	result     protocol.ShellProcessPage
	lastOnPage bool
	err        error
}

func (m *Model) refreshShellPage() tea.Cmd {
	return m.loadShellPage(m.tasks.shell.offset, false)
}

func (m *Model) loadShellPage(offset int, lastOnPage bool) tea.Cmd {
	s := m.tasks
	p := s.shell
	p.pendingOffset = offset
	p.loadError = ""
	detail := ""
	if p.detail {
		detail = p.selected
	}
	p.request++
	p.loading = true
	reader := m.Runtime.(shellProcessReader)
	session, request := s.sessionID, p.request
	return func() tea.Msg {
		if paged, ok := reader.(interface {
			ShellProcessPage(string, string, int, int) (protocol.ShellProcessPage, error)
		}); ok {
			result, err := paged.ShellProcessPage(session, detail, offset, shellPageSize)
			return shellPageLoaded{p, request, result, lastOnPage, err}
		}
		result := protocol.PageShellProcesses(reader.ShellProcesses(session, detail), detail, offset, shellPageSize)
		return shellPageLoaded{p, request, result, lastOnPage, nil}
	}
}

func (m *Model) applyShellPage(msg shellPageLoaded) {
	p := msg.page
	if m.tasks == nil || m.tasks.shell != p || p.request != msg.request {
		return
	}
	p.loading = false
	if msg.err != nil {
		p.loadError = shellLine(msg.err.Error())
		return
	}
	p.loadError = ""
	result := msg.result
	if p.pendingOffset != p.offset {
		p.selected = ""
	}
	p.rows, p.full, p.offset, p.total = result.Rows, result.Detail, result.Offset, result.Total
	if p.detail && p.full == nil {
		p.notice = m.language.Text("该进程记录已释放", "Process record expired")
		p.detail = false
	}
	if p.current() == nil {
		p.selected = ""
		if len(p.rows) > 0 {
			i := 0
			if msg.lastOnPage {
				i = len(p.rows) - 1
			}
			p.selected = p.rows[i].ID
		}
	}
}

func (m *Model) taskTabHeader(shell bool, subtitle string, w, h int) (header string, bodyHeight int) {
	width, bodyHeight := taskContentSize(w, h)
	tr := m.language.Text
	subtasks, processes := tr("子任务", "Subtasks"), tr("Shell 进程", "Shell processes")
	gap := "    "
	if ansi.StringWidth(subtasks+processes+gap)+4 > width {
		processes, gap = "Shell", "  "
	}
	tab := func(label string, selected bool) string {
		if selected {
			return styles.PrimaryStyle.Bold(true).Render("› " + label)
		}
		return "  " + styles.MutedStyle.Render(label)
	}
	header = tab(subtasks, !shell) + gap + tab(processes, shell)
	hint := tr("Tab 切换", "Tab switch")
	if ansi.StringWidth(header)+3+ansi.StringWidth(hint) > width {
		hint = "Tab"
	}
	if space := width - ansi.StringWidth(header) - ansi.StringWidth(hint); space >= 3 {
		header += strings.Repeat(" ", space) + styles.SubtleStyle.Render(hint)
	}

	// Keep more rows for content when the terminal is short.
	if h >= 20 {
		header = "\n" + header
	}
	if subtitle != "" {
		if h >= 16 {
			header += "\n"
		}
		header += "\n" + styles.MutedStyle.Render(ansi.Truncate(shellLine(subtitle), width, "…"))
	} else if h >= 10 && h < 16 {
		header += "\n"
	}
	// taskContentSize reserves two header rows.
	return header, bodyHeight + 1 - strings.Count(header, "\n")
}

func shellLine(s string) string {
	return strings.Join(strings.Fields(cleanPanelText(ansi.Strip(s))), " ")
}

func (m *Model) shellOwner(actor string) string {
	tr := m.language.Text
	if actor == "" {
		return tr("主 Agent", "Main agent")
	}
	for _, t := range m.tasks.items {
		if t.ID == actor && (t.SessionID == "" || t.SessionID == m.tasks.sessionID) {
			return tr("子任务 ", "Subtask ") + m.taskName(t)
		}
	}
	return tr("子任务 ", "Subtask ") + actor
}

func (m *Model) shellPageView(w, h int) string {
	p := m.tasks.shell
	width, _ := taskContentSize(w, h)
	tr := m.language.Text
	status := ""
	body := styles.MutedStyle.Render(tr("当前会话还没有后台 Shell 记录。旧版命令可按 Alt+T 查看主轮次，或在子任务的执行过程中查看。", "No background shell records. For older commands, use Alt+T or the subtask execution history."))
	footer := tr("Esc 关闭", "Esc close")
	if row := p.confirm; row != nil {
		body = m.shellCommand(*row, width)
		return renderPanelFrame(w, h, tr("停止 Shell 进程？", "Stop shell process?"), shellLine(row.Name), body, tr("y 停止 · Esc 取消", "y stop · Esc cancel"))
	}
	if p.loadError != "" && len(p.rows) == 0 {
		body = ""
	} else if p.loading && len(p.rows) == 0 {
		body = tr("读取中…", "Loading…")
	}
	if p.loadError != "" {
		status = p.loadError
	} else if p.loading && p.pendingOffset != p.offset {
		status = tr("正在翻页…", "Loading page…")
	} else if p.notice != "" {
		status = p.notice
	} else if !p.detail && len(p.rows) > 0 {
		status = fmt.Sprintf(tr("当前会话  ·  %d 个进程", "Current session  ·  Processes: %d"), p.total)
		if p.total > shellPageSize {
			status += fmt.Sprintf("  ·  %d–%d / %d", p.offset+1, p.offset+len(p.rows), p.total)
		}
	}
	header, height := m.taskTabHeader(true, status, w, h)
	if selected := p.current(); selected != nil {
		row := *selected
		if p.detail {
			if p.full == nil && p.loading {
				body = tr("读取中…", "Loading…")
			} else if p.full == nil && p.loadError != "" {
				body = ""
			} else {
				body = m.shellDetailView(row, width, height)
			}
			footer = tr("Esc 返回", "Esc back")
			if row.CallID != "" {
				footer = tr("p 原轮次", "p origin") + " · " + footer
			}
			if !p.log.AtTop() || !p.log.AtBottom() {
				end := tr("End 末尾", "End bottom")
				if row.Status == "running" {
					end = tr("End 跟随", "End follow")
				}
				footer = tr("↑↓ 滚动 · Home 顶部 · ", "↑↓ scroll · Home top · ") + end + " · " + footer
			}
		} else {
			body = m.shellListView(p.rows, p.index(), width, height)
			footer = tr("↑↓ 选择 · Enter 详情 · Esc 关闭", "↑↓ select · Enter details · Esc close")
			if p.total > shellPageSize {
				footer = tr("PgUp/PgDn 翻页 · ", "PgUp/PgDn page · ") + footer
			}
		}
		if row.Status == "running" && !p.stopping {
			footer = "s " + tr("停止", "stop") + " · " + footer
		}
	}
	return renderPanelBody(w, h, height, header, body, fitTaskHints(footer, width))
}

func (m *Model) shellListView(rows []protocol.ShellProcess, selected, width, height int) string {
	tr := m.language.Text
	// Give the command the remaining width. Narrow lists keep state and
	// command visible; every field is also available in the detail view.
	column := func(value string, cells int) string {
		s := ansi.Truncate(value, cells, "…")
		return s + strings.Repeat(" ", cells-ansi.StringWidth(s)+2)
	}
	line := func(state, code, duration, owner, command string) string {
		s := column(state, 10)
		if width >= 44 {
			s += column(code, 6) + column(duration, 8)
		}
		if width >= 66 {
			s += column(owner, min(24, width/5))
		}
		return s + command
	}
	lines := make([]string, 0, height)
	if height > 1 {
		head := line(tr("状态", "Status"), tr("退出码", "Exit"), tr("耗时", "Elapsed"), tr("启动者", "Owner"), tr("命令", "Command"))
		lines = append(lines, styles.MutedStyle.Render(ansi.Truncate("  "+head, width, "…")))
	}
	visible := height - len(lines)
	start := max(0, selected-visible+1)
	for i := start; i < min(start+visible, len(rows)); i++ {
		row := rows[i]
		state := m.processStatus(row)
		code := "—"
		if row.Status == "done" || row.Status == "failed" {
			code = strconv.Itoa(row.ExitCode)
		}
		cursor := "  "
		if i == selected {
			cursor = "› "
		}
		owner := ""
		if width >= 66 {
			owner = shellLine(m.shellOwner(row.Actor))
		}
		text := line(state, code, shellLine(row.Duration), owner, shellLine(row.Command))
		lines = append(lines, renderTaskRow(cursor+text, state, row.Status, width, i == selected))
	}
	return strings.Join(lines, "\n")
}

func (m *Model) shellCommand(row protocol.ShellProcess, width int) string {
	command := cleanPanelText(ansi.Strip(row.Command))
	content := ansi.Hardwrap(command, max(1, width-2), true)
	return styles.DefaultStyles().Blue.Bold(true).Render(m.language.Text("命令", "Command")) + "\n" + styles.MutedStyle.Render("$ ") + strings.ReplaceAll(content, "\n", "\n  ")
}

// Break only between top-level shell statements. Keep the user's quoting,
// escapes and operators verbatim, including semicolons inside arguments.
func shellStatementLines(command string) string {
	if strings.Contains(command, "\n") || !strings.Contains(command, ";") {
		return command
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil || len(file.Stmts) < 2 {
		return command
	}
	var lines strings.Builder
	start := 0
	for _, stmt := range file.Stmts[1:] {
		next := int(stmt.Pos().Offset())
		lines.WriteString(strings.TrimRight(command[start:next], " \t"))
		lines.WriteByte('\n')
		start = next
	}
	lines.WriteString(command[start:])
	return lines.String()
}

func (m *Model) shellDetailView(row protocol.ShellProcess, width, height int) string {
	tr := m.language.Text
	sty := styles.DefaultStyles()
	state := sty.Base.Foreground(taskStatusColor(row.Status)).Bold(true).Render(m.processStatus(row))
	name := shellLine(row.Name)
	if name == "" {
		name = tr("Shell 进程", "Shell process")
	}
	title := sty.Base.Bold(true).Render(name) + "   " + state + "   " + sty.Muted.Render(shellLine(row.Duration))
	field := func(label, value string) string { return sty.Muted.Render(label) + " " + value }
	fields := []string{field(tr("启动者", "Owner"), shellLine(m.shellOwner(row.Actor)))}
	if !row.StartedAt.IsZero() {
		fields = append(fields, field(tr("开始时间", "Started"), row.StartedAt.Local().Format("2006-01-02 15:04:05")))
	}
	if row.Status == "done" || row.Status == "failed" {
		fields = append(fields, field(tr("退出码", "Exit code"), strconv.Itoa(row.ExitCode)))
	}
	meta := fields[0]
	lineWidth := ansi.StringWidth(meta)
	for _, f := range fields[1:] {
		fieldWidth := ansi.StringWidth(f)
		if lineWidth+3+fieldWidth > width {
			meta += "\n" + f
			lineWidth = fieldWidth
		} else {
			meta += "   " + f
			lineWidth += 3 + fieldWidth
		}
	}
	gap := "\n\n"
	if height < 12 {
		gap = "\n"
	}
	command := shellStatementLines(cleanPanelText(ansi.Strip(row.Command)))
	command = ansi.Hardwrap(command, max(1, width-2), true)
	intro := ansi.Wrap(title+"\n"+meta, width, "") + gap + sty.Blue.Bold(true).Render(tr("命令", "Command")) +
		"\n  " + strings.ReplaceAll(command, "\n", "\n  ") + gap + sty.Blue.Bold(true).Render(tr("日志", "Output"))
	log := strings.TrimSuffix(cleanPanelText(ansi.Strip(row.LogTail)), "\n")
	if row.LogTail == "" && row.Status == "unknown" {
		log = sty.Muted.Render(tr("未收到最终输出", "Final output unavailable"))
	} else if row.LogTail == "" {
		log = sty.Muted.Render(tr("暂无输出", "No output yet"))
	}
	if row.LogClipped {
		log = sty.Muted.Render(tr("… 较早输出已省略", "… Earlier output omitted")) + "\n" + log
	}

	if row.OutputPath != "" {
		log += "\n" + sty.Muted.Render(tr("输出文件 ", "Output file ")+cleanPanelText(row.OutputPath))
	}
	log = "  " + strings.ReplaceAll(ansi.Hardwrap(log, max(1, width-2), true), "\n", "\n  ")

	// Pin the command above live output if enough space remains to read it.
	// An oversized command or short terminal shares one scrollable viewport.
	p := m.tasks.shell
	pinned := ""
	introHeight := strings.Count(intro, "\n") + 1
	if height-introHeight >= 3 {
		pinned = intro + "\n"
		height -= introHeight
	} else {
		log = intro + "\n" + log
	}
	p.log.SetWidth(width)
	p.log.SetHeight(height)
	p.log.SetContent(log)
	if p.follow {
		p.log.GotoBottom()
	}
	return pinned + p.log.View()
}

func (m *Model) processStatus(p protocol.ShellProcess) string {
	tr := m.language.Text
	switch p.Status {
	case "done":
		return tr("成功", "Succeeded")
	case "failed":
		return tr("失败", "Failed")
	case "running":
		return tr("运行中", "Running")
	case "unknown":
		return tr("状态未知", "Unknown")
	case "killed":
		return tr("已终止", "Terminated")
	case "timeout":
		return tr("已超时", "Timed out")
	}
	return shellLine(p.Status)
}

func (m *Model) shellPageKey(msg tea.KeyPressMsg) tea.Cmd {
	s := m.tasks
	p := s.shell
	key := msg.String()
	if row := p.confirm; row != nil {
		switch key {
		case "esc", "n", "N":
			p.confirm = nil
		case "y", "Y":
			p.confirm = nil
			p.stopping = true
			p.notice = m.language.Text("正在停止…", "Stopping…")
			session := s.sessionID
			rt := m.Runtime.(shellProcessReader)
			return func() tea.Msg { return shellStoppedMsg{p, rt.StopShellProcess(session, row.ID)} }
		}
		return nil
	}
	if key == "esc" {
		if p.detail {
			p.detail = false
			p.full = nil
			p.notice = ""
			return m.refreshShellPage()
		} else {
			m.closeTasks()
		}
		return nil
	}
	turning := p.loading && p.pendingOffset != p.offset
	if turning && key != "pgup" && key != "pgdown" && key != "home" && key != "end" {
		return nil
	}
	selected := p.current()
	if selected == nil {
		return nil
	}
	i := p.index()
	row := *selected
	if key == "s" && row.Status == "running" && !p.stopping {
		p.confirm = &row
		return nil
	}
	p.notice = ""
	if p.detail {
		switch key {
		case "p":
			if row.CallID != "" {
				return m.openShellOrigin(row)
			}
		case "end":
			p.follow = true
			p.log.GotoBottom()
		case "home":
			p.follow = false
			p.log.GotoTop()
		default:
			p.log, _ = p.log.Update(msg)
			p.follow = p.log.AtBottom()
		}
		return nil
	}
	lastOffset := max(0, p.total-1) / shellPageSize * shellPageSize
	offset := p.offset
	if turning {
		offset = p.pendingOffset
	}
	base := offset
	switch key {
	case "enter", "right":
		p.detail = true
		p.follow = row.Status == "running"
		p.log = viewport.New()
		p.log.SoftWrap = true
		return m.refreshShellPage()
	case "down":
		if i == len(p.rows)-1 {
			offset += shellPageSize
		} else {
			p.selected = p.rows[i+1].ID
		}
	case "up":
		if i == 0 {
			offset -= shellPageSize
		} else {
			p.selected = p.rows[i-1].ID
		}
	case "pgup":
		offset -= shellPageSize
	case "pgdown":
		offset += shellPageSize
	case "home":
		offset = 0
		if p.offset == 0 {
			p.selected = p.rows[0].ID
		}
	case "end":
		offset = lastOffset
		if p.offset == lastOffset {
			p.selected = p.rows[len(p.rows)-1].ID
		}
	}
	offset = min(lastOffset, max(0, offset))
	if turning && offset == p.offset {
		p.request++
		p.loading = false
		return nil
	}
	if offset != base || (turning && (key == "end" || key == "home")) {
		return m.loadShellPage(offset, key == "end" || key == "up" || key == "pgup")
	}
	return nil
}

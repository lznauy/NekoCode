package components

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/internal/i18n"
	"nekocode/tui/components/block"
	"nekocode/tui/components/message"
	"nekocode/tui/styles"
)

type ProcessRow struct {
	Number                       int
	Name, Args, Status, Duration string
	Header, Selected, Failed     bool
	Parallel                     bool
}

// Keep the state on the first line even when a narrow terminal wraps the summary below it.
func rowHeight(width int) int {
	if width < 54 {
		return 2
	}
	return 1
}

// Reserve the column headings only when there is room for at least one complete call.
func listHeight(width, height int) int {
	if rowHeight(width) == 1 && height >= 3 {
		return height - 1
	}
	return height
}

func ListBody(body string, width, height int, language i18n.Language) string {
	if listHeight(width, height) == height {
		return body
	}
	header := ProcessRow{Header: true, Name: language.Text("工具", "Tool"), Args: language.Text("摘要", "Summary"), Status: language.Text("状态", "Status")}
	return header.Render(width) + "\n" + body
}

func VisibleRows(width, height int) int {
	return max(1, listHeight(width, height)/rowHeight(width))
}

func MoveSelection(key string, cursor, count, rows int) int {
	switch key {
	case "up":
		cursor--
	case "down":
		cursor++
	case "pgup":
		cursor -= rows
	case "pgdown":
		cursor += rows
	case "home":
		cursor = 0
	case "end":
		cursor = count - 1
	}
	return max(0, min(count-1, cursor))
}

func (r ProcessRow) Render(width int) string {
	width = max(1, width)
	marker := "  "
	base := styles.BaseStyle
	muted := styles.MutedStyle
	accent := styles.MutedStyle
	if r.Selected {
		marker = "› "
		bg := lipgloss.Color("#303a3a")
		base = base.Foreground(lipgloss.Color("#e0e0e0")).Background(bg)
		muted = muted.Background(bg)
		accent = styles.PrimaryStyle.Bold(true).Background(bg)
	}
	stateStyle := muted
	if r.Failed {
		stateStyle = stateStyle.Foreground(lipgloss.Color(styles.Red))
	}
	var ordinal string
	switch {
	case r.Header:
		ordinal, base = "#", muted
	case r.Number > 0:
		ordinal = strconv.Itoa(r.Number)
	default:
		ordinal = "·"
	}
	number := lipgloss.PlaceHorizontal(4, lipgloss.Right, ordinal)
	sep := accent.Render(" ")
	if r.Parallel && !r.Header {
		sep = muted.Render("│")
	}
	prefix := accent.Render(marker+number) + sep
	room := max(0, width-ansi.StringWidth(prefix))
	stateWidth := min(9, room/2)
	nameRoom := max(0, room-stateWidth-1)
	name := strings.Join(strings.Fields(r.Name), " ")
	summary := strings.Join(strings.Fields(r.Args), " ")
	if r.Duration != "" {
		summary = strings.TrimSpace(r.Duration + "  " + summary)
	}
	cell := func(value string, size int) string {
		if size <= 0 {
			return ""
		}
		value = ansi.Truncate(value, size, "…")
		return value + strings.Repeat(" ", size-ansi.StringWidth(value))
	}
	status := ansi.Truncate(r.Status, stateWidth, "…")
	tail := muted.Render(strings.Repeat(" ", max(0, stateWidth-ansi.StringWidth(status)))) + stateStyle.Render(status)
	if rowHeight(width) == 2 {
		line := prefix + base.Render(cell(name, nameRoom)+" ") + tail
		indent := min(width, ansi.StringWidth(prefix))
		return ansi.Truncate(line, width, "") + "\n" + muted.Render(strings.Repeat(" ", indent)+cell(summary, width-indent))
	}
	nameWidth := min(24, width/4)
	return prefix + base.Render(cell(name, nameWidth)) + muted.Render("  "+cell(summary, nameRoom-nameWidth-2)+" ") + tail
}

type ToolInspector struct {
	Name, ID, Args, Content string
	Reasoning               string
	ReasoningBeforeOutput   bool
	Failed, ShowArgs        bool
	Language                i18n.Language
}

func ToolInspectorList(spec ToolInspector) *List {
	sty := styles.DefaultStyles()
	var items []Item
	reasoning := strings.TrimSpace(CleanText(spec.Reasoning))
	appendReasoning := func() {
		if reasoning == "" {
			return
		}
		item := message.NewReasoningMessageItem(&sty, reasoning)
		item.SetLanguage(spec.Language)
		items = append(items, item)
	}
	if spec.ShowArgs {
		formatted := spec.Args
		var pretty bytes.Buffer
		if json.Indent(&pretty, []byte(spec.Args), "", "  ") == nil {
			formatted = pretty.String()
		}
		parameters := message.NewAssistantMessageItem(&sty, "")
		parameters.SetBlocks([]block.ContentBlock{{Type: block.BlockTool, ToolName: spec.Language.Text("参数", "Arguments"), Content: formatted, Done: true, FullOutput: true}})
		items = append(items, parameters)
		if spec.ReasoningBeforeOutput {
			appendReasoning()
		}
	}
	tool := message.NewAssistantMessageItem(&sty, "")
	toolBlock := block.NewTool(spec.Name, spec.ID, spec.Args)
	toolBlock.Content, toolBlock.Done, toolBlock.IsError, toolBlock.FullOutput = spec.Content, true, spec.Failed, true
	tool.SetBlocks([]block.ContentBlock{toolBlock})
	items = append(items, tool)
	if !spec.ReasoningBeforeOutput {
		appendReasoning()
	}
	list := NewList(items...)
	list.SetGap(1)
	return list
}

func ScrollList(list *List, key string) {
	switch key {
	case "up":
		list.ScrollBy(-1)
	case "down":
		list.ScrollBy(1)
	case "pgup":
		list.ScrollBy(-max(1, list.Height()))
	case "pgdown":
		list.ScrollBy(max(1, list.Height()))
	case "home":
		list.ScrollToTop()
	case "end":
		list.ScrollToBottom()
	}
}

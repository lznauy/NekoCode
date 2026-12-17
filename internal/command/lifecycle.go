package command

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/mode"
	"nekocode/internal/config"
	"nekocode/internal/i18n"
	"nekocode/internal/slash"
	"nekocode/internal/text"
	"nekocode/protocol"
	"nekocode/tools"
	"nekocode/tools/core"
	"nekocode/tools/permission"
)

// Deps bundles services needed by registration and lifecycle operations.
type Deps struct {
	CtxMgr             *ctxmgr.Manager
	GetInteractionMode func() mode.ID
	InteractionModes   func() []mode.Definition
	SetInteractionMode func(mode.ID) error
	PermissionOptions  func() (current permission.Mode, autoAvailable bool)
	SetPermissionMode  func(permission.Mode) bool
	ToolDescriptors    func() []core.Descriptor
	ToolRegistry       *tools.Registry
	CurrentModel       func() config.ModelConfig
	SelectableModels   func() ([]config.ModelConfig, string)
	SwitchModel        func(string) error
	SetReasoningEffort func(string) error
	ResetConversation  func() error
	Rewind             func(ctx context.Context, turn string) (string, error)
}

// registerAll wires built-in and dynamic slash commands.
func registerAll(p *Parser, deps Deps) {
	registerIndex(p, deps)
	registerConversation(p, deps)
	registerModel(p, deps)
	registerEffort(p, deps)
	registerPermission(p, deps)

	modes := deps.InteractionModes
	if modes == nil {
		modes = mode.Definitions
	}
	p.RegisterAction("mode", "Select the session work mode", func(ctx context.Context, argText string) (protocol.CommandResult, error) {
		if deps.SetInteractionMode == nil {
			return Handled("Interaction modes are unavailable.")
		}
		id, extra := slash.CutWord(argText)
		if id == "" || extra != "" {
			options := modes()
			ids := make([]string, 0, len(options))
			for _, d := range options {
				ids = append(ids, string(d.ID))
			}
			return Handled("Usage: /mode <" + strings.Join(ids, "|") + ">")
		}
		if err := deps.SetInteractionMode(mode.ID(id)); err != nil {
			return commandFailure("Mode unchanged: ", err)
		}
		return Handled(settingFeedback(ctx, "Mode: "+id))
	})
	p.RegisterMenu("mode", func(_ context.Context, argText string) (protocol.CommandMenu, bool) {
		if argText != "" || deps.SetInteractionMode == nil {
			return protocol.CommandMenu{}, false
		}
		current := mode.Standard
		if deps.GetInteractionMode != nil {
			current = deps.GetInteractionMode()
		}
		items := []protocol.CommandMenuItem{}
		for _, d := range modes() {
			items = append(items, protocol.CommandMenuItem{Key: string(d.ID), Value: "/mode " + string(d.ID), Label: d.Label, Description: d.Description, Current: current == d.ID, Submit: true})
		}
		return protocol.CommandMenu{Title: "Work mode", Items: items}, true
	})
	// /plan remains a one-shot read-only exploration command.
	p.RegisterAction("plan", "Plan before making changes", func(_ context.Context, argText string) (protocol.CommandResult, error) {
		if argText == "" {
			return Handled("Usage: /plan <task>")
		}
		return protocol.CommandResult{Action: protocol.CommandContinue}, nil
	})
}

func registerConversation(p *Parser, deps Deps) {
	p.RegisterLocalInfo("help", "Show available commands", func(_ context.Context, _ string) string {
		return formatCommandHelp(p.RootMenu(SlashPrefix), p.RootMenu(DollarPrefix))
	})

	p.RegisterLocalInfo("todos", "View all steps in the active checklist", func(ctx context.Context, argText string) string {
		tr := i18n.FromContext(ctx, i18n.English).Text
		if argText != "" {
			return tr("用法：/todos", "Usage: /todos")
		}
		if deps.CtxMgr == nil {
			return tr("当前无法读取待办。", "Checklist unavailable.")
		}
		items := deps.CtxMgr.Todos()
		if len(items) == 0 {
			return tr("当前计划暂无待办。", "No items in the active checklist.")
		}
		var out strings.Builder
		fmt.Fprintf(&out, tr("已完成 %d/%d", "Completed %d/%d"), protocol.CountCompleted(items), len(items))
		for i, item := range items {
			fmt.Fprintf(&out, "\n%s %d. %s", item.StatusIcon(), item.StepNumber(i), strings.ReplaceAll(item.Content, "\n", "\n    "))
			if item.Reason != "" {
				fmt.Fprintf(&out, "\n    %s", strings.ReplaceAll(item.Reason, "\n", "\n    "))
			}
			if item.Result != "" {
				fmt.Fprintf(&out, "\n    %s", strings.ReplaceAll(item.Result, "\n", "\n    "))
			}
		}
		return out.String()
	})

	p.RegisterLocalInfo("context", "Show context usage", func(_ context.Context, _ string) string {
		if deps.ToolDescriptors != nil {
			return ContextReport(deps.CtxMgr, deps.ToolDescriptors())
		}
		if deps.ToolRegistry != nil {
			return ContextReport(deps.CtxMgr, deps.ToolRegistry.Descriptors())
		}
		return ContextReport(deps.CtxMgr, nil)
	})

	p.RegisterInfo("compact", "Compact context now", func(ctx context.Context, _ string) string {
		result, err := ForceCompact(ctx, deps.CtxMgr, true)
		if err != nil {
			return "Compaction failed: " + err.Error()
		}
		return result
	})

	p.RegisterInfo("new", "Start a new conversation", func(ctx context.Context, _ string) string {
		if deps.ResetConversation == nil {
			return "Conversation reset is unavailable."
		}
		if err := deps.ResetConversation(); err != nil {
			return "Failed to start new conversation: " + err.Error()
		}
		return settingFeedback(ctx, "New session started.")
	})

	p.RegisterAction("rewind", "Restore files to a user message", func(ctx context.Context, argText string) (protocol.CommandResult, error) {
		if deps.Rewind == nil {
			return Handled("Checkpoint rewind is unavailable.")
		}
		turn, extra := slash.CutWord(argText)
		if extra != "" {
			return Handled("Usage: /rewind [checkpoint]")
		}
		result, err := deps.Rewind(ctx, turn)
		if err != nil {
			return commandFailure("Rewind failed: ", err)
		}
		return Handled(result)
	})
}

// Usage errors can be displayed as text. Storage failures must reach the
// host even when the command already changed files or committed a snapshot.
func commandFailure(prefix string, err error) (protocol.CommandResult, error) {
	if protocol.EvidenceIncomplete(err) {
		return protocol.CommandResult{}, err
	}
	return Handled(prefix + err.Error())
}

func formatCommandHelp(menus ...protocol.CommandMenu) string {
	var b strings.Builder
	for _, menu := range menus {
		if len(menu.Items) == 0 {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(menu.Title)
		b.WriteString(":\n")
		for _, item := range menu.Items {
			fmt.Fprintf(&b, "  %-14s", item.Label)
			if item.Description != "" {
				b.WriteString(item.Description)
			}
			b.WriteByte('\n')
		}
	}
	return strings.TrimSpace(b.String())
}

// ForceCompact compacts context now. When force is true, it bypasses the
// automatic token-budget threshold used by normal lifecycle calls.
func ForceCompact(ctx context.Context, ctxMgr *ctxmgr.Manager, force bool) (string, error) {
	before := ctxMgr.Status()
	if before.Messages <= 2 {
		return "Conversation too short, nothing to compact.", nil
	}
	var compacted bool
	var err error
	if force {
		compacted, err = ctxMgr.Summarize(ctx)
	} else {
		compacted, err = ctxMgr.AutoCompactIfNeeded(ctx)
	}
	if err != nil {
		return "", err
	}
	if !compacted {
		if force {
			return fmt.Sprintf("Unable to compact: no history could be safely summarized (%d messages, ~%d tokens). Check that a compaction model is configured; if the context is full, start a new session.", before.Messages, before.Tokens), nil
		}
		return fmt.Sprintf("Not needed: %d messages, ~%d tokens", before.Messages, before.Tokens), nil
	}
	after := ctxMgr.Status()
	action := "Compacted"
	if before.HasArchive {
		action = "Summary updated"
	}
	return fmt.Sprintf("%s: %d messages, ~%d → ~%d tokens", action, before.Messages, before.Tokens, after.Tokens), nil
}

// ContextReport returns a detailed context window breakdown.
func ContextReport(ctxMgr *ctxmgr.Manager, toolDescs []core.Descriptor) string {
	r := ctxMgr.Report()
	r.ToolDefCount = len(toolDescs)
	r.ToolDefTokens = EstimateToolDefTokens(toolDescs)
	return formatContextReport(r)
}

type barSegment struct {
	size int
	kind string
}

var barChars = map[string]string{
	"sys": "⛁", "tools": "⛁", "todo": "⛀", "skills": "⛀", "msgs": "⛁", "free": "⛶",
	"cache": "⛂", "sub": "⛃",
}

func formatContextReport(r ctxmgr.ContextReport) string {
	used := r.SystemPrompt + r.ToolDefTokens + r.TodoText + r.SkillList + r.Memory + r.Archive + r.Messages
	free := max(r.Budget-used, 0)
	pct := func(n int) string {
		if r.Budget == 0 {
			return "—"
		}
		value := float64(n) / float64(r.Budget) * 100
		if n > 0 && value < 1 {
			return "<1%"
		}
		return fmt.Sprintf("%.0f%%", value)
	}
	item := func(ch, label string, n int) string {
		return fmt.Sprintf("  %s %-10s %8s %6s", barChars[ch], label, text.FormatTokens(n), pct(n))
	}

	bar := buildBar(r.Budget, []barSegment{
		{size: r.SystemPrompt, kind: "sys"},
		{size: r.ToolDefTokens + r.TodoText, kind: "tools"},
		{size: r.SkillList, kind: "skills"},
		{size: r.Memory + r.Archive + r.Messages, kind: "msgs"},
		{size: free, kind: "free"},
	}, 24)
	// Memory and the compaction archive contribute to Used and to the bar's
	// msgs segment; list them so the rows add up to Used. Rows with nothing to
	// report are omitted, keeping the common case (no memory, no archive) as
	// short as before.
	rows := []string{
		item("sys", "System", r.SystemPrompt),
		// Todo tokens ride with the tool segment in the bar, so the row mirrors
		// its segment and the rows keep adding up to Used.
		item("tools", "Tools", r.ToolDefTokens+r.TodoText),
		item("msgs", "Messages", r.Messages),
		item("skills", "Skills", r.SkillList),
	}
	if r.Memory > 0 {
		rows = append(rows, item("msgs", "Memory", r.Memory))
	}
	if r.Archive > 0 {
		rows = append(rows, item("msgs", "Archive", r.Archive))
	}
	archive := "none (no compaction yet)"
	if r.HasArchive {
		archive = fmt.Sprintf("~%s tokens", text.FormatTokens(r.Archive))
		if r.CompactCount > 0 {
			archive += fmt.Sprintf(" · compacted %d×", r.CompactCount)
		}
	}
	messageCount := r.UserMessages + r.AssistantMsgs + r.ToolResults
	out := fmt.Sprintf("Context Window\n  %s\n  Used %s / %s (%s) · Free %s (%s)\n\nBreakdown\n%s\n\nConversation\n  Tools      %s\n  Messages   %s · %s user · %s assistant · %s tool results\n  Archive    %s",
		bar,
		text.FormatTokens(used), text.FormatTokens(r.Budget), pct(used), text.FormatTokens(free), pct(free),
		strings.Join(rows, "\n"),
		formatCount(r.ToolDefCount), formatCount(messageCount), formatCount(r.UserMessages),
		formatCount(r.AssistantMsgs), formatCount(r.ToolResults), archive,
	)
	hasCacheUsage := r.CacheHitTokens > 0 || r.CacheMissTokens > 0
	hasTurnCache := r.PrefixTurn.Requests > 0
	hasSavedTurn := !hasTurnCache && !r.SavedTurn.IsZero()
	if hasCacheUsage || hasTurnCache || hasSavedTurn {
		out += "\n\nCache"
	}
	if hasCacheUsage {
		out += fmt.Sprintf("\n  %s %-12s %3.0f%% hit · Hit %s · Miss %s",
			barChars["cache"],
			"Session", r.CacheHitRatio*100,
			text.FormatTokens(r.CacheHitTokens), text.FormatTokens(r.CacheMissTokens))
	}
	// Until this process runs a turn of its own, report the turn recorded in the
	// session file: it is still "the last turn", so the label stays the same.
	switch {
	case hasTurnCache:
		out += formatTurnCache(r.PrefixTurn)
	case hasSavedTurn:
		out += formatTurnCache(r.SavedTurn)
	}
	if r.SubCount > 0 {
		subRatio := ""
		if total := r.SubCacheHit + r.SubCacheMiss; total > 0 {
			subRatio = fmt.Sprintf(" · hit %.0f%%", float64(r.SubCacheHit)/float64(total)*100)
		}
		out += fmt.Sprintf("\n\nSubagents\n  %s %s runs · %s tokens · Hit %s · Miss %s%s",
			barChars["sub"], formatCount(r.SubCount),
			text.FormatTokens(r.SubTokens), text.FormatTokens(r.SubCacheHit),
			text.FormatTokens(r.SubCacheMiss), subRatio)
	}
	return out
}

func cacheHitRatio(call ctxmgr.PrefixCallStats) float64 {
	total := call.HitTokens + call.MissTokens
	if total == 0 {
		return 0
	}
	return float64(call.HitTokens) / float64(total)
}

func formatCount(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// formatTurnCache renders one conversation's cache diagnostics: the summary
// line, then the two requests worth looking at — the lowest hit rate first,
// and the biggest single miss last, because that line carries the explanation.
// Each line keeps its own gate so a partially populated turn renders only what
// it has.
func formatTurnCache(turn ctxmgr.PrefixTurnStats) string {
	var out strings.Builder
	if turn.Requests > 0 {
		// Requests counts every observed request, while hit/miss only
		// accumulates when the provider reports cache detail. Showing an
		// unknown as "0% hit · Hit 0 · Miss 0" would misreport it as a miss.
		if turn.HitTokens == 0 && turn.MissTokens == 0 {
			fmt.Fprintf(&out, "\n  %s %-12s %s calls · cache usage not reported",
				barChars["cache"], "Last turn", formatCount(turn.Requests))
		} else {
			ratio := float64(turn.HitTokens) / float64(turn.HitTokens+turn.MissTokens) * 100
			fmt.Fprintf(&out, "\n  %s %-12s %3.0f%% hit · %s calls · Hit %s · Miss %s",
				barChars["cache"], "Last turn", ratio, formatCount(turn.Requests),
				text.FormatTokens(turn.HitTokens), text.FormatTokens(turn.MissTokens))
		}
	}
	if call := turn.LowestHit; call.Request > 0 {
		fmt.Fprintf(&out, "\n  %s %-12s %.0f%% hit · Hit %s · Miss %s",
			barChars["sub"], "Lowest hit", cacheHitRatio(call)*100,
			text.FormatTokens(call.HitTokens), text.FormatTokens(call.MissTokens))
	}
	if call := turn.PeakMiss; call.MissTokens > 0 {
		fmt.Fprintf(&out, "\n  %s %-12s %s · %s",
			barChars["sub"], "Biggest miss", text.FormatTokens(call.MissTokens),
			formatPrefixMissParts(call.Parts))
	}
	return out.String()
}

// formatPrefixMissParts explains what changed on the request that missed the
// most cached tokens, in terms a reader can act on.
func formatPrefixMissParts(parts []string) string {
	labels := make([]string, 0, len(parts))
	for _, part := range parts {
		switch part {
		case "cold-start":
			labels = append(labels, "first request, no baseline yet")
		case "tail/provider":
			labels = append(labels, "prefix unchanged (new tail or provider cache)")
		case "system":
			labels = append(labels, "system prompt or skills changed")
		case "tools":
			labels = append(labels, "tool definitions changed")
		case "history":
			labels = append(labels, "history rewritten")
		case "compaction":
			labels = append(labels, "context compacted")
		default:
			labels = append(labels, part)
		}
	}
	return strings.Join(labels, "; ")
}

func buildBar(total int, segments []barSegment, width int) string {
	if total <= 0 || width <= 0 {
		return ""
	}
	allocated := make([]int, len(segments))
	positive := make([]int, 0, len(segments))
	sum := 0
	for i, segment := range segments {
		if segment.size > 0 {
			positive = append(positive, i)
			sum += segment.size
		}
	}
	if len(positive) == 0 {
		return ""
	}
	if len(positive) >= width {
		for _, i := range positive[:width] {
			allocated[i] = 1
		}
	} else {
		remaining := width - len(positive)
		largest := positive[0]
		for _, i := range positive {
			allocated[i] = 1 + segments[i].size*remaining/sum
			if segments[i].size > segments[largest].size {
				largest = i
			}
		}
		used := 0
		for _, n := range allocated {
			used += n
		}
		allocated[largest] += width - used
	}
	var cells []string
	for i, segment := range segments {
		char := barChars[segment.kind]
		if char == "" {
			char = " "
		}
		for range allocated[i] {
			cells = append(cells, char)
		}
	}
	return "[ " + strings.Join(cells, " ") + " ]"
}

// clearSkillContext removes skill messages from the previous turn.
func EstimateToolDefTokens(descs []core.Descriptor) int {
	n := 0
	for _, d := range descs {
		n += len(d.Name) + len(d.Description) + 80
		for _, p := range d.Parameters {
			n += len(p.Name) + len(p.Description) + len(p.Type) + 20
		}
	}
	return n / 4
}

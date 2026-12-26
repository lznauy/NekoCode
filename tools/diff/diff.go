// Package diff provides unified diff computation and rendering for the tool
// system. It is used both by the standalone "diff" tool (for arbitrary
// before/after comparison) and by the "edit" tool (for preview rendering).
package diff

import (
	"fmt"
	"strings"

	"nekocode/internal/secrets"
)

const (
	DefaultContext    = 3
	NoChanges         = "(no changes)"
	NoNewlineMarker   = `\ No newline at end of file`
	maxExactDiffCells = 1_000_000
)

// LineKind classifies a line in a unified diff.
type LineKind string

const (
	LineCtx LineKind = "ctx"
	LineAdd LineKind = "add"
	LineDel LineKind = "del"
)

// DiffLine is one line of a unified diff output.
type DiffLine struct {
	Kind      LineKind
	OldNo     int // 0 for added lines
	NewNo     int // 0 for deleted lines
	Text      string
	NoNewline bool // This source line was not terminated by a newline.
}

// Hunk is a contiguous block of changes.
type Hunk struct {
	OldStart int
	OldEnd   int
	NewStart int
	NewEnd   int
	Lines    []DiffLine
}

// TextChangeOptions controls how a before/after text change is rendered.
type TextChangeOptions struct {
	Context      int
	Header       string
	NoChangeText string
}

// TagHeader renders the standard "[path#tag]" preview header.
func TagHeader(path, tag string) string {
	if path == "" {
		return ""
	}
	return fmt.Sprintf("[%s#%s]", path, tag)
}

// ToolHeader renders the standard "[tool path]" preview header.
func ToolHeader(tool, path string) string {
	if tool == "" || path == "" {
		return ""
	}
	return fmt.Sprintf("[%s %s]", tool, path)
}

// RenderTextChange renders a complete before/after preview. It is the shared
// entry point for tools that modify text and want the standard diff format.
func RenderTextChange(oldText, newText string, opts TextChangeOptions) string {
	rendered, _ := RenderTextChangeWithRedactedNew(oldText, newText, opts)
	return rendered
}

// RenderTextChangeWithRedactedNew renders the diff preview and returns the
// line-preserving redacted newText so callers do not scan newText twice.
func RenderTextChangeWithRedactedNew(oldText, newText string, opts TextChangeOptions) (string, string) {
	hunks, safeNew := previewHunksWithRedactedNew(oldText, newText, opts.Context)
	if len(hunks) == 0 {
		return opts.NoChangeText, safeNew
	}

	body := strings.TrimRight(RenderHunks(hunks), "\n")
	if opts.Header == "" {
		return body, safeNew
	}
	return strings.TrimRight(secrets.Redact(opts.Header), "\n") + "\n" + body, safeNew
}

// PreviewHunks retains the actual changed lines, including token rotations,
// while removing credentials before line numbers or JSON encoding split them.
func PreviewHunks(oldText, newText string, context int) []Hunk {
	hunks, _ := previewHunksWithRedactedNew(oldText, newText, context)
	return hunks
}

func previewHunksWithRedactedNew(oldText, newText string, context int) ([]Hunk, string) {
	hunks := ComputeDiff(oldText, newText, context)
	if len(hunks) == 0 {
		return hunks, ""
	}
	safeOld := secrets.RedactPreservingLines(oldText)
	safeNew := secrets.RedactPreservingLines(newText)
	var oldLines, newLines []string
	if safeOld != oldText {
		oldLines = strings.Split(safeOld, "\n")
	}
	if safeNew != newText {
		newLines = strings.Split(safeNew, "\n")
	}
	if oldLines == nil && newLines == nil {
		return hunks, safeNew
	}
	for _, hunk := range hunks {
		for i := range hunk.Lines {
			line := &hunk.Lines[i]
			before, after := line.Text, line.Text
			if oldLines != nil && line.OldNo > 0 {
				before = oldLines[line.OldNo-1]
			}
			if newLines != nil && line.NewNo > 0 {
				after = newLines[line.NewNo-1]
			}
			switch {
			case before != line.Text && after != line.Text && before != after:
				// A shared context line overlaps different multiline credentials.
				line.Text = secrets.Replacement
			case before != line.Text:
				line.Text = before
			default:
				line.Text = after
			}
		}
	}
	return hunks, safeNew
}

// ComputeDiff produces a line diff between old and new text.
func ComputeDiff(oldText, newText string, context int) []Hunk {
	if context < 0 {
		context = 0
	}
	if oldText == newText {
		return nil
	}
	oldLines := splitDiffLines(oldText)
	newLines := splitDiffLines(newText)
	// More context than the complete inputs adds nothing and can overflow
	// hunk offset arithmetic for otherwise valid large integer arguments.
	context = min(context, max(len(oldLines), len(newLines)))
	if len(oldLines) == 0 && len(newLines) == 0 {
		return nil
	}

	// Trim identical prefix and suffix lines first so localized edits in large
	// files run exact LCS on only the changed window instead of allocating an
	// O(M*N) table or degrading prematurely to greedy diff.
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	if prefix == len(oldLines) && prefix == len(newLines) {
		return nil
	}
	suffix := 0
	for suffix < len(oldLines)-prefix && suffix < len(newLines)-prefix &&
		oldLines[len(oldLines)-1-suffix] == newLines[len(newLines)-1-suffix] {
		suffix++
	}

	midOld := oldLines[prefix : len(oldLines)-suffix]
	midNew := newLines[prefix : len(newLines)-suffix]

	if len(midOld) != 0 && len(midNew) > maxExactDiffCells/len(midOld) {
		return computeGreedyDiffWindow(oldLines, newLines, prefix, suffix, context)
	}
	return buildHunks(lcsOpsWindow(oldLines, newLines, prefix, suffix, context), context)
}

func lcsOpsWindow(oldLines, newLines []string, prefix, suffix, context int) []DiffLine {
	midOld := oldLines[prefix : len(oldLines)-suffix]
	midNew := newLines[prefix : len(newLines)-suffix]
	m, n := len(midOld), len(midNew)

	ctxBefore := min(prefix, context)
	ctxAfter := min(suffix, context)
	ops := make([]DiffLine, 0, ctxBefore+m+n+ctxAfter)
	for k := prefix - ctxBefore; k < prefix; k++ {
		ops = append(ops, makeDiffLine(LineCtx, k+1, k+1, oldLines[k]))
	}
	if m == 0 || n == 0 {
		for i := 0; i < m; i++ {
			ops = append(ops, makeDiffLine(LineDel, prefix+i+1, 0, midOld[i]))
		}
		for j := 0; j < n; j++ {
			ops = append(ops, makeDiffLine(LineAdd, 0, prefix+j+1, midNew[j]))
		}
	} else {
		dp := make([]int, (m+1)*(n+1))
		stride := n + 1
		for i := m - 1; i >= 0; i-- {
			row := i * stride
			nextRow := (i + 1) * stride
			oi := midOld[i]
			for j := n - 1; j >= 0; j-- {
				if oi == midNew[j] {
					dp[row+j] = dp[nextRow+j+1] + 1
				} else if dp[nextRow+j] >= dp[row+j+1] {
					dp[row+j] = dp[nextRow+j]
				} else {
					dp[row+j] = dp[row+j+1]
				}
			}
		}
		i, j := 0, 0
		for i < m || j < n {
			if i < m && j < n && midOld[i] == midNew[j] {
				ops = append(ops, makeDiffLine(LineCtx, prefix+i+1, prefix+j+1, midOld[i]))
				i++
				j++
			} else if i < m && (j >= n || dp[(i+1)*stride+j] >= dp[i*stride+j+1]) {
				ops = append(ops, makeDiffLine(LineDel, prefix+i+1, 0, midOld[i]))
				i++
			} else {
				ops = append(ops, makeDiffLine(LineAdd, 0, prefix+j+1, midNew[j]))
				j++
			}
		}
	}
	oldTailStart := len(oldLines) - suffix
	newTailStart := len(newLines) - suffix
	for k := 0; k < ctxAfter; k++ {
		ops = append(ops, makeDiffLine(LineCtx, oldTailStart+k+1, newTailStart+k+1, oldLines[oldTailStart+k]))
	}
	return ops
}

func computeGreedyDiffWindow(oldLines, newLines []string, prefix, suffix, context int) []Hunk {
	oldEnd := len(oldLines) - suffix
	newEnd := len(newLines) - suffix
	var hunks []Hunk
	var cur Hunk
	appendContext := func(oldStart, newStart, count int) {
		for j := range count {
			cur.Lines = append(cur.Lines, makeDiffLine(LineCtx, oldStart+j+1, newStart+j+1, oldLines[oldStart+j]))
		}
	}
	finish := func() {
		finalizeHunk(&cur)
		hunks = append(hunks, cur)
		cur = Hunk{}
	}

	// Seed leading context from the trimmed common prefix.
	if ctxBefore := min(prefix, context); ctxBefore > 0 {
		appendContext(prefix-ctxBefore, prefix-ctxBefore, ctxBefore)
	}

	oi, ni := prefix, prefix
	for oi < oldEnd || ni < newEnd {
		oldStart, newStart := oi, ni
		for oi < oldEnd && ni < newEnd && oldLines[oi] == newLines[ni] {
			oi++
			ni++
		}
		common := oi - oldStart
		atEnd := oi == oldEnd && ni == newEnd
		if len(cur.Lines) > 0 && (atEnd || common-context > context) {
			appendContext(oldStart, newStart, min(common, context))
			finish()
		}
		if atEnd {
			break
		}
		if len(cur.Lines) == 0 {
			common = min(common, context)
		}
		appendContext(oi-common, ni-common, common)
		if oi < oldEnd && (ni >= newEnd || !containsAt(newLines[:newEnd], ni, oldLines[:oldEnd], oi)) {
			cur.Lines = append(cur.Lines, makeDiffLine(LineDel, oi+1, 0, oldLines[oi]))
			oi++
		} else {
			cur.Lines = append(cur.Lines, makeDiffLine(LineAdd, 0, ni+1, newLines[ni]))
			ni++
		}
	}
	if len(cur.Lines) > 0 {
		if ctxAfter := min(suffix, context); ctxAfter > 0 {
			appendContext(oldEnd, newEnd, ctxAfter)
		}
		finish()
	}
	return hunks
}

func buildHunks(ops []DiffLine, context int) []Hunk {
	var hunks []Hunk
	for i := 0; i < len(ops); {
		for i < len(ops) && ops[i].Kind == LineCtx {
			i++
		}
		if i >= len(ops) {
			break
		}

		start := maxInt(0, i-context)
		lastChange := i
		trailingContext := 0
		j := i + 1
		for ; j < len(ops); j++ {
			if ops[j].Kind == LineCtx {
				trailingContext++
				// Split only when the context on either side leaves a gap.
				if trailingContext-context > context {
					break
				}
				continue
			}
			trailingContext = 0
			lastChange = j
		}
		end := minInt(len(ops), lastChange+context+1)
		hunk := Hunk{Lines: append([]DiffLine(nil), ops[start:end]...)}
		finalizeHunk(&hunk)
		hunks = append(hunks, hunk)
		i = end
	}
	return hunks
}

func finalizeHunk(h *Hunk) {
	oldMin, oldMax := 0, 0
	newMin, newMax := 0, 0
	for _, l := range h.Lines {
		if l.OldNo > 0 {
			if oldMin == 0 || l.OldNo < oldMin {
				oldMin = l.OldNo
			}
			if l.OldNo > oldMax {
				oldMax = l.OldNo
			}
		}
		if l.NewNo > 0 {
			if newMin == 0 || l.NewNo < newMin {
				newMin = l.NewNo
			}
			if l.NewNo > newMax {
				newMax = l.NewNo
			}
		}
	}
	h.OldStart = oldMin
	h.OldEnd = oldMax
	h.NewStart = newMin
	h.NewEnd = newMax
}

func containsAt(newLines []string, ni int, oldLines []string, oi int) bool {
	// Heuristic: does oldLines[oi] appear in newLines within next 5 positions?
	for i := ni; i < minInt(len(newLines), ni+5); i++ {
		if newLines[i] == oldLines[oi] {
			return true
		}
	}
	return false
}

// RenderHunks formats hunks as +NNN:text, -NNN:text, and NNN:text lines so
// edit, write, diff, TUI, and GUI can share one preview format.
func RenderHunks(hunks []Hunk) string {
	var sb strings.Builder
	for i, h := range hunks {
		if i > 0 {
			sb.WriteString("\n")
		}
		for _, l := range h.Lines {
			switch l.Kind {
			case LineAdd:
				fmt.Fprintf(&sb, "+%d:%s\n", l.NewNo, l.Text)
			case LineDel:
				fmt.Fprintf(&sb, "-%d:%s\n", l.OldNo, l.Text)
			default:
				fmt.Fprintf(&sb, " %d:%s\n", l.OldNo, l.Text)
			}
			if l.NoNewline {
				sb.WriteString(NoNewlineMarker + "\n")
			}
		}
	}
	return sb.String()
}

// Compare newline terminators as part of each line, without changing SplitLines
// semantics used by content-anchored editing. Render the terminator separately.
func splitDiffLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.SplitAfter(s, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func makeDiffLine(kind LineKind, oldNo, newNo int, text string) DiffLine {
	return DiffLine{Kind: kind, OldNo: oldNo, NewNo: newNo, Text: strings.TrimSuffix(text, "\n"), NoNewline: !strings.HasSuffix(text, "\n")}
}

// SplitLines splits text into lines, dropping the trailing empty element from final newline.
func SplitLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := strings.Split(s, "\n")
	// Drop trailing empty element from final newline
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

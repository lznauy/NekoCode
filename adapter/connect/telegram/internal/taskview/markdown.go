package taskview

import (
	"strings"
)

// MarkdownToHTML converts the common LLM markdown subset into Telegram-safe
// HTML (parse_mode=HTML). The subset is deliberately conservative — fenced
// code blocks, inline code, bold, strikethrough, links, headings,
// blockquotes, and pipe tables (rendered monospace) — because Telegram is
// not a markdown renderer: headings, lists and tables have no native
// representation, and single-star/underscore italics break constantly on
// code identifiers (snake_case) and math. Anything unrecognized is escaped
// and shown literally. Unclosed constructs (mid-stream fences, dangling
// bold) degrade gracefully, so partial streaming text renders sanely; any
// residual parse failure is covered by the sender's plain-text retry.
func MarkdownToHTML(src string) string {
	lines := strings.Split(src, "\n")
	var out []string

	var para []string
	flushPara := func() {
		if len(para) > 0 {
			out = append(out, inlineMarkdown(strings.Join(para, "\n"), true))
			para = nil
		}
	}

	fenceLength := 0
	var fenceMarker byte
	fenceLang := ""
	var fenceBody []string
	emitFence := func() {
		body := HTMLEscape(strings.Join(fenceBody, "\n"))
		if fenceLang != "" {
			out = append(out, `<pre><code class="language-`+fenceLang+`">`+body+"</code></pre>")
		} else {
			out = append(out, "<pre>"+body+"</pre>")
		}
		fenceLength = 0
		fenceLang = ""
		fenceBody = nil
	}

	var table []string
	flushTable := func() {
		if len(table) > 0 {
			out = append(out, "<pre>"+HTMLEscape(strings.Join(table, "\n"))+"</pre>")
			table = nil
		}
	}

	var quote []string
	flushQuote := func() {
		if len(quote) > 0 {
			out = append(out, "<blockquote>"+inlineMarkdown(strings.Join(quote, "\n"), false)+"</blockquote>")
			quote = nil
		}
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		var marker byte
		width := 0
		if len(trimmed) > 0 && (trimmed[0] == '`' || trimmed[0] == '~') {
			marker = trimmed[0]
			for width < len(trimmed) && trimmed[width] == marker {
				width++
			}
		}
		info := trimmed[width:]
		if fenceLength > 0 {
			if marker == fenceMarker && width >= fenceLength && info == "" {
				emitFence()
			} else {
				fenceBody = append(fenceBody, line)
			}
			continue
		}
		if width >= 3 && (marker == '~' || !strings.Contains(info, "`")) {
			flushPara()
			flushTable()
			flushQuote()
			fenceLength, fenceMarker = width, marker
			if fields := strings.Fields(info); len(fields) > 0 {
				fenceLang = sanitizeLang(fields[0])
			}
			continue
		}
		if strings.HasPrefix(trimmed, "|") {
			flushPara()
			flushQuote()
			table = append(table, line)
			continue
		}
		flushTable()
		if text, ok := strings.CutPrefix(trimmed, "> "); ok {
			flushPara()
			quote = append(quote, text)
			continue
		}
		flushQuote()
		if heading, ok := headingText(trimmed); ok {
			flushPara()
			out = append(out, "<b>"+inlineMarkdown(heading, false)+"</b>")
			continue
		}
		if isHorizontalRule(trimmed) {
			flushPara()
			out = append(out, "───────────────")
			continue
		}
		para = append(para, renderListLine(line))
	}
	if fenceLength > 0 {
		emitFence() // unclosed fence (mid-stream): render what we have
	}
	flushPara()
	flushTable()
	flushQuote()
	return strings.Join(out, "\n")
}

// isHorizontalRule reports whether the line is a markdown horizontal rule
// (---, ***, ___, optionally spaced).
func isHorizontalRule(trimmed string) bool {
	if len(trimmed) < 3 {
		return false
	}
	var marker byte
	count := 0
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if c == ' ' || c == '\t' {
			continue
		}
		if c != '-' && c != '*' && c != '_' {
			return false
		}
		if marker == 0 {
			marker = c
		} else if c != marker {
			return false
		}
		count++
	}
	return count >= 3
}

// renderListLine rewrites markdown list markers into plain-text bullets
// that read well in Telegram (which has no native list markup): unordered
// markers (-, *, +) become "•", task checkboxes become ☐/☑, indentation is
// preserved for nesting. Ordered lists (1. ...) already read fine as-is.
func renderListLine(line string) string {
	trimmed := strings.TrimLeft(line, " ")
	indent := line[:len(line)-len(trimmed)]
	rest, ok := strings.CutPrefix(trimmed, "- ")
	if !ok {
		rest, ok = strings.CutPrefix(trimmed, "* ")
	}
	if !ok {
		rest, ok = strings.CutPrefix(trimmed, "+ ")
	}
	if !ok {
		return line
	}
	if task, ok := strings.CutPrefix(rest, "[ ] "); ok {
		return indent + "☐ " + task
	}
	if task, ok := strings.CutPrefix(rest, "[x] "); ok {
		return indent + "☑ " + task
	}
	if task, ok := strings.CutPrefix(rest, "[X] "); ok {
		return indent + "☑ " + task
	}
	return indent + "• " + rest
}

// headingText strips an ATX heading marker (# .. ######) and returns the
// heading text.
func headingText(trimmed string) (string, bool) {
	i := 0
	for i < len(trimmed) && trimmed[i] == '#' {
		i++
	}
	if i == 0 || i > 6 || i >= len(trimmed) || trimmed[i] != ' ' {
		return "", false
	}
	return strings.TrimSpace(trimmed[i+1:]), true
}

// sanitizeLang keeps a fence info string safe for embedding in a class
// attribute (letters, digits, dash, plus, hash).
func sanitizeLang(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '+' || r == '#' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Pair each backtick run with the next run of the same length. Shorter
// delimiters inside a code span are literal text.
type tickRun struct {
	width int
	close int
}

func inlineTicks(s string) map[int]tickRun {
	var runs map[int]tickRun
	var last map[int]int
	for i := strings.IndexByte(s, '`'); i >= 0; {
		end := i + 1
		for end < len(s) && s[end] == '`' {
			end++
		}
		width := end - i
		if runs == nil {
			runs = make(map[int]tickRun)
			last = make(map[int]int)
		}
		if previous, ok := last[width]; ok {
			runs[previous] = tickRun{width, i}
		}
		runs[i] = tickRun{width, -1}
		last[width] = i
		next := strings.IndexByte(s[end:], '`')
		if next < 0 {
			break
		}
		i = end + next
	}
	return runs
}

// Emphasis delimiters inside inline code do not close surrounding markup.
func emphasisEnd(s string, start int, marker string, ticks map[int]tickRun) int {
	for i := start; i < len(s); {
		if run, ok := ticks[i]; ok {
			if run.close >= 0 {
				i = run.close
			}
			i += run.width
		} else if strings.HasPrefix(s[i:], marker) {
			return i
		} else {
			i++
		}
	}
	return -1
}

// inlineMarkdown handles inline constructs: `code`, **bold**, ***bold
// italic***, ~~strike~~, [text](url), and ![alt](url) images (linkified —
// a text message cannot embed external images). Everything else is
// HTML-escaped literally. Deliberately no single-star or underscore
// italics — they misfire on code identifiers and arithmetic far more
// often than they render real emphasis.
func inlineMarkdown(s string, allowCodeTag bool) string {
	var b strings.Builder
	ticks := inlineTicks(s)
	i := 0
	for i < len(s) {
		if run, ok := ticks[i]; ok {
			if run.close < 0 {
				b.WriteString(s[i : i+run.width])
				i += run.width
			} else {
				code := strings.ReplaceAll(s[i+run.width:run.close], "\n", " ")
				if strings.HasPrefix(code, " ") && strings.HasSuffix(code, " ") && strings.Trim(code, " ") != "" {
					code = code[1 : len(code)-1]
				}
				// Telegram forbids nesting code entities inside emphasis or links.
				if allowCodeTag {
					b.WriteString(htmlCode(code))
				} else {
					b.WriteString(HTMLEscape(code))
				}
				i = run.close + run.width
			}
			continue
		}
		var marker, openTag, closeTag string
		switch {
		case strings.HasPrefix(s[i:], "***"):
			marker, openTag, closeTag = "***", "<b><i>", "</i></b>"
		case strings.HasPrefix(s[i:], "**"):
			marker, openTag, closeTag = "**", "<b>", "</b>"
		case strings.HasPrefix(s[i:], "~~"):
			marker, openTag, closeTag = "~~", "<s>", "</s>"
		}
		if marker != "" {
			start := i + len(marker)
			end := emphasisEnd(s, start, marker, ticks)
			if end > start {
				b.WriteString(openTag)
				b.WriteString(inlineMarkdown(s[start:end], false))
				b.WriteString(closeTag)
				i = end + len(marker)
				continue
			}
		}
		image := strings.HasPrefix(s[i:], "![")
		if s[i] == '[' || image {
			open := i
			if image {
				open++
			}
			if label, url, end, ok := markdownLink(s, open, ticks); ok {
				b.WriteString(`<a href="`)
				b.WriteString(HTMLEscape(url))
				b.WriteString(`">`)
				if image {
					b.WriteString("🖼 ")
					if label == "" {
						label = "图片"
					}
				}
				b.WriteString(inlineMarkdown(label, false))
				b.WriteString("</a>")
				i = end
				continue
			}
		}
		switch s[i] {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		default:
			// Write the raw byte, NOT string(byte) — the latter would
			// reinterpret the byte as a code point and mangle every
			// multi-byte UTF-8 sequence (CJK text becomes mojibake).
			b.WriteByte(s[i])
		}
		i++
	}
	return b.String()
}

// markdownLink parses a single label followed immediately by a destination.
// Brackets in the label and parentheses in the destination must balance.
func markdownLink(s string, open int, ticks map[int]tickRun) (label, url string, end int, ok bool) {
	closeLabel := matchingDelimiter(s, open, '[', ']', ticks)
	if closeLabel < 0 || closeLabel+1 >= len(s) || s[closeLabel+1] != '(' {
		return "", "", 0, false
	}
	closeURL := matchingDelimiter(s, closeLabel+1, '(', ')', nil)
	if closeURL < 0 {
		return "", "", 0, false
	}
	return s[open+1 : closeLabel], s[closeLabel+2 : closeURL], closeURL + 1, true
}

func matchingDelimiter(s string, start int, open, close byte, ticks map[int]tickRun) int {
	depth := 1
	for i := start + 1; i < len(s); i++ {
		if run, ok := ticks[i]; ok && run.close >= 0 {
			i = run.close + run.width - 1
			continue
		}
		switch s[i] {
		case '\\':
			i++
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

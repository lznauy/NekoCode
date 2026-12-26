package web

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const maxHTMLMarkdownBytes = 8 << 20

func findAttr(n *html.Node, key string) *html.Attribute {
	for i := range n.Attr {
		if n.Attr[i].Namespace == "" && n.Attr[i].Key == key {
			return &n.Attr[i]
		}
	}
	return nil
}

func htmlAttr(n *html.Node, key string) string {
	if attr := findAttr(n, key); attr != nil {
		return attr.Val
	}
	return ""
}

func isMain(n *html.Node) bool {
	return n.DataAtom == atom.Main || htmlAttr(n, "role") == "main"
}

// Region selection and rendering must agree on which subtrees are content.
func skipElement(n *html.Node, inContent bool) bool {
	switch n.DataAtom {
	case atom.Header:
		return !inContent
	case atom.Head, atom.Script, atom.Style, atom.Svg, atom.Nav, atom.Footer, atom.Aside, atom.Noscript:
		return true
	}
	return false
}

type markdownWriter struct {
	strings.Builder
	ctx          context.Context
	lists        []listState
	escapedBytes int
}

type listState struct {
	ordered bool
	next    int
}

func html2md(ctx context.Context, root *html.Node) (string, error) {
	w := markdownWriter{ctx: ctx}
	if err := w.node(root, false); err != nil {
		return "", err
	}
	content := collapseBlankLines(strings.TrimSpace(w.String()))
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return content, nil
}

func (w *markdownWriter) accountEscapedText(s string) error {
	// Match html.Render's escaped output bound without serializing the DOM twice.
	extra := len(s)
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '&':
			extra += 4 // &amp;
		case '<', '>':
			extra += 3 // &lt; / &gt;
		case '"', '\'':
			extra += 4 // &#34; / &#39;
		}
	}
	w.escapedBytes += extra
	if w.escapedBytes > maxHTMLMarkdownBytes {
		return fmt.Errorf("HTML rendering exceeds %d byte limit", maxHTMLMarkdownBytes)
	}
	return nil
}

func (w *markdownWriter) accountElement(n *html.Node) error {
	if n.Type != html.ElementNode {
		return nil
	}
	// Account for "<tag ...></tag>" overhead and escaped attribute payloads.
	w.escapedBytes += len(n.Data)*2 + 5
	for i := range n.Attr {
		w.escapedBytes += len(n.Attr[i].Key) + 4
		if err := w.accountEscapedText(n.Attr[i].Val); err != nil {
			return err
		}
	}
	if w.escapedBytes > maxHTMLMarkdownBytes {
		return fmt.Errorf("HTML rendering exceeds %d byte limit", maxHTMLMarkdownBytes)
	}
	return nil
}

func (w *markdownWriter) node(n *html.Node, inContent bool) error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	if err := w.accountElement(n); err != nil {
		return err
	}
	switch {
	case n.Type == html.TextNode:
		if err := w.accountEscapedText(n.Data); err != nil {
			return err
		}
		if err := w.checkLimit(len(n.Data)); err != nil {
			return err
		}
		w.WriteString(n.Data)
		return nil
	case skipElement(n, inContent):
		return nil
	case n.DataAtom == atom.Pre || n.DataAtom == atom.Code:
		return w.code(n, inContent)
	default:
		inContent = inContent || n.DataAtom == atom.Article || isMain(n)
		suffix := w.open(n)
		for child := range n.ChildNodes() {
			if err := w.node(child, inContent); err != nil {
				return err
			}
		}
		w.WriteString(suffix)
		if n.DataAtom == atom.Ol || n.DataAtom == atom.Ul {
			w.lists = w.lists[:len(w.lists)-1]
			w.newline()
		}
	}
	return w.checkLimit(0)
}

func (w *markdownWriter) checkLimit(extra int) error {
	if w.Len()+extra > maxHTMLMarkdownBytes {
		return fmt.Errorf("HTML conversion exceeds %d byte limit", maxHTMLMarkdownBytes)
	}
	return nil
}

func (w *markdownWriter) newline() {
	if w.Len() > 0 && !strings.HasSuffix(w.String(), "\n") {
		w.WriteByte('\n')
	}
}

// Write the opening markup and return the matching closing markup. The
// recursive walk keeps the link and formatting scope local to each element.
func (w *markdownWriter) open(n *html.Node) string {
	switch n.DataAtom {
	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		w.newline()
		w.WriteString("######"[:n.Data[1]-'0'])
		w.WriteByte(' ')
		return "\n\n"
	case atom.P, atom.Div, atom.Section, atom.Article:
		w.newline()
		return "\n\n"
	case atom.Br:
		w.WriteByte('\n')
	case atom.Ul, atom.Ol:
		list := listState{ordered: n.DataAtom == atom.Ol, next: 1}
		if start, err := strconv.Atoi(htmlAttr(n, "start")); err == nil {
			list.next = start
		}
		w.lists = append(w.lists, list)
	case atom.Li:
		w.listItem(n)
	case atom.Strong, atom.B:
		w.WriteString("**")
		return "**"
	case atom.Em, atom.I:
		w.WriteByte('*')
		return "*"
	case atom.A:
		if href := htmlAttr(n, "href"); href != "" {
			w.WriteByte('[')
			return "](" + href + ")"
		}
	case atom.Img:
		alt := htmlAttr(n, "alt")
		if alt == "" {
			alt = "image"
		}
		w.WriteString("\n![")
		w.WriteString(alt)
		w.WriteString("](")
		w.WriteString(htmlAttr(n, "src"))
		w.WriteString(")\n")
	case atom.Hr:
		w.WriteString("\n---\n")
	case atom.Blockquote:
		w.WriteString("\n> ")
	case atom.Tr:
		w.newline()
		w.WriteByte('|')
		return "\n"
	case atom.Td, atom.Th:
		w.WriteByte(' ')
		return " |"
	}
	return ""
}

func (w *markdownWriter) listItem(n *html.Node) {
	w.newline()
	depth := len(w.lists)
	if depth > 1 {
		w.WriteString(strings.Repeat("  ", min(depth-1, 32)))
	}
	if depth == 0 || !w.lists[depth-1].ordered {
		w.WriteString("- ")
		return
	}
	list := &w.lists[depth-1]
	if value, err := strconv.Atoi(htmlAttr(n, "value")); err == nil {
		list.next = value
	}
	w.WriteString(strconv.Itoa(list.next))
	w.WriteString(". ")
	list.next++
}

func (w *markdownWriter) codeText(b *strings.Builder, n *html.Node, inContent bool) error {
	for child := range n.ChildNodes() {
		if err := w.ctx.Err(); err != nil {
			return err
		}
		if err := w.accountElement(child); err != nil {
			return err
		}
		switch {
		case child.Type == html.TextNode:
			if err := w.accountEscapedText(child.Data); err != nil {
				return err
			}
			if err := w.checkLimit(b.Len() + len(child.Data)); err != nil {
				return err
			}
			b.WriteString(child.Data)
		case child.DataAtom == atom.Br:
			if err := w.checkLimit(b.Len() + 1); err != nil {
				return err
			}
			b.WriteByte('\n')
		case !skipElement(child, inContent):
			if err := w.codeText(b, child, inContent); err != nil {
				return err
			}
		}
	}
	return nil
}

var inlineNewlines = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ")

func (w *markdownWriter) code(n *html.Node, inContent bool) error {
	var text strings.Builder
	if err := w.codeText(&text, n, inContent); err != nil {
		return err
	}
	content := text.String()
	length := longestBacktickRun(content) + 1
	if n.DataAtom == atom.Pre {
		length = max(3, length)
		if err := w.checkLimit(len(content) + 2*length + 6); err != nil {
			return err
		}
		fence := strings.Repeat("`", length)
		w.WriteString("\n\n")
		w.WriteString(fence)
		w.WriteByte('\n')
		w.WriteString(content)
		if !strings.HasSuffix(content, "\n") {
			w.WriteByte('\n')
		}
		w.WriteString(fence)
		w.WriteString("\n\n")
		return nil
	}
	if content == "" {
		return nil
	}
	content = inlineNewlines.Replace(content)
	if err := w.checkLimit(len(content) + 2*length + 2); err != nil {
		return err
	}
	fence := strings.Repeat("`", length)
	pad := strings.HasPrefix(content, "`") || strings.HasSuffix(content, "`") ||
		(strings.HasPrefix(content, " ") && strings.HasSuffix(content, " ") && strings.TrimSpace(content) != "")
	w.WriteString(fence)
	if pad {
		w.WriteByte(' ')
	}
	w.WriteString(content)
	if pad {
		w.WriteByte(' ')
	}
	w.WriteString(fence)
	return nil
}

func collapseBlankLines(s string) string {
	if !strings.Contains(s, "\n") {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	fence := ""
	blank := false
	for line := range strings.SplitSeq(s, "\n") {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			if trimmed == fence {
				fence = ""
			}
		} else if strings.HasPrefix(trimmed, "```") {
			fence = trimmed
		} else if trimmed == "" && blank {
			continue
		}
		blank = fence == "" && trimmed == ""
		if out.Len() > 0 {
			out.WriteByte('\n')
		}
		out.WriteString(line)
	}
	return out.String()
}

func longestBacktickRun(content string) int {
	longest, run := 0, 0
	for _, r := range content {
		if r == '`' {
			run++
			longest = max(longest, run)
		} else {
			run = 0
		}
	}
	return longest
}

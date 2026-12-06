package message

import (
	"bytes"
	"regexp"
	"strings"

	"github.com/doug/termtex"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

type inlineMath struct {
	*ast.String
	delimiterSize int
}

var kindInlineMath = ast.NewNodeKind("InlineMath")

// Text between the dollars in shell expressions such as $HOME/subdir/$USER.
var shellVariablePath = regexp.MustCompile(`^(?:[A-Za-z_]\w*|\{[A-Za-z_]\w*\})(?:[/:][^\s$]*)?$`)

// A decimal amount followed by prose, as in "$12.50元，面积$x^2$".
var priceWithProse = regexp.MustCompile(`^[0-9]+(?:[.,][0-9]+)*(?:[ \t]*\p{Han}|[ \t]+\pL|[，。！？、；：]|[,;:!?][ \t]*\pL)`)

func (*inlineMath) Kind() ast.NodeKind { return kindInlineMath }

type inlineMathParser struct{}

func (inlineMathParser) Trigger() []byte { return []byte{'$', '\\'} }

func (inlineMathParser) Parse(_ ast.Node, reader text.Reader, _ parser.Context) ast.Node {
	line, segment := reader.PeekLine()
	var closer string
	switch {
	case bytes.HasPrefix(line, []byte(`\(`)):
		closer = `\)`
	case bytes.HasPrefix(line, []byte("$$")):
		closer = "$$"
	case len(line) > 1 && line[0] == '$':
		closer = "$"
	default:
		return nil
	}
	if end := inlineMathEnd(line, closer); end > 0 {
		// Give a complete $$expr$$ its opener even after a stray single
		// dollar. Adjacent single-dollar spans ($x$$y$) still close normally.
		if closer == "$" && bytes.HasPrefix(line[end-1:], []byte("$$")) && inlineMathEnd(line[end-1:], "$$") > 0 {
			return nil
		}
		if closer == "$" && priceWithProse.Match(line[1:end-1]) {
			// Keep the price literal across a sentence boundary, including
			// while the following formula is still streaming.
			if bytes.ContainsAny(line[1:end-1], "，。！？、；：") || inlineMathEnd(line[end-1:], "$") > 0 {
				return nil
			}
		}
		reader.Advance(end)
		return &inlineMath{ast.NewString(line[:end]), len(closer)}
	}
	if closer == "$$" {
		// Keep an unmatched pair together so its second dollar cannot open math.
		reader.Advance(2)
		return ast.NewTextSegment(text.NewSegment(segment.Start, segment.Start+2))
	}
	return nil
}

func inlineMathEnd(line []byte, closer string) int {
	start := len(closer) // All supported delimiters have equal opening and closing widths.
	dollars := closer[0] == '$'
	if start >= len(line) || (dollars && util.IsSpace(line[start])) {
		return 0
	}
	for i := start; i < len(line); i++ {
		if line[i] == '`' {
			// A dollar in prose must not consume the opening of a code span.
			return 0
		}
		if bytes.HasPrefix(line[i:], []byte(closer)) {
			end := i + len(closer)
			if i == start || (dollars && util.IsSpace(line[i-1])) {
				return 0
			}
			if closer == "$" && end < len(line) {
				next := line[end]
				startsVariable := util.IsAlphaNumeric(next) || next == '_' || next == '{'
				if util.IsNumeric(next) || (startsVariable && shellVariablePath.Match(line[start:i])) {
					return 0
				}
			}
			return end
		}
		if dollars && line[i] == '$' {
			return 0 // Single dollar inside an unmatched double-dollar span.
		}
		if line[i] == '\\' {
			i++ // Skip an escaped delimiter.
		}
	}
	return 0
}

type displayMath struct {
	*ast.CodeBlock
	closer string
	closed bool
}

var kindDisplayMath = ast.NewNodeKind("DisplayMath")

func (*displayMath) Kind() ast.NodeKind { return kindDisplayMath }

type displayMathParser struct{}

func (displayMathParser) Trigger() []byte             { return []byte{'$', '\\'} }
func (displayMathParser) CanInterruptParagraph() bool { return true }
func (displayMathParser) CanAcceptIndentedLine() bool { return false }

// Return the first unescaped closer so a delimiter in the middle of a prose
// line cannot turn the whole line into a display block.
func displayCloser(line, closer []byte) (found, atEnd bool) {
	for i := 0; i < len(line); i++ {
		if bytes.HasPrefix(line[i:], closer) {
			return true, i+len(closer) == len(line)
		}
		if line[i] == '\\' {
			i++
		}
	}
	return false, false
}

// An opener sharing a line with text may also be ordinary Markdown. Treat
// it as a multiline display only if the following paragraph supplies its end.
func hasDisplayContinuation(source, opener, closer []byte) bool {
	for line := range bytes.Lines(source) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 || bytes.HasPrefix(line, []byte("```")) || bytes.HasPrefix(line, []byte("~~~")) {
			return false
		}
		if found, atEnd := displayCloser(line, closer); found {
			return atEnd
		}
		if bytes.HasPrefix(line, opener) {
			return false
		}
	}
	return false
}

func (displayMathParser) Open(_ ast.Node, reader text.Reader, _ parser.Context) (ast.Node, parser.State) {
	line, segment := reader.PeekLine()
	trimmed := bytes.TrimSpace(line)
	var closer string
	switch {
	case bytes.HasPrefix(trimmed, []byte("$$")):
		closer = "$$"
	case bytes.HasPrefix(trimmed, []byte(`\[`)):
		closer = `\]`
	default:
		return nil, parser.NoChildren
	}
	rest := trimmed[2:]
	found, closed := displayCloser(rest, []byte(closer))
	if len(rest) != 0 && !closed && (found || !hasDisplayContinuation(reader.Source()[segment.Stop:], trimmed[:2], []byte(closer))) {
		return nil, parser.NoChildren
	}
	node := &displayMath{CodeBlock: ast.NewCodeBlock(), closer: closer, closed: closed}
	node.Lines().Append(segment)
	return node, parser.NoChildren
}

func (displayMathParser) Continue(node ast.Node, reader text.Reader, _ parser.Context) parser.State {
	block := node.(*displayMath)
	if block.closed {
		return parser.Close
	}
	line, segment := reader.PeekLine()
	block.Lines().Append(segment)
	reader.AdvanceToEOL()
	line = bytes.TrimSpace(line)
	if _, closed := displayCloser(line, []byte(block.closer)); closed {
		block.closed = true
		return parser.Close
	}
	return parser.Continue | parser.NoChildren
}

func (displayMathParser) Close(ast.Node, text.Reader, parser.Context) {}

// Convert only parsed math nodes to elements Glamour understands. Appending
// display segments keeps the original offsets valid for links and code.
func typesetMath(parent ast.Node, source []byte, width int) []byte {
	for node := parent.FirstChild(); node != nil; {
		next := node.NextSibling()
		switch n := node.(type) {
		case *inlineMath:
			raw := string(n.Value)
			out, err := termtex.Render(raw[n.delimiterSize:len(raw)-n.delimiterSize], termtex.Style{Inline: true})
			if err != nil || strings.ContainsRune(out, '\n') || out == "" {
				out = raw
			}
			start := len(source)
			source = append(source, out...)
			parent.ReplaceChild(parent, n, ast.NewTextSegment(text.NewSegment(start, len(source))))
		case *displayMath:
			block := ast.NewCodeBlock()
			block.SetLines(n.Lines())
			if n.closed {
				raw := strings.TrimSpace(string(block.Lines().Value(source)))
				expr := strings.TrimSpace(raw[2 : len(raw)-len(n.closer)])
				if out, err := termtex.Render(expr, termtex.Style{Width: width}); err == nil && out != "" {
					start := len(source)
					source = append(source, out...)
					source = append(source, '\n')
					block.Lines().Clear()
					block.Lines().Append(text.NewSegment(start, len(source)))
				}
			}
			parent.ReplaceChild(parent, n, block)
		default:
			source = typesetMath(node, source, width)
		}
		node = next
	}
	return source
}

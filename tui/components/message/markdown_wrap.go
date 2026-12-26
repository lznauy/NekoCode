package message

import (
	"bytes"
	"html"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rivo/uniseg"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

// Glamour wraps on whitespace. Both characters occupy zero terminal columns
// and are discarded together at a wrap. Remove surviving hints after layout.
const cjkWrapHint = "\u2028\u0085"

func isHan(r rune) bool { return unicode.Is(unicode.Han, r) }

func withChineseBreaks(root ast.Node, source []byte) []byte {
	if bytes.IndexFunc(source, isHan) < 0 || strings.Contains(html.UnescapeString(string(source)), cjkWrapHint) {
		return source
	}

	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch node.Kind() {
		case ast.KindCodeSpan, ast.KindLink, ast.KindImage, ast.KindAutoLink:
			// Keep code, destinations and reference-link labels byte-exact.
			return ast.WalkSkipChildren, nil
		}
		t, ok := node.(*ast.Text)
		if !ok {
			return ast.WalkContinue, nil
		}
		prose := t.Segment.Value(source)
		if bytes.IndexFunc(prose, isHan) < 0 {
			return ast.WalkContinue, nil
		}
		// Append a display-only segment so every other Markdown source offset stays valid.
		start, copied := len(source), 0
		for rest, state := prose, -1; len(rest) > 0; {
			segment, tail, _, next := uniseg.FirstLineSegment(rest, state)
			left, _ := utf8.DecodeLastRune(segment)
			right, _ := utf8.DecodeRune(tail)
			if len(tail) > 0 && (isHan(left) || isHan(right)) && !unicode.IsSpace(left) && !unicode.IsSpace(right) {
				end := len(prose) - len(tail)
				source = append(source, prose[copied:end]...)
				source = append(source, cjkWrapHint...)
				copied = end
			}
			rest, state = tail, next
		}
		if copied > 0 {
			source = append(source, prose[copied:]...)
			t.Segment = text.NewSegment(start, len(source))
		}
		return ast.WalkContinue, nil
	})
	return source
}

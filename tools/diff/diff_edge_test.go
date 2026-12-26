package diff

import (
	"fmt"
	"math"
	"math/rand"
	"strings"
	"testing"

	"nekocode/internal/secrets"
)

// applyHunks reconstructs newText by applying computed hunks to oldText,
// validating line numbering, context accuracy, and NoNewline flags.
func applyHunks(t *testing.T, oldText string, hunks []Hunk) string {
	t.Helper()
	oldLines := splitDiffLines(oldText)
	var out strings.Builder
	oldCursor := 1 // 1-based next old line to copy verbatim
	newCursor := 1 // 1-based next expected new line number

	writeLine := func(text string, noNewline bool) {
		out.WriteString(text)
		if !noNewline {
			out.WriteByte('\n')
		}
		newCursor++
	}

	for _, h := range hunks {
		if len(h.Lines) == 0 {
			t.Fatalf("empty hunk: %+v", h)
		}
		// Copy untouched lines before this hunk.
		firstOld, firstNew := 0, 0
		for _, l := range h.Lines {
			if firstOld == 0 && l.OldNo > 0 {
				firstOld = l.OldNo
			}
			if firstNew == 0 && l.NewNo > 0 {
				firstNew = l.NewNo
			}
		}
		var copyCount int
		if firstOld > 0 {
			if firstOld < oldCursor {
				t.Fatalf("overlapping hunks: firstOld=%d < oldCursor=%d", firstOld, oldCursor)
			}
			copyCount = firstOld - oldCursor
		} else if firstNew > 0 {
			if firstNew < newCursor {
				t.Fatalf("overlapping pure-add hunk: firstNew=%d < newCursor=%d", firstNew, newCursor)
			}
			copyCount = firstNew - newCursor
		}
		for range copyCount {
			out.WriteString(oldLines[oldCursor-1])
			oldCursor++
			newCursor++
		}
		for _, l := range h.Lines {
			switch l.Kind {
			case LineCtx:
				if l.OldNo != oldCursor || l.NewNo != newCursor {
					t.Fatalf("ctx line numbers=(%d,%d), want (%d,%d)", l.OldNo, l.NewNo, oldCursor, newCursor)
				}
				want := makeDiffLine(LineCtx, l.OldNo, l.NewNo, oldLines[oldCursor-1])
				if l.Text != want.Text || l.NoNewline != want.NoNewline {
					t.Fatalf("ctx mismatch at line %d: got %+v, want %+v", l.OldNo, l, want)
				}
				writeLine(l.Text, l.NoNewline)
				oldCursor++
			case LineDel:
				if l.OldNo != oldCursor || l.NewNo != 0 {
					t.Fatalf("del line numbers=(%d,%d), want (%d,0)", l.OldNo, l.NewNo, oldCursor)
				}
				want := makeDiffLine(LineDel, l.OldNo, 0, oldLines[oldCursor-1])
				if l.Text != want.Text || l.NoNewline != want.NoNewline {
					t.Fatalf("del mismatch at line %d: got %+v, want %+v", l.OldNo, l, want)
				}
				oldCursor++
			case LineAdd:
				if l.OldNo != 0 || l.NewNo != newCursor {
					t.Fatalf("add line numbers=(%d,%d), want (0,%d)", l.OldNo, l.NewNo, newCursor)
				}
				writeLine(l.Text, l.NoNewline)
			default:
				t.Fatalf("unknown LineKind %q", l.Kind)
			}
		}
	}
	for oldCursor <= len(oldLines) {
		out.WriteString(oldLines[oldCursor-1])
		oldCursor++
	}
	return out.String()
}

func TestComputeDiffRoundTripEdgeCases(t *testing.T) {
	cases := []struct {
		name    string
		oldText string
		newText string
	}{
		{"both empty", "", ""},
		{"insert into empty", "", "a\nb\nc\n"},
		{"insert no trailing nl", "", "a\nb"},
		{"delete all", "a\nb\nc\n", ""},
		{"delete all no trailing nl", "a\nb", ""},
		{"only trailing newline added", "a\nb", "a\nb\n"},
		{"only trailing newline removed", "a\nb\n", "a\nb"},
		{"single line same", "hello", "hello"},
		{"single line changed", "hello", "world"},
		{"pure insertion in middle", "1\n2\n3\n4\n5\n", "1\n2\nX\nY\nZ\n3\n4\n5\n"},
		{"pure deletion in middle", "1\n2\nX\nY\nZ\n3\n4\n5\n", "1\n2\n3\n4\n5\n"},
		{"pure insertion at start", "a\nb\nc\n", "x\ny\na\nb\nc\n"},
		{"pure deletion at start", "x\ny\na\nb\nc\n", "a\nb\nc\n"},
		{"pure insertion at end", "a\nb\nc\n", "a\nb\nc\nx\ny\n"},
		{"pure deletion at end", "a\nb\nc\nx\ny\n", "a\nb\nc\n"},
		{"blank lines only", "\n\n\n", "\n\n"},
		{"repeated lines", "a\na\na\na\n", "a\nb\na\nc\na\n"},
		{"two distant edits", "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12\n", "1\nX\n3\n4\n5\n6\n7\n8\n9\n10\nY\n12\n"},
		{"adjacent edits merged", "1\n2\n3\n4\n5\n6\n", "1\nX\n3\n4\nY\n6\n"},
		{"prefix and suffix overlap", "a\na\na\n", "a\na\n"},
		{"prefix and suffix overlap grow", "a\na\n", "a\na\na\n"},
	}

	contexts := []int{-1, 0, 1, 3, 10, math.MaxInt}
	for _, tc := range cases {
		for _, ctx := range contexts {
			hunks := ComputeDiff(tc.oldText, tc.newText, ctx)
			if tc.oldText == tc.newText {
				if len(hunks) != 0 {
					t.Fatalf("%s (ctx=%d): expected no hunks, got %d", tc.name, ctx, len(hunks))
				}
				continue
			}
			got := applyHunks(t, tc.oldText, hunks)
			if got != tc.newText {
				t.Fatalf("%s (ctx=%d): roundtrip mismatch:\ngot:  %q\nwant: %q\nhunks: %+v", tc.name, ctx, got, tc.newText, hunks)
			}
		}
	}
}

func TestComputeDiffRandomRoundTrip(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	vocab := []string{"alpha", "beta", "gamma", "delta", "", "  indent", "x := 1"}
	gen := func(maxLines int) string {
		n := rng.Intn(maxLines)
		if n == 0 {
			return ""
		}
		var sb strings.Builder
		for i := range n {
			sb.WriteString(vocab[rng.Intn(len(vocab))])
			if i < n-1 || rng.Intn(2) == 0 {
				sb.WriteByte('\n')
			}
		}
		return sb.String()
	}
	for i := range 250 {
		oldText := gen(30)
		newText := gen(30)
		ctx := []int{0, 1, 2, 3, 5}[i%5]
		hunks := ComputeDiff(oldText, newText, ctx)
		got := applyHunks(t, oldText, hunks)
		if got != newText {
			t.Fatalf("case %d (ctx=%d): roundtrip failed:\nold=%q\nnew=%q\ngot=%q", i, ctx, oldText, newText, got)
		}
	}
}

func TestComputeDiffGreedyWindowRoundTrip(t *testing.T) {
	// Force computeGreedyDiffWindow (len(midOld)*len(midNew) > 1_000_000) with
	// non-empty common prefix, non-empty common suffix, and short localized edits
	// separated by long shared runs so greedy diff splits into multiple hunks.
	var oldSB, newSB strings.Builder
	for i := range 20 {
		fmt.Fprintf(&oldSB, "prefix-%d\n", i)
		fmt.Fprintf(&newSB, "prefix-%d\n", i)
	}
	for block := range 60 {
		fmt.Fprintf(&oldSB, "old-edit-%d\n", block)
		fmt.Fprintf(&newSB, "new-edit-%d\n", block)
		for k := range 20 {
			fmt.Fprintf(&oldSB, "shared-%d-%d\n", block, k)
			fmt.Fprintf(&newSB, "shared-%d-%d\n", block, k)
		}
	}
	fmt.Fprintf(&oldSB, "old-tail-edit\n")
	fmt.Fprintf(&newSB, "new-tail-edit\n")
	for i := range 20 {
		fmt.Fprintf(&oldSB, "suffix-%d\n", i)
		fmt.Fprintf(&newSB, "suffix-%d\n", i)
	}
	oldText, newText := oldSB.String(), newSB.String()
	for _, ctx := range []int{0, 3, 5} {
		hunks := ComputeDiff(oldText, newText, ctx)
		if len(hunks) < 10 {
			t.Fatalf("ctx=%d: expected multiple hunks from greedy split, got %d", ctx, len(hunks))
		}
		got := applyHunks(t, oldText, hunks)
		if got != newText {
			t.Fatalf("ctx=%d: greedy window roundtrip mismatch (got len %d, want %d)", ctx, len(got), len(newText))
		}
	}
}

func TestRenderTextChangeWithRedactedNewMatchesStandard(t *testing.T) {
	const fakeSecret = "edge-diff-secret-value-98765"
	secrets.Register(fakeSecret)
	oldText := "line1\ntoken=" + fakeSecret + "\nline3\n"
	newText := "line1\ntoken=" + fakeSecret + "\nline3-changed\n"
	opts := TextChangeOptions{Context: 3, Header: "[edit " + fakeSecret + "]", NoChangeText: NoChanges}
	gotRendered, gotNew := RenderTextChangeWithRedactedNew(oldText, newText, opts)
	wantRendered := RenderTextChange(oldText, newText, opts)
	wantNew := secrets.RedactPreservingLines(newText)
	if gotRendered != wantRendered || gotNew != wantNew {
		t.Fatalf("mismatch:\nrendered: %q vs %q\nnew: %q vs %q", gotRendered, wantRendered, gotNew, wantNew)
	}
	if strings.Contains(gotRendered, fakeSecret) || strings.Contains(gotNew, fakeSecret) {
		t.Fatalf("secret leaked in diff output")
	}
}

package diff

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/internal/testutil"
	"nekocode/tools/workspace"
)

func TestToolReadsPathSources(t *testing.T) {
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "old.txt")
	newPath := filepath.Join(dir, "new.txt")
	if err := os.WriteFile(oldPath, []byte("one\ntwo\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newPath, []byte("one\nTWO\n"), 0644); err != nil {
		t.Fatal(err)
	}

	ctx := workspace.WithManager(context.Background(), workspace.New(dir, nil))
	out, err := NewTool().Execute(ctx, map[string]any{
		"old":     "path:" + oldPath,
		"new":     "path:" + newPath,
		"path":    "sample.txt",
		"context": -3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Render(), "[sample.txt#diff]") {
		t.Fatalf("missing header in %q", out.Render())
	}
	if !strings.Contains(out.Render(), "-2:two") || !strings.Contains(out.Render(), "+2:TWO") {
		t.Fatalf("missing changed lines in %q", out.Render())
	}
}

func TestComputeDiffUsesSharedContext(t *testing.T) {
	out := RenderHunks(ComputeDiff("one\ntwo\nthree\n", "one\nTWO\nthree\n", 1))
	for _, want := range []string{" 1:one", "-2:two", "+2:TWO", " 3:three"} {
		if !strings.Contains(out, want) {
			t.Fatalf("diff missing %q:\n%s", want, out)
		}
	}
}

func TestComputeDiffFindsCommonTail(t *testing.T) {
	out := RenderHunks(ComputeDiff("a\nb\nc\n", "a\nx\nb\nc\n", 1))
	if !strings.Contains(out, "+2:x") {
		t.Fatalf("diff missing insertion:\n%s", out)
	}
	if strings.Contains(out, "-2:b") || strings.Contains(out, "-3:c") {
		t.Fatalf("diff should not delete common tail:\n%s", out)
	}
}

func TestRenderTextChangeHandlesHeaderAndNoChange(t *testing.T) {
	out := RenderTextChange("old\n", "new\n", TextChangeOptions{
		Context:      DefaultContext,
		Header:       ToolHeader("write", "file.txt"),
		NoChangeText: NoChanges,
	})
	if !strings.HasPrefix(out, "[write file.txt]\n") {
		t.Fatalf("missing header:\n%s", out)
	}
	if !strings.Contains(out, "-1:old") || !strings.Contains(out, "+1:new") {
		t.Fatalf("missing diff body:\n%s", out)
	}

	out = RenderTextChange("same\n", "same\n", TextChangeOptions{NoChangeText: NoChanges})
	if out != NoChanges {
		t.Fatalf("no-change output = %q", out)
	}
}

func TestPreviewHeaders(t *testing.T) {
	if got := TagHeader("file.txt", "abc"); got != "[file.txt#abc]" {
		t.Fatalf("TagHeader() = %q", got)
	}
	if got := TagHeader("file.txt", ""); got != "[file.txt#]" {
		t.Fatalf("TagHeader() with empty tag = %q", got)
	}
	if got := ToolHeader("write", "file.txt"); got != "[write file.txt]" {
		t.Fatalf("ToolHeader() = %q", got)
	}
}

func TestDiffPreservesTerminalNewlineChanges(t *testing.T) {
	for _, tc := range []struct{ old, new string }{
		{"hello", "hello\n"}, {"hello\n", "hello"},
		{"hello", "world\n"}, {"hello\n", "world"},
		{strings.Repeat("line\n", 1100) + "last", strings.Repeat("line\n", 1100) + "last\n"},
	} {
		out := RenderTextChange(tc.old, tc.new, TextChangeOptions{Context: 3, NoChangeText: NoChanges})
		if out == NoChanges || !strings.Contains(out, "\\ No newline at end of file") || !strings.Contains(out, "+") || !strings.Contains(out, "-") {
			t.Errorf("terminal newline change lost: %q", out)
		}
	}
}

func TestDiffRejectsOversizeFileAndCancellation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "large.txt")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	// Sparse file: rejection should happen from metadata before allocating contents.
	if err := f.Truncate(64<<20 + 1); err != nil {
		testutil.Cleanup(t, f.Close)
		t.Fatal(err)
	}
	testutil.Cleanup(t, f.Close)
	ctx := workspace.WithManager(t.Context(), workspace.New(dir, nil))
	if _, err := NewTool().Execute(ctx, map[string]any{"old": "path:" + path, "new": ""}); err == nil {
		t.Error("oversize file accepted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := NewTool().Execute(cancelled, map[string]any{"old": "path:" + path, "new": ""}); err == nil {
		t.Error("cancellation ignored")
	}
}

func TestGreedyDiffContextMatchesBothInputs(t *testing.T) {
	old := make([]string, 1010)
	for i := range old {
		old[i] = fmt.Sprintf("line %d", i)
	}
	next := append([]string{"inserted"}, old...)
	next[len(next)-1] = "changed final line"
	hunks := ComputeDiff(strings.Join(old, "\n"), strings.Join(next, "\n"), 3)
	for _, hunk := range hunks {
		for _, line := range hunk.Lines {
			if line.Kind == LineCtx && (line.OldNo < 1 || line.NewNo < 1 || line.OldNo > len(old) || line.NewNo > len(next) || old[line.OldNo-1] != line.Text || next[line.NewNo-1] != line.Text) {
				t.Fatalf("context does not match both inputs: %+v", line)
			}
		}
	}
}

func TestExactDiffMergesOverlappingContext(t *testing.T) {
	for _, tc := range []struct{ gap, wantHunks int }{{4, 1}, {6, 1}, {7, 2}} {
		middle := strings.Repeat("context\n", tc.gap)
		hunks := ComputeDiff("old\n"+middle+"last\n", "new\n"+middle+"end\n", 3)
		if len(hunks) != tc.wantHunks {
			t.Errorf("gap %d: got %d hunks, want %d", tc.gap, len(hunks), tc.wantHunks)
		}
		last := 0
		for _, h := range hunks {
			for _, line := range h.Lines {
				if line.OldNo == 0 {
					continue
				}
				if line.OldNo <= last {
					t.Fatalf("gap %d: old line %d repeated", tc.gap, line.OldNo)
				}
				last = line.OldNo
			}
		}
	}
}

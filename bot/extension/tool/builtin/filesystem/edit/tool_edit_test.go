package edit

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/bot/extension/tool/builtin/filesystem/read"
	"nekocode/bot/extension/tool/runtime/execution"
	"nekocode/bot/extension/tool/runtime/workspace"
)

func TestEditRecoversWithOneTargetedRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "large.txt")
	before := strings.Repeat("unrelated\n", 600) + "old value\nsecond line\n"
	writeFile(t, path, before)
	state := execution.NewExecutionState()
	ctx := execution.WithExecutionState(editTestContext(dir), state)
	args := map[string]any{"path": path, "oldString": "old value\nsecond line", "newString": "updated"}
	edit := &EditTool{}
	checkRejection := func(reason string, start, end int, want string) {
		t.Helper()
		_, err := edit.Execute(ctx, args)
		hint := fmt.Sprintf("startLine=%d, endLine=%d", start, end)
		if err == nil || !strings.Contains(err.Error(), reason) || !strings.Contains(err.Error(), hint) {
			t.Fatalf("expected %q and %q, got %v", reason, hint, err)
		}
		if readFile(t, path) != want {
			t.Fatal("rejected edit modified the file")
		}
	}
	deliverRead := func(start, end int) {
		t.Helper()
		out, err := (&read.ReadTool{}).Execute(ctx, map[string]any{"path": path, "startLine": start, "endLine": end})
		if err != nil {
			t.Fatal(err)
		}
		state.Reads.Observe(map[string]string{out.ReadID: out.Text})
	}

	checkRejection("no current read", 601, 602, before)
	deliverRead(601, 602)
	changed := "external update\n" + before
	writeFile(t, path, changed)
	checkRejection("file changed", 602, 603, changed)
	deliverRead(602, 603)
	if _, err := edit.Execute(ctx, args); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); got != strings.Replace(changed, args["oldString"].(string), "updated", 1) {
		t.Fatal("edit did not preserve the external update")
	}
}

func TestEditV2ExactUniqueReplacement(t *testing.T) {
	td := t.TempDir()
	p := filepath.Join(td, "file.txt")
	writeFile(t, p, "one\ntwo\nthree\n")

	result, err := (&EditTool{}).Execute(editTestContext(td), map[string]any{
		"path":      p,
		"oldString": "two",
		"newString": "TWO",
	})
	if err != nil {
		t.Fatalf("edit failed: %v\n%s", err, result.Render())
	}
	if got, want := readFile(t, p), "one\nTWO\nthree\n"; got != want {
		t.Fatalf("unexpected content:\n%s", got)
	}
	if !strings.Contains(result.Render(), "-2:two") || !strings.Contains(result.Render(), "+2:TWO") {
		t.Fatalf("expected diff in result, got:\n%s", result.Render())
	}
}

func TestEditV2RejectsAmbiguousOldString(t *testing.T) {
	td := t.TempDir()
	p := filepath.Join(td, "file.txt")
	writeFile(t, p, "x\ntarget\ny\ntarget\n")

	_, err := (&EditTool{}).Execute(editTestContext(td), map[string]any{
		"path":      p,
		"oldString": "target",
		"newString": "changed",
	})
	if err == nil || !strings.Contains(err.Error(), "matched 2 times") || !strings.Contains(err.Error(), "line 2") || !strings.Contains(err.Error(), "line 4") {
		t.Fatalf("expected ambiguous match error, got %v", err)
	}
}

func TestEditV2ReplaceAllExact(t *testing.T) {
	td := t.TempDir()
	p := filepath.Join(td, "file.txt")
	writeFile(t, p, "a foo\nb foo\n")

	args := map[string]any{"path": "file.txt", "oldString": "foo", "newString": "bar", "replaceAll": true}
	if _, err := (&EditTool{}).Execute(editTestContext(td), args); err != nil {
		t.Fatalf("edit failed: %v", err)
	}
	if args["path"] != "file.txt" {
		t.Fatalf("edit modified caller's path: %v", args["path"])
	}
	if got, want := readFile(t, p), "a bar\nb bar\n"; got != want {
		t.Fatalf("unexpected content:\n%s", got)
	}
	preview := (&EditTool{}).PreviewContext(editTestContext(td), map[string]any{
		"path":       p,
		"oldString":  "bar",
		"newString":  "baz",
		"replaceAll": true,
	})
	if !strings.Contains(preview, "(2 replacements)") {
		t.Fatalf("expected replacement count in preview, got:\n%s", preview)
	}
}

func TestEditOverlappingAnchorsRequireDisambiguation(t *testing.T) {
	const content = "step\nstep\nstep\n"
	dir := t.TempDir()
	path := filepath.Join(dir, "steps.txt")
	tool := &EditTool{}
	ctx := editTestContext(dir)
	for _, anchor := range []string{"step\nstep", "\n\nstep\nstep\n\n"} {
		writeFile(t, path, content)
		args := map[string]any{"path": path, "oldString": anchor, "newString": "changed"}
		preview := tool.PreviewContext(ctx, args)
		_, err := tool.Execute(ctx, args)
		if err == nil || !strings.Contains(err.Error(), "matched 2 times") || !strings.Contains(preview, "matched 2 times") {
			t.Errorf("anchor %q: preview %q, error %v", anchor, preview, err)
		}
		if got := readFile(t, path); got != content {
			t.Errorf("ambiguous anchor %q changed the file to %q", anchor, got)
		}
	}
	writeFile(t, path, content)
	if _, err := tool.Execute(ctx, map[string]any{"path": path, "oldString": "step\nstep", "newString": "changed", "replaceAll": true}); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); got != "changed\nstep\n" {
		t.Fatalf("replaceAll result = %q", got)
	}
}

func TestReplaceAllReceiptCountsInsertedAndRemovedNewlines(t *testing.T) {
	for _, tc := range []struct{ before, old, replacement, marked string }{
		{"aXb\ncXd\n", "X", "Z\n", "*3:cZ"},
		{"aX\nb\ncX\nd\n", "X\n", "Z", "*2:cZd"},
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "lines.txt")
		writeFile(t, path, tc.before)
		out, err := (&EditTool{}).Execute(editTestContext(dir), map[string]any{
			"path": path, "oldString": tc.old, "newString": tc.replacement, "replaceAll": true,
		})
		if err != nil || !strings.Contains(out.Text, tc.marked) {
			t.Fatalf("replacement %q -> %q, want %q in receipt: %s, %v", tc.old, tc.replacement, tc.marked, out.Text, err)
		}
	}
}

func TestDeletionReceiptMarksSurvivingLines(t *testing.T) {
	for _, tc := range []struct{ name, before, old, after, receipt string }{
		{"inline", "red blue green\n", "blue ", "red green\n", "*1:red green\n"},
		{"prefix", "蓝色 green\r\n", "蓝色 ", "green\r\n", "*1:green\n"},
		{"suffix at EOF", "red blue", " blue", "red", "*1:red\n"},
		{"blanked lines", "red\nred\n", "red", "\n\n", "*1:\n*2:\n"},
		{"joined lines", "red\r\nblue\n", "\nbl", "redue\n", "*1:redue\n"},
		{"whole line after leading newline", "red\r\nblue\ngreen\n", "\nblue", "red\ngreen\n", " 1:red\n 2:green\n"},
		{"whole line", "red\nblue\ngreen\n", "blue\n", "red\ngreen\n", " 1:red\n 2:green\n"},
		{"whole final line", "red\nblue", "blue", "red\n", " 1:red\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "colors.txt")
			writeFile(t, path, tc.before)
			out, err := (&EditTool{}).Execute(editTestContext(dir), map[string]any{
				"path": path, "oldString": tc.old, "newString": "", "replaceAll": true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := readFile(t, path); got != tc.after {
				t.Errorf("file = %q, want %q", got, tc.after)
			}
			if !strings.Contains(out.Text, "\n---\n"+tc.receipt) {
				t.Errorf("receipt should contain %q, got %s", tc.receipt, out.Text)
			}
		})
	}
}

func TestEditV2LineTrimFallback(t *testing.T) {
	td := t.TempDir()
	p := filepath.Join(td, "file.txt")
	writeFile(t, p, "func main() {\n    call()\n}\n")

	result, err := (&EditTool{}).Execute(editTestContext(td), map[string]any{
		"path":      p,
		"oldString": "func main() {\ncall()\n}",
		"newString": "func main() {\n    other()\n}\n",
	})
	if err != nil {
		t.Fatalf("edit failed: %v", err)
	}
	if got, want := readFile(t, p), "func main() {\n    other()\n}\n"; got != want {
		t.Fatalf("unexpected content:\n%s", got)
	}
	if !strings.Contains(result.Render(), "matched via line-trim") {
		t.Fatalf("expected fallback note, got:\n%s", result.Render())
	}
}

func TestEditV2LineTrimFallbackPreservesTrailingLineBreak(t *testing.T) {
	td := t.TempDir()
	p := filepath.Join(td, "file.txt")
	writeFile(t, p, "before\n    call()\nafter\n")

	if _, err := (&EditTool{}).Execute(editTestContext(td), map[string]any{
		"path":      p,
		"oldString": "before\ncall()",
		"newString": "before\nother()",
	}); err != nil {
		t.Fatalf("edit failed: %v", err)
	}
	if got, want := readFile(t, p), "before\nother()\nafter\n"; got != want {
		t.Fatalf("unexpected content:\n%s", got)
	}
}

func TestEditV2PreviewIncludesStructuredPayload(t *testing.T) {
	td := t.TempDir()
	p := filepath.Join(td, "file.txt")
	writeFile(t, p, "one\ntwo\n")

	preview := (&EditTool{}).PreviewContext(editTestContext(td), map[string]any{
		"path":      p,
		"oldString": "two",
		"newString": "TWO",
	})
	if !strings.Contains(preview, structuredDiffMarker) {
		t.Fatalf("expected structured diff marker in preview, got:\n%s", preview)
	}
	if !strings.Contains(preview, "-2:two") || !strings.Contains(preview, "+2:TWO") {
		t.Fatalf("expected text diff to remain present, got:\n%s", preview)
	}
}

func TestEditV2CommitsAtomicallyWithoutBackup(t *testing.T) {
	td := t.TempDir()
	p := filepath.Join(td, "file.txt")
	writeFile(t, p, "one\ntwo\n")

	if _, err := (&EditTool{}).Execute(editTestContext(td), map[string]any{
		"path":      p,
		"oldString": "two",
		"newString": "TWO",
	}); err != nil {
		t.Fatalf("edit failed: %v", err)
	}
	if got, want := readFile(t, p), "one\nTWO\n"; got != want {
		t.Fatalf("content = %q, want %q", got, want)
	}
	entries, err := os.ReadDir(td)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".nekocode-edit-") {
			t.Fatalf("staged file was not cleaned up: %s", entry.Name())
		}
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func editTestContext(root string) context.Context {
	return workspace.WithManager(context.Background(), workspace.New(root, nil))
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestEditPreservesLocalLineEndings(t *testing.T) {
	for _, tc := range []struct {
		name, before, old, replacement, want string
		all                                  bool
	}{
		{"mixed", "head\r\ntarget\n末行\r", "target", "新值", "head\r\n新值\n末行\r", false},
		{"noop", "head\r\ntarget\n末行\r", "head\ntarget\n末行", "head\ntarget\n末行", "head\r\ntarget\n末行\r", false},
		{"added lines", "head\r\ntarget\n末行\r", "target", "one\ntwo", "head\r\none\ntwo\n末行\r", false},
		{"delete context", "a\r\nb\rc\nd", "a\nb\nc\nd", "a\nc\nd", "a\r\nc\nd", false},
		{"replace all", "a\rtarget\r\na\ntarget", "target", "one\ntwo", "a\rone\r\ntwo\r\na\none\ntwo", true},
		{"CR only", "header\rtarget", "target", "one\ntwo", "header\rone\rtwo", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "document.txt")
			writeFile(t, path, tc.before)
			out, err := (&EditTool{}).Execute(editTestContext(dir), map[string]any{
				"path": path, "oldString": tc.old, "newString": tc.replacement, "replaceAll": tc.all,
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := readFile(t, path); got != tc.want {
				t.Errorf("content = %q, want %q", got, tc.want)
			}
			if (out.ChangedPath != "") != (tc.want != tc.before) {
				t.Errorf("ChangedPath = %q", out.ChangedPath)
			}
		})
	}
}

func TestEditNoChangePreservesFileIdentity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "target.txt")
	alias := filepath.Join(dir, "alias.txt")
	writeFile(t, path, "word\n")
	if err := os.Link(path, alias); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	out, err := (&EditTool{}).Execute(editTestContext(dir), map[string]any{"path": path, "oldString": "word", "newString": "word"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.Stat(alias)
	if err != nil {
		t.Fatal(err)
	}
	if out.ChangedPath != "" || !os.SameFile(a, b) {
		t.Fatalf("unchanged edit replaced the target, ChangedPath = %q", out.ChangedPath)
	}
}

func TestEditRejectsChangesToHardLinkedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "target.txt")
	alias := filepath.Join(dir, "alias.txt")
	writeFile(t, path, "original")
	if err := os.Link(path, alias); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	_, err := (&EditTool{}).Execute(editTestContext(dir), map[string]any{"path": path, "oldString": "original", "newString": "changed"})
	if err == nil || !strings.Contains(err.Error(), "hard links") {
		t.Fatalf("expected a hard-link error, got %v", err)
	}
	if target, alternate := readFile(t, path), readFile(t, alias); target != "original" || target != alternate {
		t.Fatalf("target = %q, alias = %q", target, alternate)
	}
}

func TestEditPreservesAdjacentMixedLineEndings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mixed.txt")
	writeFile(t, path, "a\rb\nc\r\nend")
	_, err := (&EditTool{}).Execute(editTestContext(dir), map[string]any{"path": path, "oldString": "b", "newString": ""})
	if err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); got != "a\r\n\nc\r\nend" {
		t.Fatalf("unexpected line endings after deletion: %q", got)
	}
}

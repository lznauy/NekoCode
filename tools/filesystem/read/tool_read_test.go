package read

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/internal/testutil"
	"nekocode/tools/execution"
	fstestutil "nekocode/tools/filesystem/testutil"
	"nekocode/tools/toolutil"
	"nekocode/tools/workspace"
)

func TestReadTool(t *testing.T) {
	td := fstestutil.SetupTemp(t)
	r := &ReadTool{}
	p := filepath.Join(td, "a.go")

	_, err := r.Execute(context.Background(), nil)
	if err == nil {
		t.Error("expected error for missing path")
	}

	out, err := r.Execute(fstestutil.Context(td), map[string]any{
		"path": p, "startLine": float64(1), "endLine": float64(5),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.Render() == "" {
		t.Error("empty output")
	}
}

func TestMissingFileSuggestionsRequireDirectoryAccess(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "draft.txt")
	if err := os.WriteFile(filepath.Join(dir, "draft.txt.bak"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	manager := workspace.New(t.TempDir(), []workspace.Root{{Path: path, Access: workspace.AccessReadOnly, FileOnly: true}})
	for _, test := range []struct {
		name    string
		ctx     context.Context
		suggest bool
	}{
		{"file only", workspace.WithManager(t.Context(), manager), false},
		{"directory", fstestutil.Context(dir), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := (&ReadTool{}).Execute(test.ctx, map[string]any{"path": path})
			if err == nil || !strings.Contains(err.Error(), "File not found") || strings.Contains(err.Error(), "draft.txt.bak") != test.suggest {
				t.Fatalf("unexpected missing-file hint: %v", err)
			}
		})
	}
}

func TestReadSuggestsCaseAndUnicodeFilenameCorrections(t *testing.T) {
	for _, tc := range []struct{ actual, requested string }{{"Notes.md", "notes.md"}, {"操作记录.txt", "操作日志.txt"}} {
		t.Run(tc.actual, func(t *testing.T) {
			dir := t.TempDir()
			actual := filepath.Join(dir, tc.actual)
			if err := os.WriteFile(actual, nil, 0600); err != nil {
				t.Fatal(err)
			}
			requested := filepath.Join(dir, tc.requested)
			if _, err := os.Stat(requested); err == nil {
				t.Skip("filesystem resolves this spelling directly")
			}
			_, err := (&ReadTool{}).Execute(fstestutil.Context(dir), map[string]any{"path": requested})
			if err == nil || !strings.Contains(err.Error(), actual) {
				t.Fatalf("missing suggestion for %s: %v", actual, err)
			}
		})
	}
}

func TestReadUTF8AcrossBinarySampleBoundary(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "utf8.txt")
	text := strings.Repeat("a", 65535) + "中\n"
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := (&ReadTool{}).Execute(fstestutil.Context(root), map[string]any{"path": path, "startLine": float64(1), "endLine": float64(1)})
	if err != nil || !strings.Contains(out.Render(), "中") {
		t.Fatalf("valid UTF-8 rejected: %v", err)
	}
	for _, data := range [][]byte{[]byte("abc\x00"), []byte("abc\xff"), []byte("abc\xe4\xb8")} {
		if !isBinary(data) {
			t.Errorf("invalid text accepted: %x", data)
		}
	}
}

func TestReadToolIncludesContentHashTag(t *testing.T) {
	td := fstestutil.SetupTemp(t)
	r := &ReadTool{}
	p := filepath.Join(td, "a.go")
	state := execution.NewExecutionState()
	ctx := execution.WithExecutionState(fstestutil.Context(td), state)

	out, err := r.Execute(ctx, map[string]any{
		"path": p, "startLine": float64(1), "endLine": float64(5),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	tag := toolutil.ComputeFileHash("package main\n\nfunc main() {}\n")
	if !strings.Contains(out.Text, "["+p+"#"+tag+"]") {
		t.Fatalf("expected content hash tag %s in read output:\n%s", tag, out.Text)
	}
}

func TestReadToolDoesNotEmitEditViewMetadata(t *testing.T) {
	td := fstestutil.SetupTemp(t)
	r := &ReadTool{}
	p := filepath.Join(td, "a.go")

	out, err := r.Execute(fstestutil.Context(td), map[string]any{
		"path": p, "startLine": float64(1), "endLine": float64(3),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(out.Render(), "\nVIEW rev=") || strings.Contains(out.Render(), " window=W") {
		t.Fatalf("did not expect VIEW metadata in read output, got:\n%s", out.Render())
	}
	if !strings.Contains(out.Render(), "[") || !strings.Contains(out.Render(), "#") || !strings.Contains(out.Render(), "1:package main") {
		t.Fatalf("expected tag header and line output, got:\n%s", out.Render())
	}
}

func TestReadRejectsOversizedTextBeforeAllocating(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "large.txt")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(maxReadFileBytes + 1); err != nil {
		testutil.Cleanup(t, file.Close)
		t.Fatal(err)
	}
	testutil.Cleanup(t, file.Close)
	if _, err := (&ReadTool{}).Execute(fstestutil.Context(dir), map[string]any{"path": path, "startLine": float64(1), "endLine": float64(1)}); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("oversized text accepted: %v", err)
	}
}

package tools_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"nekocode/internal/secrets"
	"nekocode/tools/diff"
	"nekocode/tools/execution"
	"nekocode/tools/filesystem/edit"
	"nekocode/tools/filesystem/read"
	"nekocode/tools/filesystem/search"
	"nekocode/tools/toolutil"
	"nekocode/tools/workspace"
)

func repoRoot(b *testing.B) string {
	b.Helper()
	wd, err := os.Getwd()
	if err != nil {
		b.Fatal(err)
	}
	return filepath.Dir(wd)
}

func makeRealisticGoFile(lines int) string {
	var sb strings.Builder
	sb.WriteString("package perfcase\n\nimport (\n\t\"context\"\n\t\"fmt\"\n)\n\n")
	for i := 0; i < lines/5; i++ {
		fmt.Fprintf(&sb, "// Handler%d processes real request batch %d.\n", i, i)
		fmt.Fprintf(&sb, "func Handler%d(ctx context.Context, input string) (string, error) {\n", i)
		fmt.Fprintf(&sb, "\tif ctx.Err() != nil {\n\t\treturn \"\", ctx.Err()\n\t}\n")
		fmt.Fprintf(&sb, "\treturn fmt.Sprintf(\"handled-%%d:%%s\", %d, input), nil\n}\n\n", i)
	}
	return sb.String()
}

func BenchmarkRealDiffLargeFileSmallEdit(b *testing.B) {
	for _, lines := range []int{600, 1000, 3000} {
		b.Run(fmt.Sprintf("lines=%d", lines), func(b *testing.B) {
			oldText := makeRealisticGoFile(lines)
			target := fmt.Sprintf("func Handler%d(ctx context.Context, input string) (string, error) {", lines/10)
			newText := strings.Replace(oldText, target, target+"\n\t// added telemetry trace\n\t_ = input", 1)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				out := diff.RenderTextChange(oldText, newText, diff.TextChangeOptions{
					Context:      diff.DefaultContext,
					Header:       diff.TagHeader("server.go", "diff"),
					NoChangeText: diff.NoChanges,
				})
				if out == "" {
					b.Fatal("empty diff")
				}
			}
		})
	}
}

func BenchmarkRealEditPreviewAndExecute(b *testing.B) {
	// Register a couple of dummy credentials to activate the real secret redaction path.
	secrets.Register("sk-nekocode-bench-secret-token-1234567890", "ghp_nekocodeBenchSecretTokenABCDEF123456")

	dir := b.TempDir()
	path := filepath.Join(dir, "service.go")
	orig := makeRealisticGoFile(1200)
	oldStr := "func Handler120(ctx context.Context, input string) (string, error) {\n\tif ctx.Err() != nil {"
	newStr := "func Handler120(ctx context.Context, input string) (string, error) {\n\t// traced edit\n\tif ctx.Err() != nil {"

	mgr := workspace.New(dir, nil)
	tool := &edit.EditTool{}
	reader := &read.ReadTool{}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		b.StopTimer()
		if err := os.WriteFile(path, []byte(orig), 0644); err != nil {
			b.Fatal(err)
		}
		state := execution.NewExecutionState()
		ctx := execution.WithExecutionState(workspace.WithManager(context.Background(), mgr), state)
		readOut, err := reader.Execute(ctx, map[string]any{"path": path, "startLine": 1, "endLine": 500})
		if err != nil {
			b.Fatal(err)
		}
		state.Reads.Observe(map[string]string{readOut.ReadID: readOut.Text})
		args := map[string]any{"path": path, "oldString": oldStr, "newString": newStr}
		b.StartTimer()

		_ = tool.PreviewContext(ctx, args)
		if _, err := tool.Execute(ctx, args); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRealReadCachedSequential(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "large.go")
	if err := os.WriteFile(path, []byte(makeRealisticGoFile(2000)), 0644); err != nil {
		b.Fatal(err)
	}
	mgr := workspace.New(dir, nil)
	state := execution.NewExecutionState()
	ctx := execution.WithExecutionState(workspace.WithManager(context.Background(), mgr), state)
	reader := &read.ReadTool{}
	// Warm up cache.
	if _, err := reader.Execute(ctx, map[string]any{"path": path, "startLine": 1, "endLine": 200}); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	i := 0
	for b.Loop() {
		start := (i%8)*200 + 1
		if _, err := reader.Execute(ctx, map[string]any{"path": path, "startLine": start, "endLine": start + 199}); err != nil {
			b.Fatal(err)
		}
		i++
	}
}

func BenchmarkRealReadCachedParallel(b *testing.B) {
	dir := b.TempDir()
	path := filepath.Join(dir, "large.go")
	if err := os.WriteFile(path, []byte(makeRealisticGoFile(2000)), 0644); err != nil {
		b.Fatal(err)
	}
	mgr := workspace.New(dir, nil)
	state := execution.NewExecutionState()
	ctx := execution.WithExecutionState(workspace.WithManager(context.Background(), mgr), state)
	reader := &read.ReadTool{}
	if _, err := reader.Execute(ctx, map[string]any{"path": path, "startLine": 1, "endLine": 200}); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		var wg sync.WaitGroup
		for w := 0; w < 8; w++ {
			start := w*200 + 1
			wg.Add(1)
			go func(s int) {
				defer wg.Done()
				if _, err := reader.Execute(ctx, map[string]any{"path": path, "startLine": s, "endLine": s + 199}); err != nil {
					b.Error(err)
				}
			}(start)
		}
		wg.Wait()
	}
}

func BenchmarkRealGlobRepo(b *testing.B) {
	root := repoRoot(b)
	ctx := workspace.WithManager(context.Background(), workspace.New(root, nil))
	tool := &search.GlobTool{}

	for _, pattern := range []string{"tools/**/*.go", "**/*.go"} {
		b.Run(pattern, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				out, err := tool.Execute(ctx, map[string]any{"pattern": pattern, "path": root})
				if err != nil || out.Text == "" {
					b.Fatalf("glob failed: %v", err)
				}
			}
		})
	}
}

func BenchmarkRealGrepRepo(b *testing.B) {
	root := repoRoot(b)
	ctx := workspace.WithManager(context.Background(), workspace.New(root, nil))
	tool := &search.GrepTool{}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out, err := tool.Execute(ctx, map[string]any{
			"pattern": "ExecutionMode",
			"path":    filepath.Join(root, "tools"),
			"glob":    "*.go",
		})
		if err != nil || out.Text == "" {
			b.Fatalf("grep failed: %v", err)
		}
	}
}

func BenchmarkRealToolutilAndSecrets(b *testing.B) {
	secrets.Register("sk-nekocode-bench-secret-token-1234567890", "ghp_nekocodeBenchSecretTokenABCDEF123456")
	sample := makeRealisticGoFile(3000)

	b.Run("ComputeFileHash", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if toolutil.ComputeFileHash(sample) == "" {
				b.Fatal("empty hash")
			}
		}
	})
	b.Run("NormalizeText", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if len(toolutil.NormalizeText(sample)) == 0 {
				b.Fatal("empty")
			}
		}
	})
	b.Run("RedactPreservingLines_NoHit", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if len(secrets.RedactPreservingLines(sample)) == 0 {
				b.Fatal("empty")
			}
		}
	})
}

package read_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"nekocode/tools/execution"
	"nekocode/tools/filesystem/edit"
	"nekocode/tools/filesystem/read"
	"nekocode/tools/filesystem/testutil"
	"nekocode/tools/toolutil"
)

func TestConcurrentReadAndEditPreserveTagConsistency(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shared.txt")
	initial := "header\nvalue=0\nfooter\n"
	if err := os.WriteFile(path, []byte(initial), 0644); err != nil {
		t.Fatal(err)
	}

	ctx := execution.WithExecutionState(testutil.Context(dir), execution.NewExecutionState())
	readTool := &read.ReadTool{}
	editTool := &edit.EditTool{}

	// Seed initial read evidence for EditTool.
	out, err := readTool.Execute(ctx, map[string]any{"path": path})
	if err != nil {
		t.Fatalf("seed read: %v", err)
	}
	if !strings.Contains(out.Text, toolutil.ComputeFileHash(initial)) {
		t.Fatalf("unexpected initial tag: %s", out.Text)
	}
	execution.FileReadsFromContext(ctx).Observe(map[string]string{out.ReadID: out.Text})

	// Run parallel readers while a writer applies sequential edits.
	const edits = 15
	stop := make(chan struct{})
	var stopOnce sync.Once
	stopReaders := func() {
		stopOnce.Do(func() { close(stop) })
	}
	var readersWG sync.WaitGroup
	defer func() {
		stopReaders()
		readersWG.Wait()
	}()
	for range 6 {
		readersWG.Add(1)
		go func() {
			defer readersWG.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				res, err := readTool.Execute(ctx, map[string]any{"path": path})
				if err != nil {
					t.Errorf("concurrent read failed: %v", err)
					return
				}
				// Header tag must always match the actual lines returned in the same output.
				lines := strings.Split(res.Text, "\n")
				if len(lines) < 4 {
					t.Errorf("truncated read output: %q", res.Text)
					return
				}
				header := lines[0]
				var body strings.Builder
				for _, l := range lines[1:] {
					_, after, ok := strings.Cut(l, ":")
					if !ok {
						t.Errorf("malformed line %q", l)
						return
					}
					body.WriteString(after)
					body.WriteByte('\n')
				}
				wantTag := toolutil.ComputeFileHash(body.String())
				if !strings.Contains(header, "#"+wantTag+"]") {
					t.Errorf("stale tag in header %q for body %q (want #%s)", header, body.String(), wantTag)
					return
				}
			}
		}()
	}

	for i := range edits {
		// Refresh read evidence under current file version before each edit.
		preOut, err := readTool.Execute(ctx, map[string]any{"path": path})
		if err != nil {
			t.Fatalf("pre-edit read %d: %v", i, err)
		}
		execution.FileReadsFromContext(ctx).Observe(map[string]string{preOut.ReadID: preOut.Text})
		oldStr := fmt.Sprintf("value=%d", i)
		newStr := fmt.Sprintf("value=%d", i+1)
		if _, err := editTool.Execute(ctx, map[string]any{
			"path":      path,
			"oldString": oldStr,
			"newString": newStr,
		}); err != nil {
			t.Fatalf("edit %d: %v", i, err)
		}
	}
	stopReaders()
	readersWG.Wait()

	finalOut, err := readTool.Execute(ctx, map[string]any{"path": path})
	if err != nil {
		t.Fatalf("final read: %v", err)
	}
	wantFinal := fmt.Sprintf("header\nvalue=%d\nfooter\n", edits)
	wantTag := toolutil.ComputeFileHash(wantFinal)
	if !strings.Contains(finalOut.Text, "#"+wantTag+"]") || !strings.Contains(finalOut.Text, fmt.Sprintf("value=%d", edits)) {
		t.Fatalf("final read mismatch: %q (want tag %s)", finalOut.Text, wantTag)
	}
}

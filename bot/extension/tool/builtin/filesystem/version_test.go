package filesystem_test

import (
	"nekocode/bot/extension/tool/builtin/filesystem/edit"
	"nekocode/bot/extension/tool/builtin/filesystem/read"
	textutil "nekocode/util/text"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/bot/extension/tool/builtin/filesystem/testutil"
	"nekocode/bot/extension/tool/builtin/filesystem/write"
	"nekocode/bot/extension/tool/runtime/execution"
)

func TestManagedWriteRequiresDeliveredRead(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "file.txt")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := execution.WithExecutionState(testutil.Context(root), execution.NewExecutionState())
	if _, err := (&write.WriteTool{}).Execute(ctx, map[string]any{"path": path, "content": "overwrite"}); err == nil {
		t.Fatal("managed write overwrote an existing file without a delivered read")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "original" {
		t.Fatalf("rejected write changed original: %q, %v", data, err)
	}
}

func TestManagedReadWriteVersion(t *testing.T) {
	for _, operation := range []string{"write", "edit"} {
		t.Run(operation, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "file.txt")
			if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
				t.Fatal(err)
			}
			state := execution.NewExecutionState()
			ctx := execution.WithExecutionState(testutil.Context(root), state)
			mutate := func() error {
				if operation == "write" {
					_, err := (&write.WriteTool{}).Execute(ctx, map[string]any{"path": path, "content": "after"})
					return err
				}
				_, err := (&edit.EditTool{}).Execute(ctx, map[string]any{"path": path, "oldString": "before", "newString": "after"})
				return err
			}
			readFile := func() {
				state.Reads.Observe(nil)
				out, err := (&read.ReadTool{}).Execute(ctx, map[string]any{"path": path, "startLine": float64(1), "endLine": float64(10)})
				if err != nil {
					t.Fatal(err)
				}
				if mutate() == nil {
					t.Fatal("undelivered read authorized mutation")
				}
				state.Reads.Observe(map[string]string{out.ReadID: textutil.NormalizeTerminalOutput(out.Render())})
			}
			readFile()
			info, _ := os.Stat(path)
			if err := os.WriteFile(path, []byte("BEFORE"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
			if mutate() == nil {
				t.Fatal("same size/mtime external change was overwritten")
			}
			if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
				t.Fatal(err)
			}
			readFile()
			if err := mutate(); err != nil {
				t.Fatal(err)
			}
			if err := state.Reads.Check(path, []byte("after")); err == nil {
				t.Fatal("mutation retained read authority")
			}
		})
	}
}

func TestReadRejectsStaleCacheWithUnchangedMetadata(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "file.txt")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := execution.WithExecutionState(testutil.Context(root), execution.NewExecutionState())
	args := map[string]any{"path": path, "startLine": float64(1), "endLine": float64(10)}
	if _, err := (&read.ReadTool{}).Execute(ctx, args); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	if err := os.WriteFile(path, []byte("AFTER!"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	out, err := (&read.ReadTool{}).Execute(ctx, args)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Text, "1:AFTER!") || strings.Contains(out.Text, "1:before") {
		t.Fatalf("read returned stale preview: %s", out.Text)
	}
}

func TestConcurrentActorsCannotBothWriteReadVersion(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "file.txt")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, content := range []string{"actor-a", "actor-b"} {
		state := execution.NewExecutionState()
		ctx := execution.WithExecutionState(testutil.Context(root), state)
		out, err := (&read.ReadTool{}).Execute(ctx, map[string]any{"path": path, "startLine": float64(1), "endLine": float64(10)})
		if err != nil {
			t.Fatal(err)
		}
		state.Reads.Observe(map[string]string{out.ReadID: textutil.NormalizeTerminalOutput(out.Render())})
		go func() {
			<-start
			_, err := (&write.WriteTool{}).Execute(ctx, map[string]any{"path": path, "content": content})
			results <- err
		}()
	}
	close(start)
	successes := 0
	for i := 0; i < 2; i++ {
		if <-results == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent mutations succeeded %d times", successes)
	}
}

func TestManagedWriteCreatesNewFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "new", "file.txt")
	ctx := execution.WithExecutionState(testutil.Context(root), execution.NewExecutionState())
	if _, err := (&write.WriteTool{}).Execute(ctx, map[string]any{"path": path, "content": "created"}); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "created" {
		t.Fatalf("created file = %q, %v", data, err)
	}
}

// A retried edit must use the most recent observation delivered to this actor,
// even while earlier reads are still in its conversation.
func TestRereadAfterAnotherActorDeletesFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "draft.txt")
	state := execution.NewExecutionState()
	ctx := execution.WithExecutionState(testutil.Context(root), state)
	args := map[string]any{"path": path}
	set := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	change := func() error {
		_, err := (&write.WriteTool{}).Execute(ctx, map[string]any{"path": path, "content": "replacement"})
		return err
	}
	set("initial")
	first, err := (&read.ReadTool{}).Execute(ctx, args)
	if err != nil {
		t.Fatal(err)
	}
	delivered := map[string]string{first.ReadID: first.Render()}
	state.Reads.Observe(delivered)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := change(); err == nil {
		t.Fatal("recreated file using stale read")
	}
	missing, err := (&read.ReadTool{}).Execute(ctx, args)
	if err != nil || missing.ReadID == "" {
		t.Fatalf("reread did not report observed absence: %+v, %v", missing, err)
	}
	if err := change(); err == nil {
		t.Fatal("undelivered reread authorized recreation")
	}
	delivered[missing.ReadID] = missing.Render()
	state.Reads.Observe(delivered)
	set("initial")
	if err := change(); err == nil {
		t.Fatal("replaced reappearing file using an older read")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := change(); err != nil {
		t.Fatalf("could not recreate after observing absence: %v", err)
	}
}

func TestWriteChecksLatestDeliveredVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	var reads execution.ReadEvidence
	first := reads.Record(path, []byte("first"), "first")
	second := reads.Record(path, []byte("second"), "second")
	reads.Observe(map[string]string{first: "first", second: "second"})
	if err := reads.Check(path, []byte("first")); err == nil {
		t.Fatal("accepted an older version after a newer read was delivered")
	}
	if err := reads.Check(path, []byte("second")); err != nil {
		t.Fatal(err)
	}
}

func TestMediaReadRequiresConfirmationBeforeRecreation(t *testing.T) {
	for name, data := range map[string]string{"notes.pdf": "%PDF-1.4", "image.gif": "GIF89a\x01\x00\x01\x00\x00\x00\x00"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, name)
			state := execution.NewExecutionState()
			ctx := execution.WithExecutionState(testutil.Context(dir), state)
			readMedia := func() string {
				t.Helper()
				out, err := (&read.ReadTool{}).Execute(ctx, map[string]any{"path": path})
				if err != nil {
					t.Fatal(err)
				}
				state.Reads.Observe(map[string]string{out.ReadID: out.Render()})
				return out.ReadID
			}
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			if id := readMedia(); id != "" {
				t.Fatal("metadata granted a content receipt")
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			args := map[string]any{"path": path, "content": "replacement"}
			if _, err := (&write.WriteTool{}).Execute(ctx, args); err == nil {
				t.Fatal("recreated media without confirming absence")
			}
			if id := readMedia(); id == "" {
				t.Fatal("missing media did not produce an absence receipt")
			}
			if _, err := (&write.WriteTool{}).Execute(ctx, args); err != nil {
				t.Fatal(err)
			}
		})
	}
}

package runner_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tools "nekocode/bot/extension/tool"
	"nekocode/bot/extension/tool/builtin/filesystem/read"
	"nekocode/bot/extension/tool/builtin/filesystem/write"
	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/extension/tool/runtime/runner"
	"nekocode/util/filelock"
)

func TestFileToolsAcrossProcesses(t *testing.T) {
	const fixture = "NEKOCODE_TEST_CONCURRENT_FILE_TOOLS"
	root := os.Getenv(fixture)
	child := root != ""
	if !child {
		root = t.TempDir()
		t.Setenv(fixture, root)
	}
	home := filepath.Join(root, "home")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := filepath.Join(root, "shared.txt")
	registry := tools.New(&read.ReadTool{}, &write.WriteTool{})
	registry.Workspace().Configure(root, nil)
	e := runner.NewExecutor(registry)
	call := func(ctx context.Context, name, target, content string) core.ToolCallResult {
		args := map[string]any{"path": target}
		if name == "write" {
			args["content"] = content
		}
		return e.ExecuteBatch(ctx, []core.ToolCallItem{{ID: name, Name: name, Args: args}})[0]
	}
	if child {
		// The parent holds the shared target while this process writes its sibling.
		other := filepath.Join(root, "other.txt")
		if res := call(t.Context(), "write", other, "independent"); res.Error != "" {
			t.Fatal(res.Error)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
		defer cancel()
		if res := call(ctx, "write", path, "contended"); res.Error == "" || ctx.Err() == nil {
			t.Fatalf("target lock not respected: %+v", res)
		}
		if err := os.WriteFile(filepath.Join(root, "ready"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		if res := call(t.Context(), "read", path, ""); res.Error != "" {
			t.Fatal(res.Error)
		} else {
			e.ExecutionState().Reads.Observe(map[string]string{res.ReadID: res.Output})
		}
		if res := call(t.Context(), "write", path, "child"); res.Error != "" {
			t.Fatal(res.Error)
		}
		return
	}
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	res := call(t.Context(), "read", path, "")
	if res.Error != "" || res.ReadID == "" {
		t.Fatalf("read: %+v", res)
	}
	e.ExecutionState().Reads.Observe(map[string]string{res.ReadID: res.Output})
	unlock, err := filelock.LockToolPath(t.Context(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFileToolsAcrossProcesses$")
	done := make(chan error, 1)
	go func() {
		data, err := cmd.CombinedOutput()
		if err != nil {
			err = fmt.Errorf("%w: %s", err, data)
		}
		done <- err
	}()
	for {
		if _, err := os.Stat(filepath.Join(root, "ready")); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("child exited before contention check: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if res := call(t.Context(), "write", path, "stale parent"); !strings.Contains(res.Error, "changed since") {
		t.Fatalf("stale edit: %+v", res)
	}
	if res := call(t.Context(), "write", filepath.Join(root, "other.txt"), "second creator"); !strings.Contains(res.Error, "no current read") {
		t.Fatalf("concurrent creation overwrote existing file: %+v", res)
	}
	if data, err := os.ReadFile(filepath.Join(root, "other.txt")); err != nil || string(data) != "independent" {
		t.Fatalf("sibling write lost: %q %v", data, err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "child" {
		t.Fatalf("child edit lost: %q, %v", data, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if res := call(t.Context(), "write", path, "stale recreation"); !strings.Contains(res.Error, "removed since") {
		t.Fatalf("stale recreation: %+v", res)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("deleted file recreated: %v", err)
	}
	missing := call(t.Context(), "read", path, "")
	if missing.Error != "" || missing.ReadID == "" {
		t.Fatalf("reread of deleted file: %+v", missing)
	}
	e.ExecutionState().Reads.Observe(map[string]string{res.ReadID: res.Output, missing.ReadID: missing.Output})
	if recreated := call(t.Context(), "write", path, "new draft"); recreated.Error != "" {
		t.Fatal(recreated.Error)
	}
}

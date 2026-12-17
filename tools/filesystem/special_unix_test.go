//go:build unix

package filesystem_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"nekocode/internal/fs"
	"nekocode/internal/testutil"
	"nekocode/tools/core"
	"nekocode/tools/execution"
	"nekocode/tools/filesystem/edit"
	"nekocode/tools/filesystem/search"
	fstestutil "nekocode/tools/filesystem/testutil"
	"nekocode/tools/filesystem/write"
)

func TestMutationAndPreviewRejectNamedPipe(t *testing.T) {
	type mutation interface {
		Execute(context.Context, map[string]any) (core.ToolOutput, error)
		PreviewContext(context.Context, map[string]any) string
	}
	for name, tool := range map[string]mutation{"edit": &edit.EditTool{}, "write": &write.WriteTool{}} {
		for _, preview := range []bool{false, true} {
			label := name
			if preview {
				label += " preview"
			}
			t.Run(label, func(t *testing.T) {
				dir := t.TempDir()
				path := filepath.Join(dir, "pipe")
				if err := unix.Mkfifo(path, 0600); err != nil {
					t.Fatal(err)
				}
				// Keep the FIFO open until a failed implementation can unwind.
				peer, err := os.OpenFile(path, os.O_RDWR|unix.O_NONBLOCK, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer testutil.Cleanup(t, peer.Close)
				ctx := execution.WithExecutionState(fstestutil.Context(dir), execution.NewExecutionState())
				args := map[string]any{"path": path, "content": "new", "oldString": "old", "newString": "new"}
				done := make(chan error, 1)
				go func() {
					if preview {
						tool.PreviewContext(ctx, args)
						done <- nil
						return
					}
					_, err := tool.Execute(ctx, args)
					done <- err
				}()
				select {
				case err := <-done:
					if !preview && !errors.Is(err, fs.ErrNotRegular) {
						t.Fatalf("expected non-regular file error, got %v", err)
					}
				case <-time.After(time.Second):
					testutil.Cleanup(t, peer.Close)
					t.Fatal("file tool waited for pipe input")
				}
			})
		}
	}
}

func TestGlobSkipsPipesInDirectoryPositions(t *testing.T) {
	root := t.TempDir()
	pipe := filepath.Join(root, "pipe")
	if err := unix.Mkfifo(pipe, 0600); err != nil {
		t.Fatal(err)
	}
	for _, base := range []string{root, pipe} {
		ctx := fstestutil.Context(root)
		done := make(chan error, 1)
		go func() {
			out, err := (&search.GlobTool{}).Execute(ctx, map[string]any{"path": base, "pattern": "*/*.go"})
			if base == root && err == nil && out.Text != "No matching files found" {
				err = errors.New("unexpected glob result")
			}
			done <- err
		}()
		select {
		case err := <-done:
			if (base == root) != (err == nil) {
				t.Errorf("base %s: %v", base, err)
			}
		case <-time.After(time.Second):
			fd, err := unix.Open(pipe, unix.O_WRONLY|unix.O_NONBLOCK, 0)
			if err == nil {
				testutil.Check(t, unix.Close(fd))
				t.Logf("worker returned after timeout: %v", <-done)
			}
			t.Errorf("glob waited on a pipe under %s", base)
		}
	}
}

func TestGrepRejectsExplicitPipe(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "events")
	if err := unix.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(fstestutil.Context(root), time.Second)
	defer cancel()
	_, err := (&search.GrepTool{}).Execute(ctx, map[string]any{"path": path, "pattern": "needle"})
	if !errors.Is(err, fs.ErrNotRegular) {
		t.Fatalf("expected prompt rejection of pipe input, got %v", err)
	}
}

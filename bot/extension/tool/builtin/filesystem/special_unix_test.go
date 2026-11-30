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

	"nekocode/bot/extension/tool/builtin/filesystem/edit"
	"nekocode/bot/extension/tool/builtin/filesystem/testutil"
	"nekocode/bot/extension/tool/builtin/filesystem/write"
	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/extension/tool/runtime/execution"
	"nekocode/util/fs"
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
				defer peer.Close()
				ctx := execution.WithExecutionState(testutil.Context(dir), execution.NewExecutionState())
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
					peer.Close()
					t.Fatal("file tool waited for pipe input")
				}
			})
		}
	}
}

package filesystem_test

import (
	"context"
	"errors"
	"testing"

	"nekocode/tools/core"
	"nekocode/tools/filesystem/list"
	"nekocode/tools/filesystem/testutil"
	"nekocode/tools/filesystem/tree"
)

func TestDirectoryToolsHonorCancellation(t *testing.T) {
	root := testutil.SetupTemp(t)
	ctx, cancel := context.WithCancel(testutil.Context(root))
	cancel()
	for _, tool := range []core.Tool{&list.ListTool{}, &tree.TreeTool{}} {
		t.Run(tool.Name(), func(t *testing.T) {
			out, err := tool.Execute(ctx, map[string]any{"path": root})
			if !errors.Is(err, context.Canceled) || out.Text != "" {
				t.Fatalf("cancelled listing returned %q, %v", out.Text, err)
			}
		})
	}
}

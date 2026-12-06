package filesystem_test

import (
	"context"
	"errors"
	"testing"

	"nekocode/bot/extension/tool/builtin/filesystem/list"
	"nekocode/bot/extension/tool/builtin/filesystem/testutil"
	"nekocode/bot/extension/tool/builtin/filesystem/tree"
	"nekocode/bot/extension/tool/runtime/core"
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

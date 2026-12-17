package catalog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/internal/testutil"
	"nekocode/tools/workspace"
)

func TestDelegatedSearchSeparatesSharedProjectsFromPrivateStorage(t *testing.T) {
	common := t.TempDir()
	project, outputs := filepath.Join(common, "project"), filepath.Join(common, "private")
	own := filepath.Join(outputs, "subagents", "review")
	for _, dir := range []string{project, own} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(project, "ordinary.txt"), []byte("project contents"), 0600); err != nil {
		t.Fatal(err)
	}
	parent := workspace.New(common, nil)
	manager, err := parent.Delegate("review", own, outputs)
	if err != nil {
		t.Fatal(err)
	}
	box := NewToolboxWithConfig(ToolboxConfig{Workspace: manager})
	defer testutil.Cleanup(t, box.Close)
	ctx := workspace.WithManager(t.Context(), manager)
	for _, name := range []string{"list", "tree", "glob", "grep", "index"} {
		t.Run(name, func(t *testing.T) {
			tool, err := box.Registry.Get(name)
			if err != nil {
				t.Fatal(err)
			}
			args := map[string]any{"path": common}
			switch name {
			case "grep":
				args["pattern"] = "contents"
			case "glob":
				args["pattern"] = "*.txt"
			case "index":
				args["query"] = "skeleton"
			}
			if _, err := tool.Execute(ctx, args); err == nil || !strings.Contains(err.Error(), "private session storage") {
				t.Fatalf("cross-storage traversal should be refused: %v", err)
			}
			if name == "index" {
				return
			} // Index always operates on the workspace root.
			args["path"] = project
			out, err := tool.Execute(ctx, args)
			if err != nil || !strings.Contains(out.Text, "ordinary.txt") {
				t.Fatalf("shared project traversal: %+v %v", out, err)
			}
		})
	}
}

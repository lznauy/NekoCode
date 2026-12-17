package command

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/internal/testutil"
	tools "nekocode/tools"
	index "nekocode/tools/index"
	"nekocode/tools/workspace"
)

func TestIndexCommandMenu(t *testing.T) {
	h := New(Deps{})
	menu, ok := h.Menu(t.Context(), "/index")
	if !ok || len(menu.Items) != 2 {
		t.Fatalf("index menu = %+v, %v", menu, ok)
	}
	if menu.Items[0].Value != "/index status" || !menu.Items[0].Submit ||
		menu.Items[1].Value != "/index rebuild" || !menu.Items[1].Submit {
		t.Fatalf("index menu items = %+v", menu.Items)
	}
	if _, ok := h.Menu(t.Context(), "/index status"); ok {
		t.Fatal("direct index action unexpectedly opened a menu")
	}
}

func TestIndexCommand(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example\n"), 0644); err != nil {
		t.Fatal(err)
	}
	tool := index.NewIndexTool()
	defer testutil.Cleanup(t, tool.Close)
	registry := tools.New(tool)
	registry.SetWorkspace(workspace.New(root, nil))
	h := New(Deps{ToolRegistry: registry})
	for input, want := range map[string]string{"/index": "Files: 0", "/index status": "Watcher: running", "/index rebuild": "Index rebuilt.", "/index invalid": "Usage:", "/index status extra": "Usage:"} {
		got := commandText(t, t.Context(), h.Parse(input))
		if !strings.Contains(got, want) {
			t.Fatalf("%s: %s", input, got)
		}
	}
	if cmd := h.Parse("/index rebuild"); !cmd.Registered() || cmd.Local() {
		t.Fatal("rebuild must not run during a task")
	}
	h = New(Deps{})
	got := commandText(t, t.Context(), h.Parse("/index"))
	if !strings.Contains(got, "unavailable") {
		t.Fatal(got)
	}
}

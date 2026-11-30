package index

import (
	"testing"

	"nekocode/bot/extension/tool/runtime/workspace"
)

func TestIndexRejectsCrossProjectReuseAndCloses(t *testing.T) {
	tool := NewIndexTool()
	firstDir, secondDir := t.TempDir(), t.TempDir()
	writeFile(t, firstDir, "go.mod", "module first\n")
	writeFile(t, secondDir, "go.mod", "module second\n")
	first := workspace.WithManager(t.Context(), workspace.New(firstDir, nil))
	second := workspace.WithManager(t.Context(), workspace.New(secondDir, nil))
	if _, err := tool.ensureInit(first); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.ensureInit(second); err == nil {
		t.Fatal("cross-project index reuse accepted")
	}
	if err := tool.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tool.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.ensureInit(first); err == nil {
		t.Fatal("closed index reused")
	}
}

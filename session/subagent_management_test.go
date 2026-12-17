package session

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/types"
)

func TestDeleteSubagentRejectsActiveAndKeepsSiblingOutputs(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := OpenSubagent("parent", "child", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Begin("executor", "task", nil); err != nil {
		t.Fatal(err)
	}
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "running", ""); err != nil {
		t.Fatal(err)
	}
	if err := DeleteSubagent("parent", "child"); err == nil {
		t.Fatal("deleted a live task")
	}
	testutil.Cleanup(t, child.Close)
	outputs, _ := RoleOutputDir("parent", types.RoleIdentity{})
	own, sibling := filepath.Join(outputs, "subagents", "child", "a"), filepath.Join(outputs, "subagents", "sibling", "a")
	for _, path := range []string{own, sibling} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := DeleteSubagent("parent", "child"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(own); !os.IsNotExist(err) {
		t.Fatal("task outputs not removed", err)
	}
	if _, err := os.Stat(sibling); err != nil {
		t.Fatal("sibling output removed", err)
	}
	if _, err := OpenSubagent("parent", "child", "/project", false); err == nil {
		t.Fatal("deleted identity was reused")
	}
	if err := DeleteSubagent("parent", "child"); err != nil {
		t.Fatal("cleanup not idempotent", err)
	}
	if !SubagentDeleted("parent", "child") {
		t.Fatal("deletion marker missing")
	}
}
func TestSearchAndExportTaskOutputsAcrossPageBoundary(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	outputs, _ := RoleOutputDir("parent", types.RoleIdentity{})
	path := filepath.Join(outputs, "subagents", "child", "output.txt")
	content := strings.Repeat("x", SubagentOutputBytes-3) + "needle" + strings.Repeat(" tail", 20000)
	seedToolArtifact(t, path, content)
	page, err := SearchSubagentOutputs(t.Context(), "parent", "child", "needle", 0, 20)
	if err != nil || len(page.Hits) != 1 || page.Hits[0].Sequence != 2 || !strings.Contains(page.Hits[0].Preview, "needle") {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	var out bytes.Buffer
	if err := ExportSubagentOutputs(t.Context(), "parent", "child", &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "\n[Tool output 2]\n"+content {
		t.Fatal("export lost content")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := SearchSubagentOutputs(t.Context(), "parent", "child", "needle", 0, 20); err == nil {
		t.Fatal("missing artifact returned empty successful search")
	}
}
func TestSearchTaskOutputsPaginationAndCancellation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	seedObservedSubagent(t, []types.Message{{Role: "user", Content: "task"}, {Role: "tool", Content: "hit one"}, {Role: "tool", Content: "unrelated output"}, {Role: "tool", Content: "hit two"}})
	first, err := SearchSubagentOutputs(t.Context(), "parent", "child", "hit", 0, 1)
	if err != nil || len(first.Hits) != 1 || first.Next != first.Hits[0].Sequence || !first.HasMore {
		t.Fatalf("first=%+v err=%v", first, err)
	}
	second, err := SearchSubagentOutputs(t.Context(), "parent", "child", "hit", first.Next, 1)
	if err != nil || len(second.Hits) != 1 || second.Hits[0].Sequence <= first.Next || second.HasMore {
		t.Fatalf("second=%+v err=%v", second, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := SearchSubagentOutputs(ctx, "parent", "child", "hit", 0, 20); err == nil {
		t.Fatal("cancelled search succeeded")
	}
}

func TestExportMarksPartialToolOutputOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root, err := RoleOutputDir("parent", types.RoleIdentity{})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "subagents", "child", "partial.txt")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	content := strings.Repeat("a", SubagentOutputBytes+1)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	seedObservedSubagent(t, []types.Message{
		{Role: "tool", Content: "preview", ToolOutput: protocol.ToolOutputArtifact{Path: path, Incomplete: true}},
		{Role: "tool", Content: "complete"},
	})
	var out bytes.Buffer
	if err := ExportSubagentOutputs(t.Context(), "parent", "child", &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "\n[Tool output 1: incomplete]\n"+content+"\n[Tool output 2]\ncomplete" {
		t.Fatal("export did not distinguish the saved prefix from a complete tool output")
	}
}

func TestSearchPreviewPreservesMultibyteCharacters(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const query = "needle"
	content := strings.Repeat("甲", 40) + query + strings.Repeat("乙", 90)
	seedObservedSubagent(t, []types.Message{{Role: "tool", Content: content}})
	page, err := SearchSubagentOutputs(t.Context(), "parent", "child", query, 0, 20)
	if err != nil || len(page.Hits) != 1 {
		t.Fatalf("search = %+v, %v", page, err)
	}
	preview := page.Hits[0].Preview
	if !strings.Contains(preview, query) || !strings.Contains(content, preview) {
		t.Fatalf("preview no longer matches original output: %q", preview)
	}
}

func TestSearchLastMatchBeforeEndOfTranscript(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	seedObservedSubagent(t, []types.Message{
		{Role: "tool", Content: "needle"},
		{Role: "tool", Content: "unrelated output"},
		{Role: "assistant", Content: "done"},
	})
	page, err := SearchSubagentOutputs(t.Context(), "parent", "child", "needle", 0, 1)
	if err != nil || len(page.Hits) != 1 || page.Hits[0].Sequence != 1 || page.HasMore || page.Next != page.Total {
		t.Fatalf("last match followed by unrelated messages: %+v, %v", page, err)
	}
}

func TestSearchAndExportBeforeFirstChildMessage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	seedObservedSubagent(t, nil)
	if _, err := SearchSubagentOutputs(t.Context(), "parent", "child", "query", 0, 10); err != nil {
		t.Fatalf("search before first message: %v", err)
	}
	var out bytes.Buffer
	if err := ExportSubagentOutputs(t.Context(), "parent", "child", &out); err != nil || out.Len() != 0 {
		t.Fatalf("empty export = %q, %v", out.String(), err)
	}
}

func TestSearchErrorDoesNotReturnPartialResultsOrCursor(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	seedObservedSubagent(t, []types.Message{{Role: "user", Content: "task"}, {Role: "tool", Content: "hit one"}, {Role: "tool", Content: "hit two"}})
	root, err := subagentRoot("parent")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "child", transcriptFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(data, []byte{'\n'})
	if len(lines) < 3 {
		t.Fatal("missing test transcript")
	}
	lines[2] = []byte("invalid record")
	if err = os.WriteFile(path, bytes.Join(lines, []byte{'\n'}), 0600); err != nil {
		t.Fatal(err)
	}
	page, err := SearchSubagentOutputs(t.Context(), "parent", "child", "hit", 0, 20)
	if err == nil {
		t.Fatal("corrupted committed record accepted")
	}
	if len(page.Hits) != 0 || page.Next != 0 || page.Total != 0 || page.HasMore {
		t.Fatalf("failed search returned usable half-page: %+v", page)
	}
}

func TestReadersHonorDeletionBeforeHistoryCleanup(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	messages := []types.Message{{Role: "user", Content: "inspect"}}
	child := seedObservedSubagent(t, messages)
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{Messages: messages, Transcript: messages}, "completed", "report"); err != nil {
		t.Fatal(err)
	}
	attemptID := child.Snapshot().Subagent.CurrentAttemptID
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	page, err := ReadSynchronousSubagentResult(t.Context(), "parent", protocol.ResultQuery{ID: "child", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	markers := filepath.Join(child.root, ".deleted")
	if err := os.MkdirAll(markers, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(markers, "child"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, list := range []func(string) ([]SubagentInfo, error){ListSubagents, ListSubagentsForAuthorization} {
		rows, err := list("parent")
		if err != nil || len(rows) != 0 {
			t.Errorf("listed %d deleted tasks, err=%v", len(rows), err)
		}
	}
	_, err = ReadSubagentMetadata("parent", "child")
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("metadata: %v", err)
	}
	_, err = SubagentHistory("parent", "child", 0, 1)
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("history: %v", err)
	}
	_, err = ReadSynchronousSubagentResult(t.Context(), "parent", protocol.ResultQuery{Ref: page.Ref, Limit: 1})
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("pinned report: %v", err)
	}
	_, _, _, err = SubagentEvidenceSource(t.Context(), "parent", "child", attemptID)
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("evidence: %v", err)
	}
	if err := DeleteSubagent("parent", "child"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(child.root, "child")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retry did not finish cleanup: %v", err)
	}
}

func TestSubagentIDsKeepManagementNamesReserved(t *testing.T) {
	for _, id := range []string{".deleted", ".management.lock", ".DELETED", ".management.lock."} {
		if err := validateSubagentID(id); err == nil {
			t.Errorf("accepted reserved task name %q", id)
		}
	}
	for _, id := range []string{"child", "task.v2", "deleted", "management.lock"} {
		if err := validateSubagentID(id); err != nil {
			t.Errorf("rejected ordinary task name %q: %v", id, err)
		}
	}
}

type interruptedExport struct {
	writes  int
	shortAt int
}

func (w *interruptedExport) Write(p []byte) (int, error) {
	w.writes++
	if w.writes == w.shortAt {
		return len(p) - 1, nil
	}
	return len(p), nil
}

func TestExportReportsIncompleteDestinationWrite(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	seedObservedSubagent(t, []types.Message{{Role: "tool", Content: "stored output"}})
	for _, shortAt := range []int{1, 2} {
		err := ExportSubagentOutputs(t.Context(), "parent", "child", &interruptedExport{shortAt: shortAt})
		if !errors.Is(err, io.ErrShortWrite) {
			t.Errorf("short write %d: %v", shortAt, err)
		}
	}
}

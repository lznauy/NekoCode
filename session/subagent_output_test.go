package session

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/types"
)

func seedToolArtifact(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	seedObservedSubagent(t, []types.Message{{Role: "user", Content: "inspect"}, {Role: "tool", ToolCallID: "call", Content: "preview", ToolOutput: protocol.ToolOutputArtifact{Path: path}}})
}

func TestSubagentToolOutputPagesUTF8WithoutLosingContent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root, _ := RoleOutputDir("parent", types.RoleIdentity{})
	path := filepath.Join(root, "subagents", "child", "result.txt")
	content := strings.Repeat("猫与测试日志\n", 12000)
	seedToolArtifact(t, path, content)
	var got strings.Builder
	offset := int64(0)
	for {
		page, err := SubagentToolOutput("parent", "child", 2, offset)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Content) > SubagentOutputBytes || !utf8.ValidString(page.Content) || (page.HasMore && page.NextOffset <= offset) {
			t.Fatalf("bad output cursor: %+v", page)
		}
		got.WriteString(page.Content)
		offset = page.NextOffset
		if !page.HasMore {
			break
		}
	}
	if got.String() != content {
		t.Fatal("paged original output lost content")
	}
	for _, args := range []struct {
		sequence int
		offset   int64
	}{{0, 0}, {3, 0}, {2, -1}, {2, int64(len(content) + 1)}} {
		if _, err := SubagentToolOutput("parent", "child", args.sequence, args.offset); err == nil {
			t.Fatalf("accepted invalid cursor: %+v", args)
		}
	}
}

func TestSubagentToolOutputInvalidUTF8StillAdvances(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root, _ := RoleOutputDir("parent", types.RoleIdentity{})
	path := filepath.Join(root, "subagents", "child", "result.txt")
	seedToolArtifact(t, path, strings.Repeat(string([]byte{0x80}), SubagentOutputBytes*2))
	page, err := SubagentToolOutput("parent", "child", 2, 0)
	if err != nil || page.NextOffset <= 0 || !page.HasMore {
		t.Fatalf("output cursor stuck: %+v %v", page, err)
	}
}

func TestSubagentToolOutputKeepsValidRuneBeforeInvalidBytes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root, _ := RoleOutputDir("parent", types.RoleIdentity{})
	path := filepath.Join(root, "subagents", "child", "result.txt")
	content := strings.Repeat("x", SubagentOutputBytes-4) + "🐈" + string([]byte{0x80, 0x81, 0x82}) + "tail"
	seedToolArtifact(t, path, content)
	first, err := SubagentToolOutput("parent", "child", 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	second, err := SubagentToolOutput("parent", "child", 2, first.NextOffset)
	if err != nil {
		t.Fatal(err)
	}
	if first.Content+second.Content != strings.ToValidUTF8(content, "�") {
		t.Fatalf("valid rune corrupted across byte offset %d", first.NextOffset)
	}
}

func TestSubagentOutputPageUsesObservedFileSize(t *testing.T) {
	// The file size is observed before ReadAt, so either end may have changed.
	page, err := readSubagentOutputPage(strings.NewReader("first appended"), 0, 5, true)
	if err != nil || page.Content != "first" || page.NextOffset != page.Total || page.HasMore || !page.Incomplete {
		t.Errorf("growth returned bytes beyond the observed end: %+v, %v", page, err)
	}
	_, err = readSubagentOutputPage(strings.NewReader("short"), 5, 9, false)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("truncation returned %v, want unexpected EOF", err)
	}
}

func TestSubagentToolOutputRejectsOtherActorAndSymlinks(t *testing.T) {
	for _, mode := range []string{"other_actor", "file_symlink", "directory_symlink"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			root, _ := RoleOutputDir("parent", types.RoleIdentity{})
			path := filepath.Join(root, "subagents", "child", "result.txt")
			if mode == "other_actor" {
				path = filepath.Join(root, "subagents", "other", "result.txt")
			}
			seedToolArtifact(t, path, "private output")
			if mode == "file_symlink" {
				outside := filepath.Join(t.TempDir(), "private.txt")
				testutil.Check(t, os.WriteFile(outside, []byte("outside"), 0600))
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, path); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			}
			if mode == "directory_symlink" {
				outside := t.TempDir()
				testutil.Check(t, os.WriteFile(filepath.Join(outside, "result.txt"), []byte("outside"), 0600))
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(filepath.Dir(path)); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, filepath.Dir(path)); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			}
			if _, err := SubagentToolOutput("parent", "child", 2, 0); err == nil {
				t.Fatalf("read forbidden artifact: %s", mode)
			}
		})
	}
}

func TestRoleOwnedTaskOutputCanBeReadAndDeleted(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	owner := types.RoleIdentity{ID: "planner", Revision: "r1"}
	base, err := RoleOutputDir("parent", owner)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "subagents", "child")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "report.txt")
	if err = os.WriteFile(path, []byte("completed"), 0600); err != nil {
		t.Fatal(err)
	}
	child, err := OpenSubagent("parent", "child", t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, child.Close)
	child.SetDelegator(types.MessageActor{RoleIdentity: owner, RunID: "one"})
	if err = child.Begin("executor", "Write report", nil); err != nil {
		t.Fatal(err)
	}
	result := types.Message{Role: "tool", Content: "preview", ToolOutput: protocol.ToolOutputArtifact{Path: path}}
	if err = child.Checkpoint(ctxmgr.ManagerSnapshot{Messages: []types.Message{result}, Transcript: []types.Message{result}}, "completed", "ok"); err != nil {
		t.Fatal(err)
	}
	testutil.Cleanup(t, child.Close)
	page, err := SubagentToolOutput("parent", "child", 1, 0)
	if err != nil || page.Content != "completed" {
		t.Fatalf("role-owned output: %+v, %v", page, err)
	}
	if err = DeleteSubagent("parent", "child"); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("deleted task left role-owned output: %v", err)
	}
}

func TestWalkSubagentOutputsKeepsInitialSize(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root, err := RoleOutputDir("parent", types.RoleIdentity{})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "subagents", "child", "result.txt")
	content := strings.Repeat("a", SubagentOutputBytes) + "original end"
	seedToolArtifact(t, path, content)
	var got strings.Builder
	_, err = walkSubagentOutputs(t.Context(), "parent", "child", 0, func(_ int, chunk string, _ bool) (bool, error) {
		got.WriteString(chunk)
		if got.Len() == SubagentOutputBytes {
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				return false, err
			}
			defer testutil.Cleanup(t, f.Close)
			_, err = f.WriteString("new data")
			return false, err
		}
		return false, nil
	})
	if err != nil || got.String() != content {
		t.Fatalf("read %d bytes, expected %d, err=%v", got.Len(), len(content), err)
	}
}

func TestToolOutputSeekInsideUTF8Character(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root, err := RoleOutputDir("parent", types.RoleIdentity{})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "subagents", "child", "output")
	content := "A猫🐈B" + string([]byte{0x80}) + "末"
	seedToolArtifact(t, path, content)
	for _, tc := range []struct{ requested, start int }{
		{0, 0}, {1, 1}, {2, 4}, {3, 4}, {4, 4}, {5, 8}, {7, 8},
		{8, 8}, {9, 9}, {10, 10}, {11, 13}, {13, 13},
	} {
		page, err := SubagentToolOutput("parent", "child", 2, int64(tc.requested))
		want := strings.ToValidUTF8(content[tc.start:], "�")
		if err != nil || page.Offset != int64(tc.start) || page.Content != want || page.NextOffset != int64(len(content)) || page.HasMore {
			t.Errorf("seek %d = %+v, %v; want offset %d and %q", tc.requested, page, err, tc.start, want)
		}
	}
}

func TestSeekedOutputPagesJoinAtRuneBoundary(t *testing.T) {
	// The initial seek lands in the first rune and the page limit in the last.
	content := "🐈" + strings.Repeat("a", SubagentOutputBytes-1) + "猫end"
	reader := strings.NewReader(content)
	first, err := readSubagentOutputPage(reader, 1, int64(len(content)), false)
	if err != nil || first.Offset != 4 || first.NextOffset != 4+SubagentOutputBytes-1 || !first.HasMore {
		t.Fatalf("first output page offsets = [%d,%d), hasMore=%t, err=%v", first.Offset, first.NextOffset, first.HasMore, err)
	}
	second, err := readSubagentOutputPage(reader, first.NextOffset, int64(len(content)), false)
	if err != nil || second.Offset != first.NextOffset || second.HasMore || first.Content+second.Content != content[4:] {
		t.Fatalf("output pages do not join: second offset=%d, hasMore=%t, err=%v", second.Offset, second.HasMore, err)
	}
}

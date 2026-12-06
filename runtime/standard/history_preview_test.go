package standard

import (
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"nekocode/bot/provider/types"
	"nekocode/bot/session"
	"nekocode/protocol"
)

func TestHistoryPreviewBoundsUTF8(t *testing.T) {
	source := strings.Repeat("中", 100000)
	preview := historyPreview(source)
	if !utf8.ValidString(preview) || len(preview) > 66000 || !strings.Contains(preview, "/export") {
		t.Fatal("unbounded or invalid preview")
	}
	if historyPreview("small") != "small" {
		t.Fatal("small content changed")
	}
}

func TestHistoryWindowFiltersMessageMetadataBeforeClipping(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	m := session.New(cwd)
	s := m.Current()
	s.ContextRole = types.RoleIdentity{ID: "builtin/default", Revision: "fixture"}
	for _, n := range []int{65370, 70000} {
		caption := strings.Repeat("a", n) + "[Image #1]"
		saved := protocol.InputWithImageAttachments(caption, []protocol.ImageAttachment{{Label: "[Image #1]", Path: "/fixture/image.png"}}, true)
		s.Transcript = append(s.Transcript, types.Message{Role: "user", Source: "user", Actor: types.MessageActor{RoleIdentity: s.ContextRole}, Content: saved})
	}
	s.Transcript = append(s.Transcript,
		types.Message{Role: "assistant", Actor: types.MessageActor{RoleIdentity: s.ContextRole}, Content: "." + strings.Repeat(" ", 64<<10), ToolCalls: []types.ToolCall{{ID: "lookup", Function: types.FunctionCall{Name: "read", Arguments: "{}"}}}},
		types.Message{Role: "tool", Actor: types.MessageActor{RoleIdentity: s.ContextRole}, ToolCallID: "lookup", Content: "ok"},
		types.Message{Role: "assistant", Actor: types.MessageActor{RoleIdentity: s.ContextRole}, Content: "Done."},
	)
	s.Messages = types.CloneMessages(s.Transcript)
	if err := m.Save(s); err != nil {
		t.Fatal(err)
	}
	rt, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	if err := rt.ResumeSession(s.ID); err != nil {
		t.Fatal(err)
	}
	page, err := rt.SessionHistoryWindow(0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Messages) != 3 {
		t.Fatalf("visible messages = %d", len(page.Messages))
	}
	if page.Messages[2].Content != "Done." {
		t.Fatal("tool placeholder leaked into history preview")
	}
	for i, n := range []int{65370, 70000} {
		want := historyPreview(strings.Repeat("a", n) + "[Image #1]")
		if page.Messages[i].Content != want {
			t.Fatalf("caption %d contains unexpected preview text", i)
		}
	}
}

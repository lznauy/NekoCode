package standard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"nekocode/internal/fs"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/session"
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
	defer testutil.Cleanup(t, rt.Close)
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

func TestMessagePageReportsDamagedHistoryBeyondRequestedPage(t *testing.T) {
	rt, id := historyFixture(t, []types.Message{
		{Role: "user", Content: "question"},
		{Role: "assistant", Content: "answer"},
	})
	page, err := rt.SessionMessagesPage(0, 1)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].Content != "question" || page.Total != 2 || !page.HasMore {
		t.Fatalf("before truncation: %+v, %v", page, err)
	}
	path := filepath.Join(fs.NekocodeHome(), "sessions", id, "transcript.jsonl")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, info.Size()-3); err != nil {
		t.Fatal(err)
	}
	if page, err := rt.SessionMessagesPage(0, 1); err == nil || len(page.Messages) != 0 || page.Total != 0 {
		t.Fatalf("reported incomplete history as a valid page: %+v, %v", page, err)
	}
}

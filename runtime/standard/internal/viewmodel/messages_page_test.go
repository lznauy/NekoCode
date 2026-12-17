package viewmodel

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"nekocode/provider/types"
	controlruntime "nekocode/runtime"
)

func TestMessagePagesPreserveGroupingVisibilityAndImages(t *testing.T) {
	imagePath := filepath.Join(t.TempDir(), "generated result.png")
	f, err := os.Create(imagePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(f, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	history := []types.Message{
		{Role: "user", Source: types.MessageSourceHint, Content: "hidden"},
		{Role: "assistant", ReasoningContent: "hidden reasoning"},
		{Role: "user", Content: "question"},
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "read", Function: types.FunctionCall{Name: "read"}}}},
		{Role: "tool", ToolCallID: "read", Content: "hidden tool"},
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "shell", Function: types.FunctionCall{Name: "shell", Arguments: `{"command":"test"}`}}}},
		{Role: "tool", ToolCallID: "shell", Content: "\x1b[32mok\x1b[0m\r\n", IsError: true},
		{Role: "assistant", Content: "answer"},
		{Role: "system", Content: "notice"},
		{Role: "user", Content: "image please"},
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "image", Function: types.FunctionCall{Name: "image_gen"}}}},
		{Role: "tool", ToolCallID: "image", Content: "Generated images:\n  => " + imagePath},
		{Role: "user", Source: types.MessageSourceRuntimeContext, Content: "hidden boundary"},
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "missing", Function: types.FunctionCall{Name: "image_gen"}}}},
		{Role: "tool", ToolCallID: "missing", Content: filepath.Join(t.TempDir(), "missing.png")},
	}
	want := projectMessages(history, false)
	if len(want) != 5 {
		t.Fatalf("visible groups = %d, want 5", len(want))
	}
	for size := 1; size <= 6; size++ {
		var all []controlruntime.DisplayMessage
		for offset := 0; offset < len(want); {
			page, err := transcriptOf(history).Page(offset, size)
			if err != nil {
				t.Fatal(err)
			}
			if page.Total != len(want) || page.NextOffset != offset+len(page.Messages) || page.HasMore != (page.NextOffset < len(want)) {
				t.Fatalf("inconsistent page: %+v", page)
			}
			all = append(all, page.Messages...)
			offset = page.NextOffset
		}
		if !reflect.DeepEqual(all, want) {
			t.Fatalf("page size %d differs from full history", size)
		}
	}
	end, err := transcriptOf(history).Page(len(want), 1)
	if err != nil || end.HasMore || len(end.Messages) != 0 || end.NextOffset != len(want) {
		t.Fatalf("end page = %+v, %v", end, err)
	}
	for _, args := range [][2]int{{-1, 1}, {0, 0}, {0, 1001}, {len(want) + 1, 1}} {
		if _, err := transcriptOf(history).Page(args[0], args[1]); err == nil {
			t.Fatalf("accepted invalid page %v", args)
		}
	}
}

func BenchmarkSessionHistoryPage(b *testing.B) {
	var history []types.Message
	output := strings.Repeat("\x1b[32mtool output contents\x1b[0m\n", 512)
	for j := 0; j < 1000; j++ {
		id := fmt.Sprintf("c%d", j)
		history = append(history, types.Message{Role: "user", Content: "question"}, types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: id, Function: types.FunctionCall{Name: "shell", Arguments: "{}"}}}}, types.Message{Role: "tool", ToolCallID: id, Content: output}, types.Message{Role: "assistant", Content: "answer"})
	}
	for _, mode := range []string{"full_then_page", "page_callback"} {
		b.Run(mode, func(b *testing.B) {
			b.ReportAllocs()
			for j := 0; j < b.N; j++ {
				if mode == "full_then_page" {
					messages := projectMessages(history, false)
					if len(messages[1900:2000]) != 100 {
						b.Fatal("invalid page")
					}
				} else {
					page, err := transcriptOf(history).Page(1900, 100)
					if err != nil || len(page.Messages) != 100 || page.Total != 2000 {
						b.Fatalf("invalid page: %+v, %v", page, err)
					}
				}
			}
		})
	}
}

func TestWindowProjectionTracksRawGroupEnds(t *testing.T) {
	header := types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "shell", Function: types.FunctionCall{Name: "shell"}}}}
	raw := []types.Message{header, {Role: "tool", ToolCallID: "shell", Content: "ok"}, {Role: "assistant", Content: "answer"}, {Role: "user", Content: "next question"}, {Role: "system", Source: types.MessageSourceRuntimeEvent, Content: "hidden"}}
	projected := DisplayMessagesWindow(raw, 104)
	if len(projected) != 2 || projected[0].Sequence != 102 || projected[1].Sequence != 103 {
		t.Fatalf("wrong group endpoints: %+v", projected)
	}
	// The first header can be synthetic; the following raw records still end
	// at their original sequences rather than at a display-message offset.
	for _, msg := range projectMessages(raw, false) {
		if msg.Sequence != 0 {
			t.Fatal("legacy projections unexpectedly gained raw coordinates")
		}
	}
}

func TestHistoryBindsReusedToolIDsToTheirBatch(t *testing.T) {
	history := []types.Message{
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "1", Function: types.FunctionCall{Name: "read"}}}},
		{Role: "tool", ToolCallID: "1", Content: "read result"},
		{Role: "user", Content: "next"},
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "1", Function: types.FunctionCall{Name: "shell", Arguments: "{}"}}}},
		{Role: "tool", ToolCallID: "1", Content: "shell result"},
	}
	got := projectMessages(history, false)
	if len(got) != 2 || got[0].Role != "user" || len(got[1].Blocks) != 1 || got[1].Blocks[0].Content != "shell result" {
		t.Fatalf("history attributed output to the wrong call: %+v", got)
	}
	page, err := transcriptOf(history).Page(0, 1)
	if err != nil || page.Total != len(got) || !reflect.DeepEqual(page.Messages, got[:1]) {
		t.Fatalf("paged history = %+v, %v", page, err)
	}
}

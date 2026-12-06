package compaction

import (
	"testing"

	"nekocode/bot/provider/types"
)

func TestExtractSummaryBlock(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"noise <summary>the summary</summary> noise", "the summary"},
		{"just plain text", ""},
		{"intro <summary>partial content", ""},
		{"<summary>first</summary> noise <summary>second</summary>", "first"},
		{"<summary>Example <summary class='label'>title</summary>. Keep this task.</summary>", "Example <summary class='label'>title</summary>. Keep this task."},
		{"<summary>Use the closing tag </summary> here. Keep this task.</summary>", "Use the closing tag </summary> here. Keep this task."},
	} {
		if got := extractSummaryBlock(tc.raw); got != tc.want {
			t.Fatalf("extract %q = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestSummaryRejectsMalformedOutputWithoutDroppingHistory(t *testing.T) {
	for _, raw := range []string{"", "tiny", "a long unwrapped response that could also be a refusal", "<summary></summary>", "<summary>incomplete", "<summary>outer <details><summary>x</summary></details> remaining"} {
		t.Run(raw, func(t *testing.T) {
			rc := New(func([]types.Message, string) (string, error) { return raw, nil }, 80)
			history := summaryTestHistory("old request")
			archive, recent, trimmed, err := rc.Summarize(history, "old archive", 64000, nil, nil)
			if err == nil || archive != "" || recent != nil || trimmed != 0 {
				t.Fatalf("invalid result accepted: archive=%q trimmed=%d err=%v", archive, trimmed, err)
			}
			if history[0].Content != "old request" {
				t.Fatal("source history mutated")
			}
		})
	}
}

func TestSummarizeKeepsShortWrappedSummary(t *testing.T) {
	rc := New(func([]types.Message, string) (string, error) { return "<summary>完成</summary>", nil }, 80)
	archive, _, trimmed, err := rc.Summarize(summaryTestHistory("old request"), "", 64000, nil, nil)
	if err != nil || archive != "完成" || trimmed == 0 {
		t.Fatalf("short valid summary = %q, %d, %v", archive, trimmed, err)
	}
}

func TestSummarizeKeepsHTMLExampleAndFollowingWork(t *testing.T) {
	body := "In the HTML use <details><summary>Expand</summary></details>. Remaining task: implement keyboard access."
	rc := New(func([]types.Message, string) (string, error) { return "<summary>" + body + "</summary>", nil }, 80)
	archive, _, trimmed, err := rc.Summarize(summaryTestHistory("Implement accessible details"), "", 64000, nil, nil)
	if err != nil || trimmed == 0 || archive != body {
		t.Fatalf("archive=%q trimmed=%d err=%v", archive, trimmed, err)
	}
}

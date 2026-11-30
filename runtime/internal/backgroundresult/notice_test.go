package backgroundresult

import (
	"strings"
	"testing"
	"unicode/utf8"

	"nekocode/protocol"
	"nekocode/runtime/internal/backgroundstate"
)

func TestIncompleteStructuredReviewRequiresCanonicalRead(t *testing.T) {
	report := protocol.TaskReview{TaskReport: protocol.TaskReport{Outcome: "complete", Evidence: []string{strings.Repeat("decisive evidence ", 800)}}}
	preview, complete := ReviewPreview(report)
	b := NewNotice("group")
	b.AddResult(&backgroundstate.Task{ResultRef: "saved", ID: "task", AttemptID: "attempt", Status: "partial", Review: preview, ReviewComplete: complete, Result: "full findings; counterevidence: next request uses cache; actual checks blocked"})
	got := b.Results[0]
	if got.Result != "" || got.ResultComplete || got.ReadResult == nil || got.ReadResult.Ref != "saved" || got.ReadResult.AttemptID != "attempt" {
		t.Fatalf("incomplete report lost its canonical read: %+v", got)
	}
}

func TestBackgroundTextPrefixBounds(t *testing.T) {
	for _, limit := range []int{-10, -1, 0, 1, 2, 3, 4, 99} {
		got := protocol.SubagentTextPreview("证据🙂", limit)
		if limit <= 0 && got != "" {
			t.Fatalf("limit %d returned %q", limit, got)
		}
		if limit > 0 && len(got) > limit {
			t.Fatalf("limit %d returned %d bytes", limit, len(got))
		}
		if !utf8.ValidString(got) {
			t.Fatalf("limit %d split UTF-8", limit)
		}
	}
}

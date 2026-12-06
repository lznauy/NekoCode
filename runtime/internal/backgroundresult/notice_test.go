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

func TestNoticeTextTruncationMatchesDeliveredBytes(t *testing.T) {
	b := NewNotice("group")
	full := "literal text" + truncatedSuffix
	b.AddResult(&backgroundstate.Task{ID: "one", ResultVersion: 1, Result: full, ResultRef: "stored"})
	first := b.Results[0]
	if !first.ResultComplete || first.ResultTruncated || first.ReadResult != nil {
		t.Errorf("literal suffix in full report treated as truncation: %+v", first)
	}
	b.AddResult(&backgroundstate.Task{ID: "two", ResultVersion: 1, Result: strings.Repeat("x", TextLimit)})
	b.AddResult(&backgroundstate.Task{ID: "three", ResultVersion: 1, Result: strings.Repeat("y", TextLimit), ResultRef: "third"})
	last := b.Results[2]
	if len(last.Result) >= TextLimit || !last.ResultTruncated || last.ResultComplete || last.ReadResult == nil || last.ReadResult.Ref != "third" {
		t.Errorf("budget-clipped result: bytes=%d truncated=%v complete=%v read=%+v", len(last.Result), last.ResultTruncated, last.ResultComplete, last.ReadResult)
	}
}

func TestNoticeRecognizesStoredPreviewWithoutTruncationFlag(t *testing.T) {
	b := NewNotice("group")
	b.AddResult(&backgroundstate.Task{ID: "legacy", Result: BoundedText(strings.Repeat("a", TextLimit+1))})
	got := b.Results[0]
	if got.ResultComplete || !got.ResultTruncated || got.ReadResult == nil {
		t.Error("stored preview was reported as complete")
	}
}

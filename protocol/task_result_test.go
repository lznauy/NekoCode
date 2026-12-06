package protocol

import (
	"strings"
	"testing"
)

func TestResultPagesPreserveRuneOffsets(t *testing.T) {
	for _, text := range []string{"", "abc世界😀", "a\xff\xfe界b"} {
		runes := []rune(text)
		for offset := 0; offset <= len(runes); offset++ {
			q := ResultQuery{Offset: offset, Limit: 2}
			got, err := q.Paginate(text, ResultPage{ID: "task"})
			end := min(offset+q.Limit, len(runes))
			if err != nil || got.ID != "task" || got.Content != string(runes[offset:end]) || got.Offset != offset || got.Total != len(runes) || got.NextOffset != end || got.HasMore != (end < len(runes)) {
				t.Fatalf("offset %d in %q: page=%+v, err=%v", offset, text, got, err)
			}
		}
		if _, err := (ResultQuery{Offset: len(runes) + 1, Limit: 2}).Paginate(text, ResultPage{}); err == nil {
			t.Fatal("accepted offset past end")
		}
	}
}

func BenchmarkSmallPageOfLargeResult(b *testing.B) {
	text := strings.Repeat("0123456789abcdef", 1<<17)
	q := ResultQuery{Offset: 100, Limit: 2}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := q.Paginate(text, ResultPage{}); err != nil {
			b.Fatal(err)
		}
	}
}

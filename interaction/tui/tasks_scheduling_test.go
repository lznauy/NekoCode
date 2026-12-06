package tui

import (
	"strings"
	"testing"
)

func TestSchedulingUnknownValuesRemainVisible(t *testing.T) {
	m := &Model{}
	for _, format := range []func(string) string{m.taskQueueReason, m.taskSchedulingNote} {
		if format("") != "" {
			t.Fatal("empty reason should stay empty")
		}
		if !strings.Contains(format("future_reason"), "future_reason") {
			t.Fatal("unknown reason hidden")
		}
	}
}

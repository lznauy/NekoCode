package taskpanel

import (
	"strings"
	"testing"

	"nekocode/internal/i18n"
)

func TestSchedulingUnknownValuesRemainVisible(t *testing.T) {
	var language i18n.Language
	for _, format := range []func(i18n.Language, string) string{QueueReason, SchedulingNote} {
		if format(language, "") != "" {
			t.Fatal("empty reason should stay empty")
		}
		if !strings.Contains(format(language, "future_reason"), "future_reason") {
			t.Fatal("unknown reason hidden")
		}
	}
}

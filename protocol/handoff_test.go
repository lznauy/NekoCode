package protocol

import "testing"

func TestHandoffRequiresExplicitOutcome(t *testing.T) {
	for _, value := range []struct {
		outcome, next string
		work          []string
		valid         bool
	}{{"", "", []string{"remaining"}, false}, {"complete", "", nil, true}, {"complete", "", []string{"remaining"}, false}, {"continue", "next", []string{"remaining"}, true}, {"continue", "", []string{"remaining"}, false}, {"unknown", "next", nil, false}} {
		if (ValidateHandoff(value.outcome, value.next, value.work) == nil) != value.valid {
			t.Fatalf("invalid handoff validation: %+v", value)
		}
	}
}

func TestHandoffRejectsBlankUnfinishedItems(t *testing.T) {
	for _, outcome := range []string{"continue", "blocked", "decision"} {
		for _, items := range [][]string{{"　"}, {"real work", ""}} {
			if err := ValidateHandoff(outcome, "check the report", items); err == nil {
				t.Errorf("%s accepted unfinished items %q", outcome, items)
			}
		}
	}
}

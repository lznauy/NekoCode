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

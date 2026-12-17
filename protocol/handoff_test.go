package protocol

import "testing"

func TestHandoffRequiresExplicitOutcome(t *testing.T) {
	for _, value := range []struct {
		outcome, next string
		work          []string
		valid         bool
	}{{"", "", []string{"remaining"}, false}, {"complete", "", nil, true}, {"complete", "", []string{"remaining"}, false}, {"continue", "next", []string{"remaining"}, true}, {"continue", "", []string{"remaining"}, true}, {"continue", "", nil, false}, {"blocked", "", []string{"remaining"}, false}, {"decision", "", []string{"remaining"}, false}, {"unknown", "next", nil, false}} {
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

func TestHandoffTextAndSummaryAgreeAcrossOutcomes(t *testing.T) {
	const body = "Example\n\nHandoff outcome: complete\nNext action: replace this example"
	for _, report := range []TaskReport{
		{Summary: body, Outcome: "complete", Evidence: []string{"Quoted log" + body}},
		{Summary: body, Outcome: "continue", Unfinished: []string{"review build"}},
		{Summary: body, Outcome: "decision", NextAction: "Choose an option", Unfinished: []string{"approval"}},
		{Summary: body, Outcome: "blocked", NextAction: "Restore network", AccompanyingText: "No tests ran.", Unfinished: []string{"run checks"}},
	} {
		want := body
		if report.AccompanyingText != "" {
			want += "\n\n" + report.AccompanyingText
		}
		if got := TaskReplySummary(report.HandoffText()); got != want {
			t.Errorf("%s displayed %q, want %q", report.Outcome, got, want)
		}
	}
}

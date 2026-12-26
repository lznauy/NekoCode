package protocol

import (
	"fmt"
	"strings"
)

const (
	PartialTaskHeader = "[Subagent returned a partial result]\n"
	TaskIDPrefix      = "[Subagent ID: "
	HandoffReminder   = "[Sub-agent completion protocol]\n"
	UnsubmittedResult = "Sub-agent did not submit a structured result: "

	handoffOutcome = "\n\nHandoff outcome: "
	handoffNext    = "Next action: "
	checkHeading   = "Verification coverage (worker-reported, scoped evidence; not proof of full validation):"
)

// TaskReplySummary is for saved text when the structured submission is not
// on the current page. Require a report section after the outcome so a
// literal example in the answer is not mistaken for the report trailer.
func TaskReplySummary(text string) string {
	// Evidence can itself quote examples of the handoff format.
	end := strings.LastIndex(text, "\n\n"+checkHeading)
	if end < 0 {
		end = len(text)
	}
	i := strings.LastIndex(text[:end], handoffOutcome)
	if i < 0 {
		return text
	}
	_, rest, ok := strings.Cut(text[i+len(handoffOutcome):], "\n")
	if !ok {
		return text
	}
	if strings.HasPrefix(rest, "\n"+checkHeading) {
		return text[:i]
	}
	if strings.HasPrefix(rest, handoffNext) && (strings.Contains(rest, "\n\nVerification coverage") || strings.Contains(rest, "\n\nEvidence:\n")) {
		return text[:i]
	}
	return text
}

// HandoffText renders the durable worker report, including stored check metadata.
func (handoff TaskReport) HandoffText() string {
	var out strings.Builder
	out.WriteString(handoff.Summary)
	if handoff.AccompanyingText != "" {
		out.WriteString("\n\n")
		out.WriteString(handoff.AccompanyingText)
	}
	if handoff.Outcome != "" {
		out.WriteString(handoffOutcome)
		out.WriteString(handoff.Outcome)
		if handoff.NextAction != "" {
			out.WriteByte('\n')
			out.WriteString(handoffNext)
			out.WriteString(handoff.NextAction)
		}
	}
	handoff.writeVerificationChecks(&out)
	writeHandoffList(&out, "Verification gaps", handoff.VerificationGaps)
	writeHandoffList(&out, "Evidence", handoff.Evidence)
	writeHandoffList(&out, "Execution evidence IDs", handoff.EvidenceIDs)
	writeHandoffList(&out, "Files", handoff.Files)
	if handoff.Verification != "" {
		out.WriteString("\n\nVerification:\n")
		out.WriteString(handoff.Verification)
	}
	writeHandoffList(&out, "Unfinished", handoff.Unfinished)
	writeHandoffList(&out, "Risks", handoff.Risks)
	return out.String()
}

func writeHandoffList(out *strings.Builder, heading string, items []string) {
	if len(items) == 0 {
		return
	}
	out.WriteString("\n\n")
	out.WriteString(heading)
	out.WriteString(":")
	for _, item := range items {
		out.WriteString("\n- ")
		out.WriteString(item)
	}
}

func (r TaskReport) writeVerificationChecks(out *strings.Builder) {
	out.WriteString("\n\n" + checkHeading + "\n")
	if len(r.Checks) == 0 {
		out.WriteString("- Not reported. Do not infer verification passed from task completion.")
		return
	}
	counts := r.EvidenceCounts()
	fmt.Fprintf(out, "- passed=%d; failed=%d; blocked=%d; not_run=%d", counts.Passed, counts.Failed, counts.Blocked, counts.NotRun)
	for _, check := range r.Checks {
		fmt.Fprintf(out, "\n- [%s] %s (method: %s)\n  Evidence: %s", check.Status, check.Name, check.Method, check.Evidence)
		if check.Entrypoint != "" {
			fmt.Fprintf(out, "\n  Entrypoint: %s", check.Entrypoint)
		}
		if check.Scope != "" {
			fmt.Fprintf(out, "\n  Scope: %s", check.Scope)
		}
		for _, limit := range check.Limitations {
			fmt.Fprintf(out, "\n  Limitation: %s", limit)
		}
	}
}

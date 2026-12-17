package agent

import "strings"

const (
	GoalNext   = "GOAL NEXT"
	GoalReview = "GOAL REVIEW"
	GoalDone   = "GOAL DONE"
)

// GoalMarker returns the last nonblank line of a candidate goal response.
func GoalMarker(answer string) string {
	answer = strings.TrimSpace(answer)
	return strings.TrimSpace(answer[strings.LastIndexByte(answer, '\n')+1:])
}

type GoalDecision struct {
	Answer    string
	Marker    string
	Proposal  string
	HasReport bool
}

func (d GoalDecision) Handoff() bool { return d.Marker == GoalNext || d.Marker == GoalReview }

// ParseGoalDecision accepts the existing last-line format at the model boundary.
func ParseGoalDecision(answer string) GoalDecision {
	d := GoalDecision{Answer: answer}
	switch marker := GoalMarker(answer); marker {
	case GoalNext, GoalReview, GoalDone:
		d.Marker = marker
	default:
		return d
	}
	body := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(answer), d.Marker))
	d.HasReport = body != ""
	if d.Marker == GoalReview {
		var proposals []string
		for line := range strings.SplitSeq(body, "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "GOAL PROPOSE:"); ok && strings.TrimSpace(v) != "" {
				proposals = append(proposals, strings.TrimSpace(v))
			}
		}
		d.Proposal = strings.Join(proposals, "\n")
	}
	return d
}

package protocol

import (
	"fmt"
	"strings"
)

// ValidateAnswers checks that every question received a valid user selection.
func (r QuestionReply) ValidateAnswers(questions []QuestionItem) error {
	answers := r.Answers
	if len(answers) != len(questions) {
		return fmt.Errorf("question reply is incomplete or has an invalid answer count; do not infer decisions or automatically repeat unchanged questions")
	}
	for i, q := range questions {
		if len(answers[i]) == 0 {
			return fmt.Errorf("questions[%d] was unanswered; do not infer a decision or automatically repeat the unchanged question", i)
		}
		if !q.Multiple && len(answers[i]) != 1 {
			return fmt.Errorf("questions[%d] accepts only one answer", i)
		}
		seen := make(map[string]bool, len(answers[i]))
		for _, answer := range answers[i] {
			answer = strings.TrimSpace(answer)
			if answer == "" || seen[answer] {
				return fmt.Errorf("questions[%d] has an empty or duplicate answer; do not infer a decision", i)
			}
			seen[answer] = true
			if !q.Custom {
				found := false
				for _, option := range q.Options {
					if answer == option.Label {
						found = true
						break
					}
				}
				if !found {
					return fmt.Errorf("questions[%d] answer must match a supplied option", i)
				}
			}
		}
	}
	return nil
}

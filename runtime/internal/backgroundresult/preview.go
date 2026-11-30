package backgroundresult

import (
	"encoding/json"

	"nekocode/protocol"
)

const TextLimit = 32 << 10
const structuredReviewBudget = 8 << 10
const truncatedSuffix = "\n[truncated; inspect saved task output]"

func BoundedText(text string) string {
	if len(text) > TextLimit {
		return protocol.SubagentTextPreview(text, TextLimit) + truncatedSuffix
	}
	return text
}

func ReviewPreview(review protocol.TaskReview) (*protocol.TaskReview, bool) {
	preview, complete, _ := reviewPreview(review)
	return preview, complete
}

// Build a notification projection only. Complete evidence is committed separately
// in the immutable runtime attempt record before this preview is published.
func reviewPreview(review protocol.TaskReview) (*protocol.TaskReview, bool, int) {
	data, err := json.Marshal(review)
	if err != nil || len(data) > structuredReviewBudget {
		preview := &protocol.TaskReview{
			TaskReport: protocol.TaskReport{
				Summary:    protocol.SubagentTextPreview(review.Summary, 1024),
				Outcome:    review.Outcome,
				NextAction: protocol.SubagentTextPreview(review.NextAction, 1024),
			},
			WorkspaceKind: review.WorkspaceKind,
			WorkspacePath: protocol.SubagentTextPreview(review.WorkspacePath, 1024),
			WorkspaceBase: protocol.SubagentTextPreview(review.WorkspaceBase, 256),
			SourceHead:    protocol.SubagentTextPreview(review.SourceHead, 256),
		}
		if len(review.Unfinished) > 0 {
			preview.Unfinished = []string{"Unfinished work recorded; see full canonical report."}
		}
		if len(review.VerificationGaps) > 0 {
			preview.VerificationGaps = []string{"Verification gaps recorded; see full canonical report."}
		}
		data, _ := json.Marshal(preview)
		return preview, false, len(data)
	}
	return review.Clone(), true, len(data)
}

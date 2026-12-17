package state

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"nekocode/protocol"
)

// IssueHistory is the prior comparison point while a resume is queued or
// running. It contains no worker text and grants no permission to retry.
type IssueHistory struct {
	Digest    string `json:"digest"`
	Sequence  int    `json:"sequence"`
	AttemptID string `json:"attempt_id"`
	Count     int    `json:"count"`
}

func (t *Task) canCompareIssues() bool {
	return t.AttemptSeq > 0 && t.AttemptID != "" && (t.Status == "completed" || t.Status == "partial")
}

func (t *Task) SameIssuesAttempts() int {
	h := t.Issues
	if t.Review == nil || !protocol.RepeatedIssues(h.Count) || h.Sequence != t.AttemptSeq || h.AttemptID != t.AttemptID || !t.canCompareIssues() {
		return 0
	}
	return h.Count
}

// Compare structured unsuccessful checks only. Prose, plans and report
// summaries are not evidence that an attempt repeated the same execution.
func IssueDigest(r *protocol.TaskReview) string {
	if r == nil {
		return ""
	}
	var items []string
	add := func(parts ...string) {
		raw, _ := json.Marshal(parts)
		items = append(items, string(raw))
	}
	for _, c := range r.Checks {
		if c.Status != "passed" {
			add("check", c.Status, c.Name, c.Method, c.Entrypoint, c.Scope)
		}
	}
	if len(items) == 0 {
		return ""
	}
	add("outcome", r.Outcome)
	slices.Sort(items)
	data, _ := json.Marshal(slices.Compact(items))
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (t *Task) RecordIssues(digest string) {
	prev := t.Issues
	t.Issues = IssueHistory{}
	if digest == "" || !t.canCompareIssues() {
		return
	}
	h := IssueHistory{Digest: digest, Sequence: t.AttemptSeq, AttemptID: t.AttemptID, Count: 1}
	if prev.Digest == digest && prev.Count > 0 && prev.Count <= prev.Sequence {
		switch {
		case prev.Sequence == h.Sequence && prev.AttemptID == h.AttemptID:
			h.Count = prev.Count
		case prev.Sequence == h.Sequence-1 && prev.AttemptID != h.AttemptID:
			h.Count = prev.Count + 1
		}
	}
	t.Issues = h
}

package protocol

import (
	"errors"
	"strings"
	"unicode/utf8"
)

const MaxResultPage = 12000

type ResultQuery struct {
	ID, AttemptID, Ref string
	Offset, Limit      int
}

type ResultPage struct {
	WorkspaceBase string `json:"workspace_base,omitempty"`
	SourceHead    string `json:"source_head,omitempty"`
	WorkspaceKind string `json:"workspace_kind,omitempty"`
	Isolation     string `json:"isolation,omitempty"`
	ID            string `json:"id"`
	AttemptID     string `json:"attempt_id"`
	Ref           string `json:"result_ref"`
	Status        string `json:"status"`
	Content       string `json:"content"`
	Offset        int    `json:"offset"`
	NextOffset    int    `json:"next_offset"`
	Total         int    `json:"total"`
	HasMore       bool   `json:"has_more"`
}

// ValidRange checks the requested offset and page size in Unicode code points.
func (q ResultQuery) ValidRange() bool {
	return q.Offset >= 0 && q.Limit >= 1 && q.Limit <= MaxResultPage
}

// Paginate fills the content and offsets of a page for an already selected attempt.
func (q ResultQuery) Paginate(content string, page ResultPage) (ResultPage, error) {
	if !q.ValidRange() {
		return ResultPage{}, errors.New("invalid result pagination")
	}
	page.Total = utf8.RuneCountInString(content)
	if q.Offset > page.Total {
		return ResultPage{}, errors.New("result offset exceeds total")
	}
	page.Offset = q.Offset
	page.NextOffset = q.Offset + min(q.Limit, page.Total-q.Offset)
	page.HasMore = page.NextOffset < page.Total
	// Decode only the requested page into new storage. WriteRune also
	// preserves the replacement character for each malformed input byte.
	var result strings.Builder
	for index := 0; index < page.NextOffset; index++ {
		r, width := utf8.DecodeRuneInString(content)
		content = content[width:]
		if index >= q.Offset {
			result.WriteRune(r)
		}
	}
	page.Content = result.String()
	return page, nil
}

// ResultNotReadyError distinguishes active work from a failed result read.
type ResultNotReadyError struct{ Status string }

func (e *ResultNotReadyError) Error() string {
	return "task result is not final (" + e.Status + "); wait for completion notification"
}

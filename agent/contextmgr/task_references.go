package contextmgr

import (
	"sort"

	"nekocode/protocol"
	"nekocode/provider/types"
)

// TaskReferences is a request-only view, not task state or permission to resume.
// The owner resolves lifecycle and attempt ordering before supplying this value.
type TaskReferences struct {
	GroupID     string          `json:"plan_id,omitempty"`
	SessionID   string          `json:"session_id"`
	Items       []TaskReference `json:"items"`
	Total       int             `json:"total"`
	Unavailable bool            `json:"unavailable,omitempty"`
}

type TaskReference struct {
	ID         string `json:"id"`
	Recorded   bool   `json:"recorded"`
	Profile    string `json:"profile,omitempty"`
	Title      string `json:"title,omitempty"`
	Status     string `json:"status"`
	AttemptID  string `json:"attempt_id,omitempty"`
	AttemptSeq int    `json:"attempt_seq,omitempty"`
}

// Snapshot preserves the untruncated count even when the provider omits Total.
func (refs TaskReferences) Snapshot() TaskReferences {
	refs.Total = max(refs.Total, len(refs.Items))
	refs.Items = append([]TaskReference{}, refs.Items[:min(len(refs.Items), MaxTaskReferences)]...)
	return refs
}

func (refs TaskReferences) message() types.Message {
	if refs.SessionID == "" || (len(refs.Items) == 0 && refs.Total == 0 && !refs.Unavailable) {
		return types.Message{}
	}
	refs = refs.Snapshot()
	for i := range refs.Items {
		refs.Items[i].Title = protocol.SubagentTextPreview(refs.Items[i].Title, 128)
		refs.Items[i].Profile = protocol.SubagentTextPreview(refs.Items[i].Profile, 64)
	}
	// The prefix length is monotone in encoded bytes: adding a full
	// item always costs more than the change in the omitted counter.
	render := func(n int) types.Message {
		page := refs
		page.Items = refs.Items[:n]
		return contextDataMessage(struct {
			Kind      string         `json:"kind"`
			Content   TaskReferences `json:"content"`
			Omitted   int            `json:"omitted"`
			QueryTool string         `json:"query_tool"`
		}{"task_references", page, refs.Total - n, "task_list"})
	}
	full := render(len(refs.Items))
	if len(full.Content) <= taskReferencesBytes {
		return full
	}
	firstTooLarge := sort.Search(len(refs.Items), func(n int) bool { return len(render(n).Content) > taskReferencesBytes })
	if firstTooLarge == 0 {
		return types.Message{}
	}
	return render(firstTooLarge - 1)
}

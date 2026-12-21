package protocol

// WorktreeRequest identifies a retained task, never a caller-supplied path.
type WorktreeRequest struct {
	Execute       bool
	DiscardTarget string
	Action        string
	SessionID     string
	TaskID        string
	All           bool
	Cursor        string
	PatchID       string
	Discard       bool
}

type WorktreeItem struct {
	Summary        WorktreeChanges `json:"summary,omitzero"`
	AppliedPatchID string          `json:"applied_patch_id,omitempty"`
	Title          string          `json:"title,omitempty"`
	Repository     string          `json:"repository,omitempty"`
	Status         string          `json:"status,omitempty"`
	Reason         string          `json:"reason,omitempty"`
	SessionID      string          `json:"session_id"`
	TaskID         string          `json:"task_id"`
	Path           string          `json:"path,omitempty"`
	Base           string          `json:"base,omitempty"`
	SourceHead     string          `json:"source_head,omitempty"`
	Snapshot       bool            `json:"snapshot,omitempty"`
	Removing       bool            `json:"removing,omitempty"`
	Session        string          `json:"session,omitempty"`
	Registration   string          `json:"registration,omitempty"`
	Changes        string          `json:"changes,omitempty"`
}

type WorktreeVerification struct {
	Empty   bool `json:"empty"`
	Forward bool `json:"forward"`
	Reverse bool `json:"reverse"`
}

type WorktreeResult struct {
	SessionID    string                `json:"session_id"`
	TaskID       string                `json:"task_id,omitempty"`
	Items        []WorktreeItem        `json:"items,omitzero"`
	PatchID      string                `json:"patch_id,omitempty"`
	Patch        string                `json:"patch,omitempty"`
	PatchBase64  string                `json:"patch_base64,omitempty"`
	NextCursor   string                `json:"next_cursor,omitempty"`
	Verification *WorktreeVerification `json:"verification,omitempty"`
	Applied      *bool                 `json:"applied,omitempty"`
	Removed      bool                  `json:"removed,omitempty"`
}

// WorktreeChanges is a host observation at handoff or application time.
// Changed records a checkout delta independently of task status or manual integration.
// Applied records a previous exact patch application. Neither state certifies test results.
type WorktreeChanges struct {
	State   string `json:"state,omitempty"`
	Files   int    `json:"files"`
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
	Binary  int    `json:"binary,omitempty"`
}

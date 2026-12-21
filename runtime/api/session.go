package api

// SessionMeta is a lightweight descriptor for a persisted session.
type SessionMeta struct {
	Name              string `json:"name,omitempty"`
	ID                string `json:"id"`
	CWD               string `json:"cwd"`
	CreatedAt         int64  `json:"createdAt"`
	UpdatedAt         int64  `json:"updatedAt"`
	MsgCount          int    `json:"msgCount"`
	ForkedFrom        string `json:"forkedFrom,omitempty"`
	ForkSourceDeleted bool   `json:"forkSourceDeleted,omitempty"`
}

// DisplayMessage is a persistent conversation projection for interaction
// surfaces.
type DisplayMessage struct {
	RoleID          string `json:"roleId,omitempty"`
	RoleDisplayName string `json:"roleDisplayName,omitempty"`
	// Sequence is the last raw transcript sequence in this display group.
	Sequence  int            `json:"sequence,omitempty"`
	Role      string         `json:"role"`
	Content   string         `json:"content"`
	Reasoning string         `json:"reasoning,omitempty"`
	Blocks    []DisplayBlock `json:"blocks,omitempty"`
	Images    []ImageRef     `json:"images,omitempty"`
}

type DisplayBlock struct {
	CallID      string `json:"callId,omitempty"`
	Summary     bool   `json:"summary,omitempty"`
	ToolName    string `json:"toolName"`
	Args        string `json:"args,omitempty"`
	Content     string `json:"content"`
	IsError     bool   `json:"isError,omitempty"`
	ErrorKind   string `json:"errorKind,omitempty"`
	FileChanged bool   `json:"fileChanged,omitempty"`
}

type ImageRef struct {
	Path   string `json:"path"`
	URL    string `json:"url,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

// SessionMessagePage is a page of visible messages, including coalesced tool
// turns. Offsets count display messages, rather than raw transcript entries.
type SessionMessagePage struct {
	Messages   []DisplayMessage `json:"messages"`
	NextOffset int              `json:"next_offset"`
	HasMore    bool             `json:"has_more"`
	Total      int              `json:"total"`
}

// SessionHistoryWindow uses exclusive raw-sequence cursors. A zero cursor
// reads the newest window; Before can be reused after new messages arrive.
type SessionHistoryWindow struct {
	// A provider that reads the session ID with the transcript can identify
	// the snapshot even if the user switches away and back during projection.
	SessionID *string          `json:"session_id,omitempty"`
	Messages  []DisplayMessage `json:"messages"`
	Before    int              `json:"before"`
	End       int              `json:"end"`
	HasMore   bool             `json:"has_more"`
	Total     int              `json:"total"`
}

// RetainsToolOutput identifies tools whose results remain visible after the turn.
func RetainsToolOutput(name string) bool {
	switch name {
	case "edit", "diff", "write", "shell", "process", "task_batch":
		return true
	}
	return false
}

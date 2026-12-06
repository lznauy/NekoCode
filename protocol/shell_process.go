package protocol

import "time"

// ShellProcess describes a managed command in a session. ID identifies
// a single launch even if a later command reuses the same display name.
type ShellProcess struct {
	ID, Name, Command, Actor, Status string
	StartedAt, EndedAt               time.Time
	RunID, AttemptID, CallID         string
	OutputPath                       string `json:",omitempty"`
	Duration                         string
	ExitCode                         int
	LogTail                          string
	LogClipped                       bool
}

// ShellProcessPage contains list summaries and, when requested, a single detail.
type ShellProcessPage struct {
	Rows          []ShellProcess
	Detail        *ShellProcess
	Offset, Total int
}

// ShellProcessWindow clamps a requested page to the last available page.
func ShellProcessWindow(total, offset, limit int) (int, int) {
	limit = max(1, limit)
	start := min(max(0, offset), max(0, total-1)/limit*limit)
	return start, start + min(limit, total-start)
}

// PageShellProcesses adapts a complete, sorted list from an older inspector.
func PageShellProcesses(rows []ShellProcess, detail string, offset, limit int) ShellProcessPage {
	start, end := ShellProcessWindow(len(rows), offset, limit)
	page := ShellProcessPage{Offset: start, Total: len(rows), Rows: append([]ShellProcess(nil), rows[start:end]...)}
	if detail != "" {
		for _, row := range rows {
			if row.ID == detail {
				page.Detail = &row
				break
			}
		}
	}
	for i := range page.Rows {
		page.Rows[i].OutputPath, page.Rows[i].LogTail = "", ""
	}
	return page
}

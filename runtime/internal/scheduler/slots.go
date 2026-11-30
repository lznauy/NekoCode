package scheduler

import (
	"iter"
)

// Slots tracks execution reservations in dispatch order. Its owner serializes
// selection, durable admission and release under the same mutation lock.
type Slots struct {
	active     int
	lastGroup  string
	workspaces map[string]bool
}

type Candidate struct {
	Group, Workspace, Status, Isolation string
	ReadOnly, WorkspaceBusy             bool
}

func (s *Slots) Active() int { return s.active }

func (s *Slots) Start(c Candidate) {
	s.active++
	s.lastGroup = c.Group
	if !c.ReadOnly {
		if s.workspaces == nil {
			s.workspaces = make(map[string]bool)
		}
		s.workspaces[c.Workspace] = true
	}
}

func (s *Slots) Finish(c Candidate) {
	s.active--
	if !c.ReadOnly {
		delete(s.workspaces, c.Workspace)
	}
}

func (s *Slots) blocked(c Candidate, foregroundWriter bool) string {
	if !c.ReadOnly {
		if foregroundWriter && c.Isolation != "worktree" {
			return "foreground_writer"
		}
		if s.workspaces[c.Workspace] {
			return "workspace_busy"
		}
	}
	return ""
}

func (s *Slots) Reason(c Candidate, limit int, foregroundWriter bool) string {
	switch c.Status {
	case "waiting_dependencies":
		return c.Status
	case "queued":
	default:
		return ""
	}
	if c.WorkspaceBusy {
		return "workspace_busy"
	}
	if reason := s.blocked(c, foregroundWriter); reason != "" {
		return reason
	}
	if s.active >= limit {
		return "concurrency_limit"
	}
	return "dispatch_pending"
}

// Candidates visits eligible work once, preferring groups other than the last
// admitted group. A previous failed cross-process workspace probe is retried.
func (s *Slots) Candidates(order []string, lookup func(string) Candidate, foregroundWriter bool) iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, sameGroup := range []bool{false, true} {
			for _, id := range order {
				c := lookup(id)
				if (c.Group == s.lastGroup) != sameGroup || c.Status != "queued" || s.blocked(c, foregroundWriter) != "" {
					continue
				}
				if !yield(id) {
					return
				}
			}
		}
	}
}

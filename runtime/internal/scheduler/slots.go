package scheduler

import (
	"iter"
)

// Slots tracks execution reservations in dispatch order. Its owner serializes
// selection, durable admission and release under the same mutation lock.
type Slots struct {
	active    int
	lastGroup string
}

type Candidate struct {
	Group, Status string
}

func (s *Slots) Active() int { return s.active }

func (s *Slots) Start(c Candidate) {
	s.active++
	s.lastGroup = c.Group
}

func (s *Slots) Finish() { s.active-- }

func (s *Slots) Reason(c Candidate, limit int) string {
	switch c.Status {
	case "waiting_dependencies":
		return c.Status
	case "queued":
	default:
		return ""
	}
	if s.active >= limit {
		return "concurrency_limit"
	}
	return "dispatch_pending"
}

// Candidates visits eligible work once, preferring groups other than the last
// admitted group.
func (s *Slots) Candidates(order []string, lookup func(string) Candidate) iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, sameGroup := range []bool{false, true} {
			for _, id := range order {
				c := lookup(id)
				if (c.Group == s.lastGroup) != sameGroup || c.Status != "queued" {
					continue
				}
				if !yield(id) {
					return
				}
			}
		}
	}
}

package scheduler

// A plan ID is local to its parent session. Legacy ungrouped tasks share a
// single line within that session.
type workline struct{ session, group string }

// Slots tracks execution reservations in dispatch order. Its owner serializes
// selection, durable admission and release under the same mutation lock.
type Slots struct {
	active  int
	running map[workline]int
	waiting map[workline]uint64
	turn    uint64
	last    workline
}

type Candidate struct {
	SessionID, Group, Status string
	// Sequence orders accepted attempts independently of task history.
	Sequence uint64
}

func (c Candidate) line() workline { return workline{c.SessionID, c.Group} }
func (s *Slots) Active() int       { return s.active }

func (s *Slots) Start(c Candidate) {
	if s.running == nil {
		s.running = make(map[workline]int)
	}
	s.active++
	s.turn++
	s.last = c.line()
	s.running[s.last]++
	delete(s.waiting, s.last)
}

func (s *Slots) Finish(c Candidate) {
	line := c.line()
	s.active--
	s.running[line]--
	if s.running[line] == 0 {
		delete(s.running, line)
	}
}

func (s *Slots) Reason(status string, limit int) string {
	switch status {
	case "waiting_dependencies":
		return status
	case "queued":
	default:
		return ""
	}
	if s.active >= limit {
		return "concurrency_limit"
	}
	return "dispatch_pending"
}

// Next lends every idle slot to runnable work. Prefer the least occupied
// workline, then the one waiting longest since its last admission. Only Start
// consumes a turn, so a failed receipt write cannot skip a waiting line.
func (s *Slots) Next(order []string, lookup func(string) Candidate) string {
	var best string
	var chosen Candidate
	var waiting map[workline]uint64
	for _, id := range order {
		c := lookup(id)
		if c.Status != "queued" {
			continue
		}
		if waiting == nil {
			waiting = make(map[workline]uint64)
		}
		key := c.line()
		since, ok := s.waiting[key]
		if !ok {
			since = s.turn
		}
		waiting[key] = since
		if best == "" || s.prefer(c, chosen, waiting) {
			best, chosen = id, c
		}
	}
	// Drop lines whose last queued attempt was cancelled or removed.
	s.waiting = waiting
	return best
}

func (s *Slots) prefer(a, b Candidate, waiting map[workline]uint64) bool {
	x, y := a.line(), b.line()
	if s.running[x] != s.running[y] {
		return s.running[x] < s.running[y]
	}
	if waiting[x] != waiting[y] {
		return waiting[x] < waiting[y]
	}
	// A competitor that arrived while the only slot was occupied gets a
	// turn before the previous owner takes another job.
	if s.turn > 0 && x != y && (x == s.last || y == s.last) {
		return y == s.last
	}
	return a.Sequence < b.Sequence
}

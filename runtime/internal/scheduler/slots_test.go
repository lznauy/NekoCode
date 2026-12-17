package scheduler

import (
	"testing"
)

func TestBackgroundQueueReasons(t *testing.T) {
	var slots Slots
	slots.Start(Candidate{Group: "a"})
	for _, tc := range []struct {
		status string
		limit  int
		want   string
	}{
		{"waiting_dependencies", 2, "waiting_dependencies"},
		{"queued", 1, "concurrency_limit"}, {"queued", 2, "dispatch_pending"}, {"running", 1, ""},
	} {
		if got := slots.Reason(tc.status, tc.limit); got != tc.want {
			t.Fatalf("%+v: %s", tc, got)
		}
	}
}

func TestBackloggedWorklinesRotateWithoutStarvation(t *testing.T) {
	var slots Slots
	order := []string{"a", "b", "c", "d"}
	lookup := func(id string) Candidate { return Candidate{SessionID: "parent", Group: id, Status: "queued"} }
	for round := range 40 {
		want := order[round%len(order)]
		for range 2 { // A failed admission or repeated selection consumes no turn.
			if got := slots.Next(order, lookup); got != want {
				t.Fatalf("turn %d got %q want %q", round, got, want)
			}
		}
		c := lookup(want)
		slots.Start(c)
		slots.Finish(c)
	}
	if slots.Active() != 0 || len(slots.running) != 0 {
		t.Fatal("slot leak")
	}
	if slots.Next(nil, lookup) != "" || len(slots.waiting) != 0 {
		t.Fatal("stale waiting lines")
	}
}

func TestWorklineCapacityAndAttemptOrder(t *testing.T) {
	var s Slots
	jobs := map[string]Candidate{
		"old":     {SessionID: "A", Group: "plan", Status: "queued", Sequence: 5},
		"new":     {SessionID: "A", Group: "plan", Status: "queued", Sequence: 3},
		"other":   {SessionID: "B", Group: "plan", Status: "queued", Sequence: 4},
		"waiting": {SessionID: "A", Group: "blocked", Status: "waiting_dependencies", Sequence: 1},
	}
	order := []string{"waiting", "old", "new", "other"}
	choose := func(want string) {
		t.Helper()
		if got := s.Next(order, func(id string) Candidate { return jobs[id] }); got != want {
			t.Fatalf("got %s want %s", got, want)
		}
	}
	choose("new")
	s.Start(jobs["new"])
	delete(jobs, "new")
	// Same plan ID in a different session owns a separate share.
	choose("other")
	s.Start(jobs["other"])
	b := jobs["other"]
	delete(jobs, "other")
	choose("old")
	s.Start(jobs["old"])
	// A has two slots, B one. Make B the last starter with no net
	// occupancy change. Occupancy still takes precedence over recency.
	s.Finish(b)
	s.Start(b)
	jobs["other"] = b
	choose("other")
	s.Finish(b)
	s.Finish(jobs["old"])
	s.Finish(jobs["old"])
	if s.Active() != 0 || len(s.running) != 0 {
		t.Fatal(s)
	}
}

func TestNewWorklineGetsNextSingleSlot(t *testing.T) {
	var slots Slots
	a := Candidate{SessionID: "s", Group: "a", Status: "queued"}
	slots.Start(a)
	slots.Finish(a)
	got := slots.Next([]string{"a", "b"}, func(id string) Candidate { return Candidate{SessionID: "s", Group: id, Status: "queued"} })
	if got != "b" {
		t.Fatalf("queued backlog displaced a new workline: %q", got)
	}
}

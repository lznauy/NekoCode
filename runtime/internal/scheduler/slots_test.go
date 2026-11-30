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
		if got := slots.Reason(Candidate{Status: tc.status}, tc.limit); got != tc.want {
			t.Fatalf("%+v: %s", tc, got)
		}
	}
}

package scheduler

import (
	"testing"
)

func TestBackgroundQueueReasons(t *testing.T) {
	var slots Slots
	slots.Start(Candidate{Workspace: "shared"})
	for _, tc := range []struct {
		status, workspace  string
		reader, foreground bool
		want               string
	}{
		{"waiting_dependencies", "shared", false, true, "waiting_dependencies"},
		{"queued", "shared", false, true, "foreground_writer"},
		{"queued", "shared", false, false, "workspace_busy"},
		{"queued", "separate", false, false, "concurrency_limit"},
		{"queued", "shared", true, true, "concurrency_limit"},
		{"running", "shared", false, true, ""},
	} {
		c := Candidate{Status: tc.status, Workspace: tc.workspace, ReadOnly: tc.reader}
		if got := slots.Reason(c, 1, tc.foreground); got != tc.want {
			t.Fatalf("%+v: %q", tc, got)
		}
	}
}

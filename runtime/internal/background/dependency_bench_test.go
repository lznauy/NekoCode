package background

import (
	"fmt"
	"testing"

	backgroundstate "nekocode/runtime/internal/background/state"
)

// Empty storage paths measure dependency resolution and snapshot assembly
// without filesystem latency. All cases reuse the same history order.
func BenchmarkDependencyCascade(b *testing.B) {
	for _, shape := range []string{"reverse", "forward", "branches", "waiting"} {
		b.Run(shape, func(b *testing.B) {
			s := &Service{entries: make(map[string]*backgroundEntry)}
			const n = backgroundQueueLimit
			for i := range n {
				id := fmt.Sprint(i)
				upstream := i + 1
				if shape == "forward" {
					upstream = i - 1
				}
				if shape == "branches" {
					// Binary tree with the root last in history.
					upstream = n - 1 - (n-2-i)/2
				}
				after := []string{fmt.Sprint(upstream)}
				if shape == "branches" && i == n-1 {
					after = []string{"missing"}
				}
				if shape == "waiting" && i == n-1 {
					after = []string{"running"}
				}
				s.order = append(s.order, id)
				s.entries[id] = &backgroundEntry{Task: backgroundstate.Task{ID: id, SessionID: "s", After: after}}
			}
			want := n
			if shape == "waiting" {
				want = 0
				s.entries["running"] = &backgroundEntry{Task: backgroundstate.Task{ID: "running", SessionID: "s", Status: "running"}}
				s.order = append(s.order, "running")
			}
			s.lockMutation()
			defer s.unlockMutation()
			b.ReportAllocs()
			for b.Loop() {
				for _, id := range s.order[:n] {
					s.entries[id].Status = "waiting_dependencies"
				}
				blocked, err := s.resolveDependenciesLocked(1, &workReleases{})
				if err != nil || len(blocked) != want {
					b.Fatalf("blocked=%d err=%v", len(blocked), err)
				}
			}
		})
	}
}

package history

import (
	controlruntime "nekocode/runtime"
)

// Model owns one session's page cursors and uncommitted turns. Only the
// main update loop mutates it. A worker receives a snapshot via Request.
type Model struct {
	Page, Before, Total int
	Paging, Dirty       bool
	Input               string
	Telemetry           *controlruntime.MetricsSnapshot
	cursors             []int
	turnHistoryAfter    int
	refreshTurn         *completedTurn
	transientTurns      []*completedTurn
}

func (m *Model) BeginTurn() {
	m.Telemetry = nil
	m.refreshTurn = nil
	m.Input = ""
	m.turnHistoryAfter = m.Total
}

func (m *Model) PendingCount() int { return len(m.transientTurns) }

func (m *Model) PendingBytes() int {
	total := 0
	for _, t := range m.transientTurns {
		total += t.retainedBytes
	}
	return total
}

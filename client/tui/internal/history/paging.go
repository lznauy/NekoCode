package history

import (
	"slices"

	controlruntime "nekocode/runtime"
)

func (m *Model) Target(lines int) (before, page int, ok bool) {
	target := m.Page - 1
	if lines < 0 {
		target = m.Page + 1
	}
	if target < 0 || target >= len(m.cursors) {
		return 0, 0, false
	}
	return m.cursors[target], target, true
}

func (m *Model) Request(session string, before, page, lines, width, height int) Window {
	w := Window{SessionID: session, RequestBefore: before, PageIndex: page, ScrollLines: lines, Width: width, Height: height,
		previousStart: m.Before, pendingTurns: slices.Clone(m.transientTurns)}
	if before == 0 && page == 0 {
		w.turn, w.telemetry = m.refreshTurn, m.Telemetry
	}
	return w
}

func (m *Model) Stale(w Window) bool {
	return w.StaleSession || (w.telemetry != nil && w.telemetry != m.Telemetry) ||
		(w.turn != nil && w.turn != m.refreshTurn)
}

// Accept preserves the current page when the older prefix is entirely hidden.
func (m *Model) Accept(w Window) bool {
	if w.ScrollLines < 0 && w.Messages.Len() == 0 {
		m.cursors = m.cursors[:w.PageIndex]
		return false
	}
	m.transientTurns = w.pendingTurns
	m.Paging = true
	m.Page, m.Before, m.Total = w.PageIndex, w.Raw.Before, w.Raw.Total
	m.cursors = append(m.cursors[:w.PageIndex], w.RequestBefore)
	if w.Raw.HasMore {
		m.cursors = append(m.cursors, olderHistoryCursor(w.Raw))
	}
	return true
}

// Retain the older half of the visible messages when sliding backward.
// End at a projected message boundary, never halfway through a tool batch.
func olderHistoryCursor(page controlruntime.SessionHistoryWindow) int {
	if n := len(page.Messages); n > 1 {
		i := n/2 - 1
		if i+1 < n-1 && page.Messages[i].Role == "user" && page.Messages[i+1].Role == "assistant" {
			i++
		}
		end := page.Messages[i].Sequence
		if end >= page.Before && end < page.End {
			return end + 1
		}
	}
	return page.Before
}

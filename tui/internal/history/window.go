package history

import (
	"fmt"
	"slices"

	"nekocode/internal/i18n"
	controlruntime "nekocode/runtime"
	"nekocode/tui/components"
	"nekocode/tui/styles"
)

const (
	maxHistoryWindowBytes = 8 << 20
	maxHistoryStitchSteps = 16
)

type Reader interface {
	CurrentSessionID() string
	SessionHistoryWindow(before, limit int) (controlruntime.SessionHistoryWindow, error)
}

type Window struct {
	SessionID     string
	StaleSession  bool
	pendingTurns  []*completedTurn
	turn          *completedTurn
	telemetry     *controlruntime.MetricsSnapshot
	Raw           controlruntime.SessionHistoryWindow
	PageIndex     int
	RequestBefore int
	ScrollLines   int
	previousStart int
	Messages      *components.Messages
	Width, Height int
	Err           error
}

// Skip pages made entirely of internal records. The raw cursor must always
// move backwards, even on a page with no visible messages.
func (load *Window) readWindow(rt Reader, limit int) (controlruntime.SessionHistoryWindow, error) {
	return load.readWindowFrom(rt, load.RequestBefore, limit)
}

func (load *Window) readWindowFrom(rt Reader, cursor, limit int) (controlruntime.SessionHistoryWindow, error) {
	for {
		page, err := rt.SessionHistoryWindow(cursor, limit)
		if err != nil {
			return page, err
		}
		if page.SessionID != nil && *page.SessionID != load.SessionID {
			load.StaleSession = true
			return page, nil
		}
		if page.HasMore && (page.Before < 1 || cursor > 0 && page.Before >= cursor) {
			return page, fmt.Errorf("history cursor did not advance")
		}
		for _, msg := range page.Messages {
			if msg.Sequence <= 0 {
				return page, fmt.Errorf("session history message is missing its sequence")
			}
		}
		if len(page.Messages) > 0 || !page.HasMore {
			return page, nil
		}
		cursor = page.Before
	}
}

func (load *Window) Read(rt Reader, language i18n.Language) {
	previousStart := load.previousStart
	if rt.CurrentSessionID() != load.SessionID {
		load.StaleSession = true
		return
	}
	sty := styles.DefaultStyles()
	limit, ceiling := 100, 1000
	var turnEnd int
	for {
		page, err := load.readWindow(rt, limit)
		if err != nil || load.StaleSession {
			load.Err = err
			return
		}
		canGrow := page.HasMore && page.End-page.Before+1 >= limit && limit < ceiling
		// If a byte cap consumes the overlap, retry from the previous edge.
		if load.ScrollLines < 0 && page.Before >= previousStart && load.RequestBefore > previousStart && canGrow {
			limit = min(ceiling, limit*2)
			continue
		}
		// Only follow the first cut turn. Following every leading assistant
		// would expand ordinary multi-turn sessions to the maximum size.
		if turnEnd == 0 && len(page.Messages) > 0 {
			first := page.Messages[0]
			if first.Role == "assistant" && (len(page.Messages) == 1 || len(first.Blocks) > 0) {
				turnEnd = first.Sequence
			}
		}
		history, pending := withCompletedTurns(page, load.pendingTurns, load.turn, load.telemetry)
		prepared := components.NewMessages(load.Width, load.Height, &sty)
		prepared.SetLanguage(language)
		prepared.ReplaceHistoryWindow(history, page.Before, page.End, page.Total, page.HasMore, load.PageIndex > 0)
		if limit > 1 && prepared.HistoryWindowBytes(history) > maxHistoryWindowBytes {
			limit = max(1, limit/2)
			ceiling = limit
			continue
		}
		// Hundreds of tool records can render as one compact assistant item.
		cut := turnEnd > 0 && len(page.Messages) > 0 && page.Messages[0].Sequence >= turnEnd
		if canGrow && (cut || prepared.TotalContentHeight() <= load.Height) {
			limit = min(ceiling, limit*2)
			continue
		}
		// When a raw disk-byte cap or the per-request ceiling stops a single
		// read before the viewport is filled — and the loaded chunk actually
		// collapsed multiple raw records / tool calls into a short summary —
		// stitch older chunks backward until the viewport fills or the memory
		// budget is reached.
		for stitched := 0; stitched < maxHistoryStitchSteps && page.HasMore; stitched++ {
			if prepared.HistoryWindowBytes(history) >= maxHistoryWindowBytes {
				break
			}
			needOverlap := load.ScrollLines < 0 && page.Before >= previousStart && load.RequestBefore > previousStart
			cut = turnEnd > 0 && len(page.Messages) > 0 && page.Messages[0].Sequence >= turnEnd
			collapsed := hasCollapsedToolHistory(page)
			if !needOverlap && !cut && (!collapsed || prepared.TotalContentHeight() > load.Height) {
				break
			}
			older, err := load.readWindowFrom(rt, page.Before, min(ceiling, max(limit, 200)))
			if err != nil || load.StaleSession {
				load.Err = err
				return
			}
			merged := mergeOlderHistoryPage(older, page)
			mergedHistory, mergedPending := withCompletedTurns(merged, load.pendingTurns, load.turn, load.telemetry)
			candidate := components.NewMessages(load.Width, load.Height, &sty)
			candidate.SetLanguage(language)
			candidate.ReplaceHistoryWindow(mergedHistory, merged.Before, merged.End, merged.Total, merged.HasMore, load.PageIndex > 0)
			if candidate.HistoryWindowBytes(mergedHistory) > maxHistoryWindowBytes {
				break
			}
			page, history, pending, prepared = merged, mergedHistory, mergedPending, candidate
		}
		if load.ScrollLines < 0 && page.Before >= previousStart && load.RequestBefore > previousStart {
			load.RequestBefore = previousStart
			continue
		}
		load.Messages, load.Raw, load.pendingTurns = prepared, page, pending
		return
	}
}

func hasCollapsedToolHistory(page controlruntime.SessionHistoryWindow) bool {
	for _, msg := range page.Messages {
		if len(msg.Blocks) > 0 {
			return true
		}
	}
	return false
}

func canMergeSplitAssistantTurn(older, newer controlruntime.DisplayMessage) bool {
	return older.Role == "assistant" && newer.Role == "assistant" &&
		older.Content == "" &&
		older.RoleID == newer.RoleID &&
		older.RoleDisplayName == newer.RoleDisplayName &&
		len(older.Blocks) > 0 && len(newer.Blocks) > 0
}

func mergeOlderHistoryPage(older, current controlruntime.SessionHistoryWindow) controlruntime.SessionHistoryWindow {
	merged := current
	if older.Before > 0 && (merged.Before == 0 || older.Before < merged.Before) {
		merged.Before = older.Before
	}
	merged.HasMore = older.HasMore
	if older.Total > merged.Total {
		merged.Total = older.Total
	}
	switch {
	case len(older.Messages) == 0:
		return merged
	case len(current.Messages) == 0:
		merged.Messages = slices.Clone(older.Messages)
		return merged
	}
	olderLast := older.Messages[len(older.Messages)-1]
	currentFirst := current.Messages[0]
	if canMergeSplitAssistantTurn(olderLast, currentFirst) {
		combined := currentFirst
		combined.Blocks = append(slices.Clone(olderLast.Blocks), currentFirst.Blocks...)
		if olderLast.Reasoning != "" {
			if combined.Reasoning == "" {
				combined.Reasoning = olderLast.Reasoning
			} else {
				combined.Reasoning = olderLast.Reasoning + "\n\n" + combined.Reasoning
			}
		}
		out := make([]controlruntime.DisplayMessage, 0, len(older.Messages)+len(current.Messages)-1)
		out = append(out, older.Messages[:len(older.Messages)-1]...)
		out = append(out, combined)
		out = append(out, current.Messages[1:]...)
		merged.Messages = out
		return merged
	}
	out := make([]controlruntime.DisplayMessage, 0, len(older.Messages)+len(current.Messages))
	out = append(out, older.Messages...)
	out = append(out, current.Messages...)
	merged.Messages = out
	return merged
}

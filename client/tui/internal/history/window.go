package history

import (
	"fmt"

	"nekocode/client/tui/components"
	"nekocode/client/tui/styles"
	"nekocode/internal/i18n"
	controlruntime "nekocode/runtime"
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
	cursor := load.RequestBefore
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
		if load.ScrollLines < 0 && page.Before >= previousStart && load.RequestBefore > previousStart {
			if canGrow {
				limit = min(ceiling, limit*2)
			} else {
				load.RequestBefore = previousStart
			}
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
		if limit > 1 && prepared.HistoryWindowBytes(history) > 8<<20 {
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
		load.Messages, load.Raw, load.pendingTurns = prepared, page, pending
		return
	}
}

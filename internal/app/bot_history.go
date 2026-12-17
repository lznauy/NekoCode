package app

import (
	"context"
	"errors"
	"fmt"

	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/session"
)

var errSessionChanged = errors.New("session changed")

func (s *sessionState) exportHistory(ctx context.Context, _ string) string {
	if err := ctx.Err(); err != nil {
		return "Export cancelled: " + err.Error()
	}
	s.mu.RLock()
	transcript := s.store.ActiveTranscript(s.ctxMgr)
	s.mu.RUnlock()
	path, count, err := transcript.Export(ctx, "")
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "Export cancelled: " + err.Error()
	}
	if err != nil {
		return fmt.Sprintf("Failed to %v", err)
	}
	if protocol.HasCommandStatusDisplay(ctx) {
		return path
	}
	return fmt.Sprintf("Context exported to %s (%d messages)", path, count)
}

// HistoryPage returns a bounded raw page. Zero cursor starts at the newest
// sequence; subsequent cursors remain stable when newer messages are appended.
func (b *Bot) HistoryPage(before, limit, maxBytes int) (session.HistoryPage, error) {
	b.sessions.mu.RLock()
	defer b.sessions.mu.RUnlock()
	page, err := b.sessions.store.ActiveHistoryPage(b.sessions.ctxMgr, before, limit, maxBytes)
	page.SessionID = b.CurrentSessionID()
	return page, err
}

// HistoryRecords reads selected raw messages from the same session without page headers.
func (b *Bot) HistoryRecords(id string, sequences []int) (map[int]types.Message, error) {
	b.sessions.mu.RLock()
	defer b.sessions.mu.RUnlock()
	if id != b.CurrentSessionID() {
		return nil, errSessionChanged
	}
	records, durable, base, err := b.sessions.ctxMgr.TranscriptRecords(sequences)
	if err != nil || len(durable) == 0 {
		return records, err
	}
	messages, err := b.sessions.store.HistoryRecords(durable, base)
	if err != nil {
		return nil, err
	}
	for i, seq := range durable {
		records[seq] = messages[i]
	}
	return records, nil
}

// WalkSessionHistory reads a consistent chronological transcript, including
// the pending tail, without materializing the durable history in memory.
func (b *Bot) WalkSessionHistory(ctx context.Context, id string, visit func(types.Message) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s := &b.sessions
	s.mu.RLock()
	if id != b.CurrentSessionID() {
		s.mu.RUnlock()
		return errSessionChanged
	}
	transcript := s.store.ActiveTranscript(s.ctxMgr)
	s.mu.RUnlock()
	return transcript.Walk(ctx, visit)
}

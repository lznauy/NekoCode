package core

import (
	"context"
	"encoding/json"
	"errors"

	"nekocode/bot/provider/types"
	"nekocode/bot/session"
)

// HistoryPage returns a bounded raw page. Zero cursor starts at the newest
// sequence; subsequent cursors remain stable when newer messages are appended.
func (b *Bot) HistoryPage(before, limit, maxBytes int) (session.HistoryPage, error) {
	if before < 0 || limit < 1 || limit > 1000 || maxBytes < 1 {
		return session.HistoryPage{}, errors.New("invalid history page")
	}
	b.historyMu.RLock()
	defer b.historyMu.RUnlock()
	page, err := b.historyPageLocked(before, limit, maxBytes)
	page.SessionID = b.CurrentSessionID()
	return page, err
}

// Caller holds historyMu to keep raw records bound to one session.
func (b *Bot) historyPageLocked(before, limit, maxBytes int) (session.HistoryPage, error) {
	base, tail, lazy := b.ctxMgr.TranscriptTail()
	if !lazy {
		base = 0
	}
	total := base + len(tail)
	end := total
	if before > 0 {
		end = min(end, before-1)
	}
	if end <= base {
		page, err := b.sess.HistoryPage(before, limit, maxBytes, base)
		page.Total = total
		return page, err
	}
	first := end
	bytes := 0
	for seq := end; seq > base && end-seq < limit; seq-- {
		data, _ := json.Marshal(tail[seq-base-1])
		if bytes > 0 && bytes+len(data) > maxBytes {
			break
		}
		bytes += len(data)
		first = seq
	}
	out := session.HistoryPage{End: end, Before: first, HasMore: first > 1, Total: total, Messages: append([]types.Message(nil), tail[first-base-1:end-base]...)}
	if first == base+1 && len(out.Messages) < limit && base > 0 && bytes < maxBytes {
		older, err := b.sess.HistoryPageWithinBudget(base+1, limit-len(out.Messages), maxBytes-bytes, base)
		if err != nil {
			return out, err
		}
		if len(older.Messages) > 0 {
			out.Messages = append(older.Messages, out.Messages...)
			out.Before = older.Before
			out.HasMore = older.HasMore
		}
	}
	// A page starting in the pending tail may need its batch header from
	// either side of the durable watermark. A joined durable page already
	// carries its header, if one belongs to its first record.
	if out.Before <= base || len(out.Messages) == 0 || !out.Messages[0].ContinuesToolBatch() {
		return out, nil
	}
	for i := first - base - 2; i >= 0; i-- {
		if tail[i].ContinuesToolBatch() {
			continue
		}
		if tail[i].Role == "assistant" && len(tail[i].ToolCalls) != 0 {
			header := tail[i].ToolCallHeader()
			out.Messages = append([]types.Message{header}, out.Messages...)
		}
		return out, nil
	}
	if base > 0 {
		older, err := b.sess.HistoryPage(base+1, 1, maxBytes, base)
		if err != nil {
			return out, err
		}
		if len(older.Messages) > 0 {
			header := older.Messages[0]
			if header.Role == "assistant" && len(header.ToolCalls) != 0 {
				out.Messages = append([]types.Message{header.ToolCallHeader()}, out.Messages...)
			}
		}
	}
	return out, nil
}

// HistoryRecords reads selected raw messages from the same session without page headers.
func (b *Bot) HistoryRecords(id string, sequences []int) (map[int]types.Message, error) {
	b.historyMu.RLock()
	defer b.historyMu.RUnlock()
	if id != b.CurrentSessionID() {
		return nil, errors.New("session changed")
	}
	records, durable, base, err := b.ctxMgr.TranscriptRecords(sequences)
	if err != nil || len(durable) == 0 {
		return records, err
	}
	messages, err := b.sess.HistoryRecords(durable, base)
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
	b.historyMu.RLock()
	defer b.historyMu.RUnlock()
	if id != b.CurrentSessionID() {
		return errors.New("session changed")
	}
	base, tail, lazy := b.ctxMgr.TranscriptTail()
	if lazy && base > 0 {
		if err := b.sess.WalkHistoryContext(ctx, base, visit); err != nil {
			return err
		}
	}
	for _, msg := range tail {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := visit(msg); err != nil {
			return err
		}
	}
	return nil
}

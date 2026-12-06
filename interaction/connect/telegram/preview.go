package telegram

import (
	"context"
	"time"

	"nekocode/interaction/connect/telegram/internal/taskview"
	controlruntime "nekocode/runtime"
)

// Streaming preview tuning (Telegram limits: ~1 edit/sec per chat, 4096 chars).
const (
	previewMinStart     = 300                     // runes buffered before the preview is created (short replies skip previewing entirely)
	previewEditInterval = 1200 * time.Millisecond // min time between in-place edits
	previewEditGrowth   = 200                     // min new runes before an edit is worth sending
	previewMaxChunk     = 3000                    // raw runes per message; escaping may grow it, parse failures fall back to plain text
)

// previewSender is the subset of apiClient the preview tracker needs.
type previewSender interface {
	sendMessageID(ctx context.Context, chatID int64, text string) (int, error)
	editMessageText(ctx context.Context, chatID int64, messageID int, text string) error
	sendMessage(ctx context.Context, chatID int64, text string) error
}

// previewTracker accumulates assistant text deltas into a single editable
// preview message per chat (OpenClaw-style partial streaming): the preview is
// created once enough text exists, edited in place on a throttle, and settled
// with the final text when the run ends. Short/fast replies never create a
// preview — the caller's normal done-reply handles those (debounce).
type previewTracker struct {
	sender  previewSender
	chatIDs func() []int64
	now     func() time.Time

	runID         controlruntime.RunID
	buf           []rune
	msgIDs        map[int64]int
	lastFlush     time.Time
	sentLen       int
	retryEdit     bool
	responseStart int
}

func newPreviewTracker(sender previewSender, chatIDs func() []int64) *previewTracker {
	return &previewTracker{sender: sender, chatIDs: chatIDs, now: time.Now}
}

// addDelta buffers one assistant delta and flushes if due.
func (p *previewTracker) addDelta(ctx context.Context, runID controlruntime.RunID, delta string) {
	if runID != p.runID {
		p.reset(runID)
	}
	p.buf = append(p.buf, []rune(delta)...)
	p.flush(ctx)
}

func (p *previewTracker) retract(ctx context.Context, runID controlruntime.RunID) {
	if p.runID != runID {
		return
	}
	p.buf = p.buf[:min(p.responseStart, len(p.buf))]
	if !p.hasPreview() {
		return
	}
	p.editPreview(ctx)
}

func (p *previewTracker) hasPreview() bool { return len(p.msgIDs) > 0 }

func (p *previewTracker) previewLen() int { return min(len(p.buf), previewMaxChunk) }

func (p *previewTracker) previewText() string {
	if len(p.buf) == 0 {
		return "正在处理…"
	}
	return taskview.MarkdownToHTML(string(p.buf[:p.previewLen()]))
}

func (p *previewTracker) editPreview(ctx context.Context) {
	text := p.previewText()
	p.retryEdit = false
	for _, chatID := range p.chatIDs() {
		id, ok := p.msgIDs[chatID]
		if !ok {
			continue
		}
		if err := p.sender.editMessageText(ctx, chatID, id, text); err != nil {
			p.retryEdit = true
		}
	}
	if !p.retryEdit {
		p.sentLen = p.previewLen()
	}
	p.lastFlush = p.now()
}

// flush creates the preview once the buffer is big enough, then edits it in
// place whenever both the interval and growth thresholds are met.
func (p *previewTracker) flush(ctx context.Context) {
	if len(p.buf) == 0 && !p.retryEdit {
		return
	}
	if !p.hasPreview() {
		if len(p.buf) < previewMinStart || (!p.lastFlush.IsZero() && p.now().Sub(p.lastFlush) < previewEditInterval) {
			return
		}
		chats := p.chatIDs()
		p.msgIDs = make(map[int64]int, len(chats))
		for _, chatID := range chats {
			if id, err := p.sender.sendMessageID(ctx, chatID, p.previewText()); err == nil {
				p.msgIDs[chatID] = id
			}
		}
		if p.hasPreview() {
			p.sentLen = p.previewLen()
		}
		p.lastFlush = p.now()
		return
	}
	size := p.previewLen()
	grew := size-p.sentLen >= previewEditGrowth || (size == previewMaxChunk && size > p.sentLen)
	if p.now().Sub(p.lastFlush) < previewEditInterval || (!grew && !p.retryEdit) {
		return
	}
	p.editPreview(ctx)
}

// finalize settles the preview with the full buffered text (chunked: the
// preview keeps the first chunk, the rest goes out as new messages). It
// reports whether a preview existed — when false, the caller should deliver
// the final text through its normal done-reply path instead.
func (p *previewTracker) finalize(ctx context.Context, runID controlruntime.RunID) (bool, error) {
	if p.runID != runID {
		return false, nil
	}
	if !p.hasPreview() {
		p.reset(runID)
		return false, nil
	}
	return p.settle(ctx, taskview.MarkdownToHTML(string(p.buf)))
}

func (p *previewTracker) settle(ctx context.Context, html string) (bool, error) {
	chunks := taskview.SplitMessageHTML(html, previewMaxChunk)
	// Only the currently paired chat receives the final result. A failed
	// edit (for example a deleted preview) falls back to a normal message.
	defer p.reset(p.runID)
	delivered := false
	for _, chatID := range p.chatIDs() {
		id, ok := p.msgIDs[chatID]
		if !ok {
			continue
		}
		rest := chunks
		if err := p.sender.editMessageText(ctx, chatID, id, chunks[0]); err == nil {
			rest = chunks[1:]
		}
		delivered = true
		for _, chunk := range rest {
			if err := p.sender.sendMessage(ctx, chatID, chunk); err != nil {
				return true, err
			}
		}
	}
	return delivered, nil
}

// drop discards any in-flight preview state without settling it.
func (p *previewTracker) reset(runID controlruntime.RunID) {
	p.runID = runID
	p.buf = nil
	p.msgIDs = nil
	p.sentLen = 0
	p.retryEdit = false
	p.responseStart = 0
	p.lastFlush = time.Time{}
}

package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"nekocode/agent/contextmgr"
	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
	"nekocode/provider/types"
)

const HistoryPageBytes = 1 << 20

// HistoryStore keeps only index metadata in memory. Contents remain in JSONL;
// the optional fixed-width index is safe to discard and rebuild.
type HistoryStore struct {
	mu  sync.Mutex
	dir string
}
type HistoryPage struct {
	SessionID string // Set by the bot while holding the active conversation's history lock.
	End       int
	Messages  []types.Message
	Before    int // exclusive raw sequence cursor for the next older page
	HasMore   bool
	Total     int
}

func newHistoryStore(dir string) *HistoryStore { return &HistoryStore{dir: dir} }

func (s *HistoryStore) Count(confirmed int, repair bool) (int, error) {
	return s.countContext(context.Background(), confirmed, repair)
}

func (s *HistoryStore) countContext(ctx context.Context, confirmed int, repair bool) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, err := s.openIndexed(ctx, confirmed, repair)
	h.close()
	return h.count, err
}

func (s *HistoryStore) ReadRange(first, last int) ([]types.Message, error) {
	if first < 1 || last < first-1 {
		return nil, errors.New("invalid history range")
	}
	return s.readRecords(last, last-first+1, func(i int) int { return first + i })
}

// Read the requested positions with one index check and one pair of open files.
func (s *HistoryStore) readRecords(through, count int, sequenceAt func(int) int) ([]types.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, err := s.openIndexed(context.Background(), through, false)
	if err != nil {
		return nil, err
	}
	defer h.close()
	if count == 0 {
		return nil, nil
	}
	out := make([]types.Message, 0, count)
	for i := range count {
		msg, err := h.record(int64(sequenceAt(i)))
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	return out, nil
}

func validateHistoryPage(before, limit, maxBytes int) error {
	if limit < 1 || limit > 1000 || maxBytes < 1 || before < 0 {
		return errors.New("invalid history page")
	}
	return nil
}

// Page reads older raw records up to a count and byte budget.
func (s *HistoryStore) Page(before, limit, maxBytes, through int) (HistoryPage, error) {
	if err := validateHistoryPage(before, limit, maxBytes); err != nil {
		return HistoryPage{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	h, err := s.openIndexed(context.Background(), through, false)
	if err != nil {
		return HistoryPage{}, err
	}
	defer h.close()
	end, total := h.pageBounds(before, through)
	if end == 0 {
		return HistoryPage{Total: total}, nil
	}
	return h.prependHistory(HistoryPage{End: end, Total: total, Before: end + 1}, end, limit, maxBytes)
}

// prependHistory fills the page from the indexed prefix. When the byte or
// count budget is full, an extra owner header is still allowed. Read its
// index link directly so an excluded tool result never has to be decoded.
func (h indexedHistory) prependHistory(page HistoryPage, end, limit, remaining int) (HistoryPage, error) {
	var entries []historyEntry
	var owner int64
	// The first index entry can supply the owner even when there is no
	// room for older records. Never append across an omitted pending row.
	room := limit - len(page.Messages)
	if page.Before != end+1 {
		room = 0
	}
	for seq := end; seq > 0 && len(entries) < max(1, room); seq-- {
		e, err := readHistoryEntry(h.index, int64(seq))
		if err != nil {
			return page, err
		}
		if room == 0 || (len(entries)+len(page.Messages) > 0 && e.length > int64(remaining)) {
			if seq == end && len(page.Messages) > 0 && page.Messages[0].ContinuesToolBatch() {
				owner = e.owner
			}
			break
		}
		entries = append(entries, e)
		remaining -= int(e.length)
		owner = e.owner
	}
	if len(entries) > 0 {
		page.Before = end - len(entries) + 1
	}
	page.HasMore = page.Before > 1
	if len(entries) == 0 && owner == 0 {
		return page, nil
	}
	prefix := make([]types.Message, 0, len(entries)+len(page.Messages)+1)
	if owner > 0 && owner < int64(page.Before) {
		header, err := h.record(owner)
		if err != nil {
			return page, err
		}
		prefix = append(prefix, header.ToolCallHeader())
	}
	for i := len(entries) - 1; i >= 0; i-- {
		msg, err := readHistoryRecord(h.source, entries[i], int64(end-i))
		if err != nil {
			return page, err
		}
		prefix = append(prefix, msg)
	}
	page.Messages = append(prefix, page.Messages...)
	return page, nil
}

func (s *HistoryStore) Append(base int, messages []types.Message) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return base, err
	}
	h, err := s.openIndexed(context.Background(), base, false)
	if err != nil {
		return base, err
	}
	defer h.close()
	if h.count < base || h.count > base+len(messages) {
		return base, fmt.Errorf("%w: history changed outside pending append", ErrSessionConflict)
	}
	for seq := base + 1; seq <= h.count; seq++ {
		old, err := h.record(int64(seq))
		if err != nil {
			return base, err
		}
		a, _ := json.Marshal(old)
		b, _ := json.Marshal(messages[seq-base-1])
		if string(a) != string(b) {
			return base, fmt.Errorf("%w: uncommitted history differs from pending append", ErrSessionConflict)
		}
	}
	return appendTranscriptFrom(s.dir, h.count, base, messages)
}

func (m *Manager) historyStore() *HistoryStore {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sess == nil || m.sess.ID == "" {
		return nil
	}
	if m.sess.history == nil {
		m.sess.history = newHistoryStore(filepath.Join(dir(), m.sess.ID))
	}
	return m.sess.history
}

// Index reads may rebuild transcript.idx. Serialize them with the writer
// which can append the journal, replace the manifest, or delete the session.
func (m *Manager) lockedHistory(ctx context.Context) (*HistoryStore, func(), error) {
	store := m.historyStore()
	if store == nil {
		return nil, nil, nil
	}
	unlock, err := lockSessionContext(ctx, filepath.Base(store.dir))
	return store, unlock, err
}

func (m *Manager) HistoryPage(before, limit, maxBytes, through int) (HistoryPage, error) {
	s, unlock, err := m.lockedHistory(context.Background())
	if s == nil || err != nil {
		return HistoryPage{}, err
	}
	defer unlock()
	return s.Page(before, limit, maxBytes, through)
}

// ActiveHistoryPage joins the acknowledged prefix and in-memory messages
// within one budget. The caller pins the active session during the read.
func (m *Manager) ActiveHistoryPage(history *contextmgr.Manager, before, limit, maxBytes int) (HistoryPage, error) {
	if err := validateHistoryPage(before, limit, maxBytes); err != nil {
		return HistoryPage{}, err
	}
	w := history.TranscriptWindow(before, limit)
	if w.End <= w.Base {
		page, err := m.HistoryPage(before, limit, maxBytes, w.Base)
		page.Total = w.Total
		return page, err
	}
	page, remaining, needsOwner, err := pendingHistoryPage(w, maxBytes)
	if err != nil {
		return page, err
	}
	canExtend := page.Before == w.Base+1 && len(page.Messages) < limit && remaining > 0
	if w.Base == 0 || !canExtend && !needsOwner {
		return page, nil
	}
	s, unlock, err := m.lockedHistory(context.Background())
	if s == nil || err != nil {
		return page, err
	}
	defer unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	h, err := s.openIndexed(context.Background(), w.Base, false)
	if err != nil {
		return page, err
	}
	defer h.close()
	return h.prependHistory(page, w.Base, limit, remaining)
}

// The newest record can occupy a page by itself regardless of size.
func pendingHistoryPage(w contextmgr.TranscriptWindow, remaining int) (HistoryPage, int, bool, error) {
	start := len(w.Messages)
	for start > 0 {
		data, err := json.Marshal(&w.Messages[start-1])
		if err != nil {
			return HistoryPage{}, 0, false, err
		}
		if start < len(w.Messages) && len(data) > remaining {
			break
		}
		remaining -= len(data)
		start--
	}
	// A returned subslice must not keep rejected tool outputs alive.
	defer clear(w.Messages[:start])
	first := w.End - len(w.Messages) + start + 1
	page := HistoryPage{Total: w.Total, End: w.End, Before: first, HasMore: first > 1, Messages: w.Messages[start:]}
	if !page.Messages[0].ContinuesToolBatch() {
		return page, remaining, false, nil
	}
	prior := w.Previous
	for i := start - 1; i >= 0; i-- {
		if !w.Messages[i].ContinuesToolBatch() {
			prior = &w.Messages[i]
			break
		}
	}
	if prior == nil {
		return page, remaining, true, nil
	}
	if prior.Role == "assistant" && len(prior.ToolCalls) > 0 {
		page.Messages = append([]types.Message{prior.ToolCallHeader()}, page.Messages...)
	}
	return page, remaining, false, nil
}

func (m *Manager) HistoryRange(first, last int) ([]types.Message, error) {
	s, unlock, err := m.lockedHistory(context.Background())
	if s == nil || err != nil {
		return nil, err
	}
	defer unlock()
	return s.ReadRange(first, last)
}

// HistoryRecords reads exact positions within the confirmed disk prefix.
func (m *Manager) HistoryRecords(sequences []int, through int) ([]types.Message, error) {
	for _, seq := range sequences {
		if seq < 1 || seq > through {
			return nil, errors.New("invalid transcript position")
		}
	}
	store, unlock, err := m.lockedHistory(context.Background())
	if err != nil {
		return nil, err
	}
	if store == nil {
		return nil, errors.New("session history unavailable")
	}
	defer unlock()
	return store.readRecords(through, len(sequences), func(i int) int { return sequences[i] })
}

// WalkHistory streams chronological raw records without injecting page headers.
func (m *Manager) WalkHistory(through int, visit func(types.Message) error) error {
	return m.WalkHistoryContext(context.Background(), through, visit)
}

func (m *Manager) WalkHistoryContext(ctx context.Context, through int, visit func(types.Message) error) error {
	return m.historyStore().walk(ctx, through, visit)
}

// WalkHistory reads the durable prefix of this snapshot without selecting it.
func (s *Snapshot) WalkHistory(through int, visit func(types.Message) error) error {
	return s.WalkHistoryContext(context.Background(), through, visit)
}

func (s *Snapshot) WalkHistoryContext(ctx context.Context, through int, visit func(types.Message) error) error {
	return s.history.walk(ctx, through, visit)
}

func (store *HistoryStore) walk(ctx context.Context, through int, visit func(types.Message) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if through < 1 {
		return nil
	}
	if store == nil {
		return errors.New("no session history")
	}
	f, err := store.openPrefix(ctx)
	if err != nil {
		return err
	}
	defer cleanup.Close(f)
	info, err := f.Stat()
	if err != nil {
		return err
	}
	remaining := info.Size()
	scanner := transcriptScanner(io.LimitReader(f, remaining))
	for seq := 1; seq <= through; seq++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !scanner.Scan() {
			if scanner.Err() != nil {
				return scanner.Err()
			}
			return io.ErrUnexpectedEOF
		}
		// Each durable record includes its terminating newline.
		remaining -= int64(len(scanner.Bytes())) + 1
		if remaining < 0 {
			return io.ErrUnexpectedEOF
		}
		var r transcriptRecord
		if err := json.Unmarshal(scanner.Bytes(), &r); err != nil {
			return err
		}
		if r.Seq != seq {
			return errors.New("history sequence mismatch")
		}
		if err := visit(r.Message); err != nil {
			return err
		}
	}
	return nil
}

// An open descriptor pins the immutable prefix across later appends or
// deletion. Release the locks before invoking the supplied visitor.
func (store *HistoryStore) openPrefix(ctx context.Context) (*os.File, error) {
	unlock, err := lockSessionContext(ctx, filepath.Base(store.dir))
	if err != nil {
		return nil, err
	}
	defer unlock()
	store.mu.Lock()
	defer store.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return fs.OpenRegularFile(filepath.Join(store.dir, transcriptFileName))
}

// Transcript binds one session's immutable disk prefix to its pending messages.
// A switch of the active session cannot redirect a later walk or export.
type Transcript struct {
	store *HistoryStore
	base  int
	tail  []types.Message
}

// ActiveTranscript captures the pending tail while the caller pins the session.
// It performs no disk I/O. The caller can release its lock before reading.
func (m *Manager) ActiveTranscript(history *contextmgr.Manager) Transcript {
	base, tail, lazy := history.TranscriptTail()
	if !lazy {
		base = 0
	}
	return Transcript{m.historyStore(), base, tail}
}

// SavedTranscript reads a loaded snapshot without activating it.
func (s *Snapshot) SavedTranscript() Transcript {
	return Transcript{s.history, s.TranscriptBase, s.Transcript}
}

// Walk streams raw messages in order, without holding locks during callbacks.
func (t Transcript) Walk(ctx context.Context, visit func(types.Message) error) error {
	if err := t.store.walk(ctx, t.base, visit); err != nil {
		return err
	}
	for i := range t.tail {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := visit(t.tail[i]); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// Export replaces path only after the complete JSON array has been written.
func (t Transcript) Export(ctx context.Context, path string) (string, int, error) {
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	path, err := resolveExportPath(path)
	if err != nil {
		return "", 0, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", 0, err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".export-*.json")
	if err != nil {
		return "", 0, err
	}
	tmp := f.Name()
	defer cleanup.Remove(tmp)
	defer cleanup.Close(f)
	if _, err := f.WriteString("[\n"); err != nil {
		return "", 0, err
	}
	count := 0
	visit := func(msg types.Message) error {
		if count > 0 {
			if _, err := f.WriteString(",\n"); err != nil {
				return err
			}
		}
		data, err := json.MarshalIndent(msg, "  ", "  ")
		if err != nil {
			return err
		}
		if _, err = f.Write(data); err != nil {
			return err
		}
		count++
		return nil
	}
	if err := t.Walk(ctx, visit); err != nil {
		return "", 0, err
	}
	if _, err := f.WriteString("\n]\n"); err != nil {
		return "", 0, err
	}
	if err := f.Sync(); err != nil {
		return "", 0, err
	}
	if err := f.Close(); err != nil {
		return "", 0, err
	}
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	if err := os.Rename(tmp, path); err != nil {
		return "", 0, err
	}
	return path, count, nil
}

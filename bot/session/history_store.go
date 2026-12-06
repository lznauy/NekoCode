package session

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sync"

	"nekocode/bot/extension/tool/runtime/refbridge"
	"nekocode/bot/provider/types"
	"nekocode/util/fs"
)

const historyHeaderSize = 64
const historyEntrySize = 40
const historyIndexMagic = 0x344958484f4b454e // v4 binds the index to the transcript identity and revision
const HistoryPageBytes = 1 << 20

// HistoryStore keeps only index metadata in memory. Contents remain in JSONL;
// the optional fixed-width index is safe to discard and rebuild.
type HistoryStore struct {
	mu  sync.Mutex
	dir string
}
type historyMeta struct{ size, revision, count, owner, reference, identity int64 }

// Both tokens fit in the fixed-size index header. The identity stays stable on
// append, while the revision also changes on a same-length in-place restore.
func historyFileTokens(f *os.File) (identity, revision int64) {
	id, version := fs.FileRevision(f)
	if version == "" {
		return 0, 0
	}
	idHash, versionHash := sha256.Sum256([]byte(id)), sha256.Sum256([]byte(version))
	return int64(binary.LittleEndian.Uint64(idHash[:8])), int64(binary.LittleEndian.Uint64(versionHash[:8]))
}

type historyEntry struct {
	offset, length, owner int64
	crc                   uint32
	reference             int64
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
func readHistoryMeta(f *os.File) (historyMeta, error) {
	var b [historyHeaderSize]byte
	if _, err := f.ReadAt(b[:], 0); err != nil {
		return historyMeta{}, err
	}
	if binary.LittleEndian.Uint64(b[:8]) != historyIndexMagic || crc32.ChecksumIEEE(b[:56]) != binary.LittleEndian.Uint32(b[56:60]) {
		return historyMeta{}, errors.New("invalid history index")
	}
	m := historyMeta{
		size:      int64(binary.LittleEndian.Uint64(b[8:16])),
		revision:  int64(binary.LittleEndian.Uint64(b[16:24])),
		count:     int64(binary.LittleEndian.Uint64(b[24:32])),
		owner:     int64(binary.LittleEndian.Uint64(b[32:40])),
		reference: int64(binary.LittleEndian.Uint64(b[40:48])),
		identity:  int64(binary.LittleEndian.Uint64(b[48:56])),
	}
	if m.size < 0 || m.count < 0 || m.count > m.size || m.owner < 0 || m.owner > m.count || m.reference < 0 || m.reference > m.count {
		return historyMeta{}, errors.New("invalid history index bounds")
	}
	info, err := f.Stat()
	if err != nil {
		return m, err
	}
	if info.Size() < historyHeaderSize+m.count*historyEntrySize {
		return m, io.ErrUnexpectedEOF
	}
	return m, nil
}
func writeHistoryMeta(f *os.File, m historyMeta) error {
	var b [historyHeaderSize]byte
	binary.LittleEndian.PutUint64(b[:8], historyIndexMagic)
	for i, n := range []int64{m.size, m.revision, m.count, m.owner, m.reference, m.identity} {
		binary.LittleEndian.PutUint64(b[8+i*8:16+i*8], uint64(n))
	}
	binary.LittleEndian.PutUint32(b[56:60], crc32.ChecksumIEEE(b[:56]))
	_, err := f.WriteAt(b[:], 0)
	return err
}
func readHistoryEntry(f *os.File, seq int64) (historyEntry, error) {
	if seq < 1 {
		return historyEntry{}, errors.New("invalid history sequence")
	}
	var b [historyEntrySize]byte
	_, err := f.ReadAt(b[:], historyHeaderSize+(seq-1)*historyEntrySize)
	e := historyEntry{int64(binary.LittleEndian.Uint64(b[:8])), int64(binary.LittleEndian.Uint64(b[8:16])), int64(binary.LittleEndian.Uint64(b[16:24])), binary.LittleEndian.Uint32(b[24:28]), int64(binary.LittleEndian.Uint64(b[28:36]))}
	if err == nil && (e.offset < 0 || e.length < 1 || e.owner < 0 || e.owner > seq || e.reference < 0 || e.reference > seq || crc32.ChecksumIEEE(b[:36]) != binary.LittleEndian.Uint32(b[36:40])) {
		err = errors.New("invalid history index entry")
	}
	return e, err
}
func readHistoryRecord(f *os.File, e historyEntry, seq int64) (types.Message, error) {
	if e.length < 1 || e.length > maxTranscriptRecordBytes {
		return types.Message{}, fmt.Errorf("invalid history record length %d", e.length)
	}
	data := make([]byte, e.length)
	if _, err := f.ReadAt(data, e.offset); err != nil {
		return types.Message{}, err
	}
	if crc32.ChecksumIEEE(data) != e.crc {
		return types.Message{}, errors.New("history index checksum mismatch")
	}
	var r transcriptRecord
	if err := json.Unmarshal(data, &r); err != nil {
		return r.Message, err
	}
	if int64(r.Seq) != seq {
		return r.Message, errors.New("history sequence mismatch")
	}
	return r.Message, nil
}

// ensure builds/extends the index in a streaming pass. Only resume repairs a
// torn unconfirmed final record; ordinary page reads never truncate history.
func (s *HistoryStore) ensure(confirmed int, repair bool) (historyMeta, error) {
	return s.ensureContext(context.Background(), confirmed, repair)
}

func (s *HistoryStore) ensureContext(ctx context.Context, confirmed int, repair bool) (historyMeta, error) {
	if err := ctx.Err(); err != nil {
		return historyMeta{}, err
	}
	path := filepath.Join(s.dir, transcriptFileName)
	source, err := fs.OpenRegularFile(path)
	if os.IsNotExist(err) {
		if confirmed > 0 {
			return historyMeta{}, errors.New("transcript missing with confirmed messages")
		}
		return historyMeta{}, nil
	}
	if err != nil {
		return historyMeta{}, err
	}
	defer source.Close()
	info, err := source.Stat()
	if err != nil {
		return historyMeta{}, err
	}
	idx, err := fs.OpenRegularFileWithFlags(filepath.Join(s.dir, "transcript.idx"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return historyMeta{}, err
	}
	defer idx.Close()
	m, indexErr := readHistoryMeta(idx)
	identity, revision := historyFileTokens(source)
	sameFile := indexErr == nil && identity != 0 && m.identity == identity
	if sameFile && m.size == info.Size() && m.revision == revision {
		if m.count < int64(confirmed) {
			return m, errors.New("transcript watermark exceeds records")
		}
		return m, nil
	}
	appendable := false
	if sameFile && m.size < info.Size() && m.count > 0 {
		e, eerr := readHistoryEntry(idx, m.count)
		if eerr == nil && e.offset+e.length == m.size {
			_, eerr = readHistoryRecord(source, e, m.count)
			appendable = eerr == nil
		}
	}
	if !appendable {
		m = historyMeta{}
	}
	if err := idx.Truncate(historyHeaderSize + m.count*historyEntrySize); err != nil {
		return m, err
	}
	if _, err := source.Seek(m.size, io.SeekStart); err != nil {
		return m, err
	}
	scanner := transcriptScanner(source)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return m, err
		}
		data := scanner.Bytes()
		var r transcriptRecord
		decodeErr := json.Unmarshal(data, &r)
		if decodeErr != nil || int64(r.Seq) != m.count+1 {
			if !repair || m.count < int64(confirmed) {
				return m, fmt.Errorf("invalid history record %d: %v", m.count+1, decodeErr)
			}
			if scanner.Scan() {
				return m, fmt.Errorf("corrupt history record before end: %d", m.count+1)
			}
			break
		}
		if r.Message.Role == "assistant" && len(r.Message.ToolCalls) != 0 {
			m.owner = m.count + 1
		} else if !r.Message.ContinuesToolBatch() {
			m.owner = 0
		}
		length := int64(len(data)) + 1
		if refbridge.HasReference(r.Message, r.Seq) {
			m.reference = m.count + 1
		}
		var b [historyEntrySize]byte
		for i, n := range []int64{m.size, length, m.owner} {
			binary.LittleEndian.PutUint64(b[i*8:(i+1)*8], uint64(n))
		}
		// Scanner excludes the newline; records on disk always include it.
		checksum := crc32.Update(crc32.ChecksumIEEE(data), crc32.IEEETable, []byte{'\n'})
		binary.LittleEndian.PutUint32(b[24:28], checksum)
		binary.LittleEndian.PutUint64(b[28:36], uint64(m.reference))
		binary.LittleEndian.PutUint32(b[36:40], crc32.ChecksumIEEE(b[:36]))
		if _, err := idx.WriteAt(b[:], historyHeaderSize+m.count*historyEntrySize); err != nil {
			return m, err
		}
		m.count++
		m.size += length
	}
	if err := scanner.Err(); err != nil {
		return m, err
	}
	if m.count < int64(confirmed) {
		return m, errors.New("transcript watermark exceeds records")
	}
	atPath, err := os.Lstat(path)
	if err != nil {
		return m, err
	}
	_, currentRevision := historyFileTokens(source)
	if !os.SameFile(info, atPath) || currentRevision != revision || atPath.Size() != info.Size() {
		return m, errors.New("transcript changed while indexing")
	}
	if err := ctx.Err(); err != nil {
		return m, err
	}
	if info.Size() != m.size {
		if !repair {
			return m, io.ErrUnexpectedEOF
		}
		// Repair only after verifying the entire confirmed prefix. The
		// index counts a newline for every successfully decoded record.
		switch {
		case info.Size() == m.size-1:
			err = appendNewline(path)
		case info.Size() > m.size:
			err = os.Truncate(path, m.size)
		default:
			return m, io.ErrUnexpectedEOF
		}
		if err != nil {
			return m, err
		}
		identity, revision = historyFileTokens(source)
	}
	m.identity, m.revision = identity, revision
	if err := writeHistoryMeta(idx, m); err != nil {
		return m, err
	}
	return m, nil
}

func (s *HistoryStore) Count(confirmed int, repair bool) (int, error) {
	return s.countContext(context.Background(), confirmed, repair)
}
func (s *HistoryStore) countContext(ctx context.Context, confirmed int, repair bool) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, err := s.ensureContext(ctx, confirmed, repair)
	return int(m.count), err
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
	if _, err := s.ensure(through, false); err != nil {
		return nil, err
	}
	if count == 0 {
		return nil, nil
	}
	source, err := fs.OpenRegularFile(filepath.Join(s.dir, transcriptFileName))
	if err != nil {
		return nil, err
	}
	defer source.Close()
	idx, err := fs.OpenRegularFile(filepath.Join(s.dir, "transcript.idx"))
	if err != nil {
		return nil, err
	}
	defer idx.Close()
	out := make([]types.Message, 0, count)
	for i := range count {
		seq := sequenceAt(i)
		e, err := readHistoryEntry(idx, int64(seq))
		if err != nil {
			return nil, err
		}
		msg, err := readHistoryRecord(source, e, int64(seq))
		if err != nil {
			return nil, err
		}
		out = append(out, msg)
	}
	return out, nil
}

// Page reads older raw records up to a count and byte budget. If a page starts
// inside a tool batch, its owning assistant header is replayed for projection.
func (s *HistoryStore) Page(before, limit, maxBytes, through int) (HistoryPage, error) {
	return s.page(before, limit, maxBytes, through, true)
}

func (s *HistoryStore) page(before, limit, maxBytes, through int, allowOversizedFirst bool) (HistoryPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit < 1 || limit > 1000 || maxBytes < 1 || before < 0 {
		return HistoryPage{}, errors.New("invalid history page")
	}
	m, err := s.ensure(through, false)
	if err != nil {
		return HistoryPage{}, err
	}
	total := min(int(m.count), through)
	if through < 0 {
		total = int(m.count)
	}
	end := total
	if before > 0 {
		end = min(end, before-1)
	}
	if end < 1 {
		return HistoryPage{Total: total}, nil
	}
	source, err := fs.OpenRegularFile(filepath.Join(s.dir, transcriptFileName))
	if err != nil {
		return HistoryPage{}, err
	}
	defer source.Close()
	idx, err := fs.OpenRegularFile(filepath.Join(s.dir, "transcript.idx"))
	if err != nil {
		return HistoryPage{}, err
	}
	defer idx.Close()
	var entries []historyEntry
	bytes := 0
	for seq := end; seq >= 1 && end-seq < limit; seq-- {
		e, err := readHistoryEntry(idx, int64(seq))
		if err != nil {
			return HistoryPage{}, err
		}
		if e.length > int64(maxBytes-bytes) && (!allowOversizedFirst || bytes > 0) {
			break
		}
		bytes += int(e.length)
		entries = append(entries, e)
	}
	if bytes == 0 {
		return HistoryPage{Total: total, HasMore: true}, nil
	}
	first := end - len(entries) + 1
	page := HistoryPage{End: end, Before: first, HasMore: first > 1, Total: total}
	e := entries[len(entries)-1]
	if e.owner > 0 && e.owner < int64(first) {
		owner, err := readHistoryEntry(idx, e.owner)
		if err != nil {
			return page, err
		}
		header, err := readHistoryRecord(source, owner, e.owner)
		if err != nil {
			return page, err
		}
		page.Messages = append(page.Messages, header.ToolCallHeader())
	}
	for i := len(entries) - 1; i >= 0; i-- {
		msg, err := readHistoryRecord(source, entries[i], int64(end-i))
		if err != nil {
			return page, err
		}
		page.Messages = append(page.Messages, msg)
	}
	return page, nil
}

// Append retries a previously written but uncommitted suffix without duplicating
// records. The context queue is acknowledged only after session.json commits.
func (s *HistoryStore) Append(base int, messages []types.Message) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return base, err
	}
	m, err := s.ensure(base, false)
	if err != nil {
		return base, err
	}
	if m.count < int64(base) || m.count > int64(base+len(messages)) {
		return base, fmt.Errorf("%w: history changed outside pending append", ErrSessionConflict)
	}
	if int(m.count) > base {
		source, err := fs.OpenRegularFile(filepath.Join(s.dir, transcriptFileName))
		if err != nil {
			return base, err
		}
		defer source.Close()
		idx, err := fs.OpenRegularFile(filepath.Join(s.dir, "transcript.idx"))
		if err != nil {
			return base, err
		}
		defer idx.Close()
		for seq := base + 1; seq <= int(m.count); seq++ {
			e, err := readHistoryEntry(idx, int64(seq))
			if err != nil {
				return base, err
			}
			old, err := readHistoryRecord(source, e, int64(seq))
			if err != nil {
				return base, err
			}
			a, _ := json.Marshal(old)
			b, _ := json.Marshal(messages[seq-base-1])
			if string(a) != string(b) {
				return base, fmt.Errorf("%w: uncommitted history differs from pending append", ErrSessionConflict)
			}
		}
	}
	return appendTranscriptFrom(s.dir, int(m.count), base, messages)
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
	return m.historyPage(before, limit, maxBytes, through, true)
}

// HistoryPageWithinBudget fills the remaining space in an already nonempty
// page. An oversized newest record stays available for the next page.
func (m *Manager) HistoryPageWithinBudget(before, limit, maxBytes, through int) (HistoryPage, error) {
	return m.historyPage(before, limit, maxBytes, through, false)
}

func (m *Manager) historyPage(before, limit, maxBytes, through int, allowOversizedFirst bool) (HistoryPage, error) {
	s, unlock, err := m.lockedHistory(context.Background())
	if s == nil || err != nil {
		return HistoryPage{}, err
	}
	defer unlock()
	return s.page(before, limit, maxBytes, through, allowOversizedFirst)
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
	defer f.Close()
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

func (m *Manager) ExportHistory(through int, tail []types.Message, path string) (string, int, error) {
	return m.ExportHistoryContext(context.Background(), through, tail, path)
}

func (m *Manager) ExportHistoryContext(ctx context.Context, through int, tail []types.Message, path string) (string, int, error) {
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
	defer os.Remove(tmp)
	defer f.Close()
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
	if err := m.WalkHistoryContext(ctx, through, visit); err != nil {
		return "", 0, err
	}
	for _, msg := range tail {
		if err := ctx.Err(); err != nil {
			return "", 0, err
		}
		if err := visit(msg); err != nil {
			return "", 0, err
		}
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

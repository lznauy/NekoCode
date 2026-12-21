package session

import (
	"bufio"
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

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/refbridge"
)

const historyHeaderSize = 64
const historyEntrySize = 48
const historyIndexMagic = 0x354958484f4b454e // v5 tracks cumulative display tool calls per entry

type historyMeta struct{ size, revision, count, owner, reference, identity, tools int64 }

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
	tools                 int64
}

func countDisplayToolCalls(msg *types.Message) int {
	if msg == nil {
		return 0
	}
	count := 0
	for i := range msg.ToolCalls {
		call := &msg.ToolCalls[i]
		if call.ID != "" && call.Function.Name != protocol.SubmitResultTool {
			count++
		}
	}
	return count
}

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
	if m.count > (info.Size()-historyHeaderSize)/historyEntrySize {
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
	e := historyEntry{
		offset:    int64(binary.LittleEndian.Uint64(b[:8])),
		length:    int64(binary.LittleEndian.Uint64(b[8:16])),
		owner:     int64(binary.LittleEndian.Uint64(b[16:24])),
		crc:       binary.LittleEndian.Uint32(b[24:28]),
		reference: int64(binary.LittleEndian.Uint64(b[28:36])),
		tools:     int64(binary.LittleEndian.Uint64(b[36:44])),
	}
	if err == nil && (e.offset < 0 || e.length < 1 || e.owner < 0 || e.owner > seq || e.reference < 0 || e.reference > seq || e.tools < 0 || crc32.ChecksumIEEE(b[:44]) != binary.LittleEndian.Uint32(b[44:48])) {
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

// indexedHistory keeps a validated transcript and its index together for one
// operation under HistoryStore.mu. A missing, empty journal needs no handles.
type indexedHistory struct {
	source, index *os.File
	count         int
}

func (h indexedHistory) close() {
	if h.source != nil {
		cleanup.Close(h.index)
		cleanup.Close(h.source)
	}
}

func (h indexedHistory) record(sequence int64) (types.Message, error) {
	entry, err := readHistoryEntry(h.index, sequence)
	if err != nil {
		return types.Message{}, err
	}
	return readHistoryRecord(h.source, entry, sequence)
}

func (h indexedHistory) pageBounds(before, through int) (end, total int) {
	total = h.count
	if through >= 0 {
		total = min(total, through)
	}
	end = total
	if before > 0 {
		end = min(end, before-1)
	}
	return end, total
}

// Only resume repairs a torn unconfirmed final record. Ordinary page reads
// may rebuild the disposable index but never truncate history.
func (s *HistoryStore) openIndexed(ctx context.Context, confirmed int, repair bool) (indexedHistory, error) {
	if err := ctx.Err(); err != nil {
		return indexedHistory{}, err
	}
	source, err := fs.OpenRegularFile(filepath.Join(s.dir, transcriptFileName))
	if os.IsNotExist(err) {
		if confirmed > 0 {
			return indexedHistory{}, errors.New("transcript missing with confirmed messages")
		}
		return indexedHistory{}, nil
	}
	if err != nil {
		return indexedHistory{}, err
	}
	idx, err := fs.OpenRegularFileWithFlags(filepath.Join(s.dir, "transcript.idx"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		cleanup.Close(source)
		return indexedHistory{}, err
	}
	h := indexedHistory{source: source, index: idx}
	meta, err := h.refresh(ctx, confirmed, repair)
	if err != nil {
		h.close()
		return indexedHistory{count: int(meta.count)}, err
	}
	h.count = int(meta.count)
	return h, nil
}

func (h indexedHistory) refresh(ctx context.Context, confirmed int, repair bool) (historyMeta, error) {
	source, idx := h.source, h.index
	info, err := source.Stat()
	if err != nil {
		return historyMeta{}, err
	}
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
			if appendable {
				m.tools = e.tools
			}
		}
	}
	if !appendable {
		m = historyMeta{}
	}
	if err := m.extend(ctx, h, confirmed, repair); err != nil {
		return m, err
	}
	path := source.Name()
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

// Extend from a verified boundary. Flush the new entries before publishing
// the header, so cancellation or a short write cannot advance the watermark.
func (m *historyMeta) extend(ctx context.Context, h indexedHistory, confirmed int, repair bool) error {
	offset := historyHeaderSize + m.count*historyEntrySize
	if err := h.index.Truncate(offset); err != nil {
		return err
	}
	if _, err := h.source.Seek(m.size, io.SeekStart); err != nil {
		return err
	}
	entries := bufio.NewWriter(io.NewOffsetWriter(h.index, offset))
	var b [historyEntrySize]byte
	scanner := transcriptScanner(h.source)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		data := scanner.Bytes()
		var r transcriptRecord
		decodeErr := json.Unmarshal(data, &r)
		if decodeErr != nil || int64(r.Seq) != m.count+1 {
			if !repair || m.count < int64(confirmed) {
				return fmt.Errorf("invalid history record %d: %v", m.count+1, decodeErr)
			}
			if scanner.Scan() {
				return fmt.Errorf("corrupt history record before end: %d", m.count+1)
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
		m.tools += int64(countDisplayToolCalls(&r.Message))
		for i, n := range []int64{m.size, length, m.owner} {
			binary.LittleEndian.PutUint64(b[i*8:(i+1)*8], uint64(n))
		}
		// Scanner excludes the newline; records on disk always include it.
		checksum := crc32.Update(crc32.ChecksumIEEE(data), crc32.IEEETable, []byte{'\n'})
		binary.LittleEndian.PutUint32(b[24:28], checksum)
		binary.LittleEndian.PutUint64(b[28:36], uint64(m.reference))
		binary.LittleEndian.PutUint64(b[36:44], uint64(m.tools))
		binary.LittleEndian.PutUint32(b[44:48], crc32.ChecksumIEEE(b[:44]))
		if _, err := entries.Write(b[:]); err != nil {
			return err
		}
		m.count++
		m.size += length
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if m.count < int64(confirmed) {
		return errors.New("transcript watermark exceeds records")
	}
	return entries.Flush()
}

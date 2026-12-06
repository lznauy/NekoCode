package recording

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"sort"

	"nekocode/runtime/internal/core"
)

// Snapshots apply state transitions, so an older delta cannot be applied
// after the terminal result. Index byte positions without retaining payloads.
func walkOrderedEventFile(ctx context.Context, path string, maxBytes int64, visit func(core.Event)) (bool, error) {
	return withJournal(ctx, path, maxBytes, func(f *os.File, size int64) (bool, error) {
		type position struct {
			sequence uint64
			offset   int64
			length   int
		}
		var positions []position
		_, err := scanEventLines(ctx, io.NewSectionReader(f, 0, size), func(line []byte, offset int64) (bool, error) {
			if len(bytes.TrimSpace(line)) == 0 {
				return false, nil
			}
			var header struct {
				Sequence uint64 `json:"sequence"`
			}
			if err := json.Unmarshal(line, &header); err != nil {
				// Use the same diagnostics and skip rules as a physical-order walk.
				_, err = decodeRecordedLine(path, line, offset)
				return false, err
			}
			positions = append(positions, position{header.Sequence, offset, len(line)})
			return true, nil
		})
		if err != nil {
			return false, err
		}
		sort.SliceStable(positions, func(i, j int) bool { return positions[i].sequence < positions[j].sequence })
		source := io.NewSectionReader(f, 0, size)
		reader := bufio.NewReaderSize(source, 64<<10)
		var next int64
		var line []byte
		visited := false
		for _, p := range positions {
			if err := ctx.Err(); err != nil {
				return visited, err
			}
			if p.offset != next {
				if _, err := source.Seek(p.offset, io.SeekStart); err != nil {
					return visited, err
				}
				reader.Reset(source)
			}
			if cap(line) < p.length {
				line = make([]byte, p.length)
			}
			line = line[:p.length]
			if _, err := io.ReadFull(reader, line); err != nil {
				return visited, err
			}
			next = p.offset + int64(p.length)
			ev, err := decodeRecordedLine(path, line, p.offset)
			if err != nil {
				return visited, err
			}
			if ev.RunID != "" {
				visit(ev)
				visited = true
			}
		}
		return visited, ctx.Err()
	})
}

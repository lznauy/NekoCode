package session

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"nekocode/internal/cleanup"
	utilfs "nekocode/internal/fs"
	"nekocode/protocol"
)

const SubagentOutputBytes = protocol.SubagentOutputPageBytes

type SubagentOutputPage struct {
	Content                   string
	Offset, NextOffset, Total int64
	HasMore, Incomplete       bool
}

// SubagentToolOutput resolves an artifact from a committed tool-result message.
// The observer supplies a message sequence, never an arbitrary filesystem path.
func SubagentToolOutput(parentID, id string, sequence int, offset int64) (SubagentOutputPage, error) {
	if sequence < 1 || sequence == int(^uint(0)>>1) || offset < 0 {
		return SubagentOutputPage{}, fmt.Errorf("invalid tool output cursor")
	}
	history, err := SubagentHistory(parentID, id, sequence+1, 1)
	if err != nil {
		return SubagentOutputPage{}, err
	}
	if history.End != sequence || len(history.Messages) == 0 {
		return SubagentOutputPage{}, fmt.Errorf("tool result is not committed")
	}
	msg := history.Messages[len(history.Messages)-1]
	if msg.Role != "tool" || msg.ToolOutput.Path == "" {
		return SubagentOutputPage{}, fmt.Errorf("tool result has no stored output")
	}
	f, size, err := openSubagentOutput(parentID, id, sequence, msg.ToolOutput.Path)
	if err != nil {
		return SubagentOutputPage{}, err
	}
	defer cleanup.Close(f)
	return readSubagentOutputPage(f, offset, size, msg.ToolOutput.Incomplete)
}

// The path comes from the committed tool message at sequence.
func openSubagentOutput(parentID, id string, sequence int, path string) (*os.File, int64, error) {
	meta, err := readTaskAttempts(filepath.Join(dir(), parentID, "subagents"), parentID, id)
	if err != nil {
		return nil, 0, err
	}
	var expected string
	for _, attempt := range meta.Attempts {
		if sequence >= attempt.TranscriptStart && sequence <= attempt.TranscriptEnd {
			base, err := RoleOutputDir(parentID, attempt.Delegator.RoleIdentity)
			if err != nil {
				return nil, 0, err
			}
			expected = filepath.Join(base, "subagents", id)
			break
		}
	}
	if expected == "" || filepath.Dir(path) != expected {
		return nil, 0, fmt.Errorf("tool output does not belong to this subagent")
	}
	root, err := os.OpenRoot(filepath.Join(dir(), parentID))
	if err != nil {
		return nil, 0, err
	}
	defer cleanup.Close(root)
	relative, err := filepath.Rel(root.Name(), path)
	if err != nil {
		return nil, 0, err
	}
	if err := taskManagementDirectory(root, filepath.Dir(relative), false); err != nil {
		return nil, 0, err
	}
	info, err := root.Lstat(relative)
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("tool output is not a regular file")
	}
	f, err := utilfs.OpenRegularFileAt(root, relative)
	if err != nil {
		return nil, 0, err
	}
	opened, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	if !os.SameFile(info, opened) {
		_ = f.Close()
		return nil, 0, fmt.Errorf("tool output changed while opening")
	}
	return f, opened.Size(), nil
}

// A byte offset may bisect a valid rune. Return its full bounds, or the
// original offset if it is a boundary or lies in malformed data.
func outputRuneBounds(data []byte, at int) (int, int) {
	if at < len(data) && !utf8.RuneStart(data[at]) {
		for i := at - 1; i >= max(0, at-utf8.UTFMax+1); i-- {
			if utf8.RuneStart(data[i]) {
				_, width := utf8.DecodeRune(data[i:])
				if i+width > at {
					return i, i + width
				}
				break
			}
		}
	}
	return at, at
}

func readSubagentOutputPage(f io.ReaderAt, offset, total int64, incomplete bool) (SubagentOutputPage, error) {
	if offset < 0 || offset > total {
		return SubagentOutputPage{}, fmt.Errorf("invalid tool output offset %d for file size %d", offset, total)
	}
	// Look behind the requested start and ahead of the nominal end so
	// arbitrary seeks and consecutive pages both return whole characters.
	base := max(0, offset-(utf8.UTFMax-1))
	buffer := make([]byte, min(total-base, SubagentOutputBytes+3*(utf8.UTFMax-1)))
	n, err := f.ReadAt(buffer, base)
	if err != nil && err != io.EOF {
		return SubagentOutputPage{}, err
	}
	if n != len(buffer) {
		return SubagentOutputPage{}, io.ErrUnexpectedEOF
	}
	_, start := outputRuneBounds(buffer, int(offset-base))
	end, _ := outputRuneBounds(buffer, min(n, start+SubagentOutputBytes))
	next := base + int64(end)
	return SubagentOutputPage{Content: strings.ToValidUTF8(string(buffer[start:end]), "�"), Offset: base + int64(start), NextOffset: next, Total: total, HasMore: next < total, Incomplete: incomplete}, nil
}

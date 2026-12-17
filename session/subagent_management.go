package session

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"nekocode/internal/cleanup"
	"nekocode/internal/filelock"
	utilfs "nekocode/internal/fs"
)

// The parent lock serializes opening and deleting task directories. Active
// execution retains its per-task OS lock after this short transaction ends.
// openTaskManagementRoot anchors destructive operations to a parent session.
// Root methods prevent paths swapped concurrently to escaping symlinks from
// reaching files outside the session; explicit directory checks also reject
// aliases into other task namespaces inside the session.
func openTaskManagementRoot(root string) (*os.Root, error) {
	rel, err := filepath.Rel(dir(), root)
	if err != nil || filepath.Dir(rel) == "." || filepath.Base(rel) != "subagents" || utilfs.ValidateSessionID(filepath.Dir(rel)) != nil {
		return nil, fmt.Errorf("invalid task management root")
	}
	if err := os.MkdirAll(dir(), 0700); err != nil {
		return nil, err
	}
	sessions, err := os.OpenRoot(dir())
	if err != nil {
		return nil, err
	}
	defer cleanup.Close(sessions)
	parent := filepath.Dir(rel)
	if err := taskManagementDirectory(sessions, parent, true); err != nil {
		return nil, err
	}
	sessionRoot, err := sessions.OpenRoot(parent)
	if err != nil {
		return nil, err
	}
	if err := taskManagementDirectory(sessionRoot, "subagents", true); err != nil {
		_ = sessionRoot.Close()
		return nil, err
	}
	return sessionRoot, nil
}

func taskManagementDirectory(root *os.Root, path string, create bool) error {
	var current string
	for _, part := range strings.Split(filepath.Clean(path), string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, err := root.Lstat(current)
		if os.IsNotExist(err) {
			if !create {
				return nil
			}
			if err = root.Mkdir(current, 0700); err != nil && !os.IsExist(err) {
				return err
			}
			info, err = root.Lstat(current)
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("task directory %s is not a real directory", current)
		}
	}
	return nil
}

func lockSubagentManagement(root string) (*os.File, error) {
	sessionRoot, err := openTaskManagementRoot(root)
	if err != nil {
		return nil, err
	}
	defer cleanup.Close(sessionRoot)
	path := filepath.Join("subagents", ".management.lock")
	// Exclusive creation never follows a pre-existing symlink. An existing lock
	// is opened without truncation and verified against its regular-file identity.
	f, err := filelock.OpenInRoot(sessionRoot, path)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(time.Second)
	for {
		ok, err := filelock.TryLock(f)
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		if ok {
			return f, nil
		}
		if time.Now().After(deadline) {
			_ = f.Close()
			return nil, fmt.Errorf("task management busy; retry")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// DeleteSubagent only removes the task's own directory and output namespace.
// Repeating deletion safely finishes cleanup after a partial filesystem failure.
func DeleteSubagent(parentID, id string) error {
	root, err := subagentRoot(parentID)
	if err != nil {
		return err
	}
	if err := validateSubagentID(id); err != nil {
		return err
	}
	guard, err := lockSubagentManagement(root)
	if err != nil {
		return err
	}
	defer cleanup.Close(guard)

	sessionRoot, err := openTaskManagementRoot(root)
	if err != nil {
		return err
	}
	defer cleanup.Close(sessionRoot)
	d := filepath.Join("subagents", id)
	if err := taskManagementDirectory(sessionRoot, "role-results", false); err != nil {
		return err
	}
	var outputs []string
	roles, err := fs.ReadDir(sessionRoot.FS(), "role-results")
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, role := range roles {
		hash, err := hex.DecodeString(role.Name())
		if err == nil && len(hash) == 32 {
			outputs = append(outputs, filepath.Join("role-results", role.Name(), "subagents"))
		}
	}
	for _, path := range append([]string{d, filepath.Join("subagents", ".deleted")}, outputs...) {
		if err := taskManagementDirectory(sessionRoot, path, false); err != nil {
			return err
		}
	}
	f, err := sessionRoot.OpenFile(filepath.Join(d, ".active.lock"), os.O_RDWR, 0600)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if f != nil {
		defer cleanup.Close(f)
		ok, err := filelock.TryLock(f)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("task is executing; cancel and wait before deletion")
		}
	}
	deleted := filepath.Join("subagents", ".deleted")
	if err := taskManagementDirectory(sessionRoot, deleted, true); err != nil {
		return err
	}
	tombstone := filepath.Join(deleted, id)
	marker, err := sessionRoot.OpenFile(tombstone, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if os.IsExist(err) {
		info, statErr := sessionRoot.Lstat(tombstone)
		if statErr != nil {
			return statErr
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("deleted-task marker is not a regular file")
		}
	} else if err != nil {
		return err
	} else if err := marker.Close(); err != nil {
		return err
	}
	for _, output := range outputs {
		if err := sessionRoot.RemoveAll(filepath.Join(output, id)); err != nil {
			return fmt.Errorf("remove task outputs: %w", err)
		}
	}
	if err := sessionRoot.RemoveAll(d); err != nil {
		return fmt.Errorf("remove task history: %w", err)
	}

	return nil
}

type SubagentSearchHit struct {
	Sequence int    `json:"sequence"`
	Preview  string `json:"preview"`
}
type SubagentSearchPage struct {
	Hits    []SubagentSearchHit `json:"hits"`
	Next    int                 `json:"next"`
	HasMore bool                `json:"has_more"`
	Total   int                 `json:"total"`
}

// WalkSubagentOutputs streams only the committed prefix. The callback receives
// original output pages, so large artifacts never accumulate in process memory.
func walkSubagentOutputs(ctx context.Context, parentID, id string, after int, visit func(int, string, bool) (bool, error)) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	root, err := subagentRoot(parentID)
	if err != nil {
		return 0, err
	}
	if err := validateSubagentID(id); err != nil {
		return 0, err
	}
	header, err := readSubagentHeader(filepath.Join(root, id, "session.json"), parentID, id)
	if err != nil {
		return 0, err
	}
	if header.TranscriptSeq == 0 {
		return 0, nil
	}
	f, err := utilfs.OpenRegularFile(filepath.Join(root, id, transcriptFileName))
	if err != nil {
		return 0, err
	}
	defer cleanup.Close(f)
	scanner := transcriptScanner(f)
	seq := 0
	for seq < header.TranscriptSeq && scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return header.TranscriptSeq, err
		}
		var record transcriptRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil || record.Seq != seq+1 {
			return header.TranscriptSeq, fmt.Errorf("invalid committed task record")
		}
		seq++
		if seq <= after || record.Message.Role != "tool" {
			continue
		}
		if record.Message.ToolOutput.Path == "" {
			stop, err := visit(seq, record.Message.Content, record.Message.ToolOutput.Incomplete)
			if err != nil || stop {
				return header.TranscriptSeq, err
			}
			continue
		}
		stop, err := walkSubagentOutputFile(ctx, parentID, id, record, visit)
		if err != nil || stop {
			return header.TranscriptSeq, err
		}
	}
	if err := scanner.Err(); err != nil {
		return header.TranscriptSeq, err
	}
	if seq < header.TranscriptSeq {
		return header.TranscriptSeq, fmt.Errorf("committed task output is incomplete")
	}
	return header.TranscriptSeq, nil
}

func walkSubagentOutputFile(ctx context.Context, parentID, id string, record transcriptRecord, visit func(int, string, bool) (bool, error)) (bool, error) {
	output := record.Message.ToolOutput
	f, size, err := openSubagentOutput(parentID, id, record.Seq, output.Path)
	if err != nil {
		return false, fmt.Errorf("output %d unavailable: %w", record.Seq, err)
	}
	defer cleanup.Close(f)
	for offset := int64(0); ; {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		page, err := readSubagentOutputPage(f, offset, size, output.Incomplete)
		if err != nil {
			return false, fmt.Errorf("output %d unavailable: %w", record.Seq, err)
		}
		stop, err := visit(record.Seq, page.Content, page.Incomplete)
		if err != nil || stop || !page.HasMore {
			return stop, err
		}
		offset = page.NextOffset
	}
}

func SearchSubagentOutputs(ctx context.Context, parentID, id, query string, after, limit int) (SubagentSearchPage, error) {
	if strings.TrimSpace(query) == "" || len(query) > 256 || after < 0 || limit < 1 || limit > 100 {
		return SubagentSearchPage{}, fmt.Errorf("invalid search query or cursor")
	}
	out := SubagentSearchPage{Hits: []SubagentSearchHit{}, Next: after}
	lastHit := 0
	tail := ""
	current := 0
	total, err := walkSubagentOutputs(ctx, parentID, id, after, func(seq int, text string, _ bool) (bool, error) {
		if current != seq {
			tail = ""
			current = seq
		}
		combined := tail + text
		index := strings.Index(combined, query)
		if index >= 0 && lastHit != seq {
			if len(out.Hits) == limit {
				out.HasMore = true
				return true, nil
			}
			start, end := max(0, index-80), min(len(combined), index+len(query)+200)
			for start < index && !utf8.RuneStart(combined[start]) {
				start++
			}
			for end > index+len(query) && end < len(combined) && !utf8.RuneStart(combined[end]) {
				end--
			}
			out.Hits = append(out.Hits, SubagentSearchHit{Sequence: seq, Preview: strings.Clone(combined[start:end])})
			lastHit = seq
			out.Next = seq
		}
		// Keep enough context for a matching term that straddles two pages.
		tail = combined[max(0, len(combined)-len(query)+1-80):]
		return false, nil
	})
	if err != nil {
		return SubagentSearchPage{}, err
	}
	out.Total = total
	if !out.HasMore {
		out.Next = total
	}
	return out, nil
}

func ExportSubagentOutputs(ctx context.Context, parentID, id string, w io.Writer) error {
	// Report incomplete writes for both the section headers and the output pages.
	w = io.MultiWriter(w)
	previous := 0
	_, err := walkSubagentOutputs(ctx, parentID, id, 0, func(seq int, text string, incomplete bool) (bool, error) {
		if seq != previous {
			label := ""
			if incomplete {
				label = ": incomplete"
			}
			if _, err := fmt.Fprintf(w, "\n[Tool output %d%s]\n", seq, label); err != nil {
				return true, err
			}
			previous = seq
		}
		_, err := io.WriteString(w, text)
		return err != nil, err
	})
	return err
}

// A task's deletion marker commits before its files are removed.
func checkSubagentVisible(root, id string) error {
	_, err := os.Lstat(filepath.Join(root, ".deleted", id))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("task %q was deleted: %w", id, os.ErrNotExist)
}

func SubagentDeleted(parentID, id string) bool {
	root, err := subagentRoot(parentID)
	if err != nil || validateSubagentID(id) != nil {
		return false
	}
	_, err = os.Lstat(filepath.Join(root, ".deleted", id))
	return err == nil
}

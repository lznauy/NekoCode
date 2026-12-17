package session

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/google/uuid"

	"nekocode/internal/cleanup"
	"nekocode/internal/filelock"
	"nekocode/internal/fs"
	"nekocode/protocol"
)

// Each launch owns one atomic record. Concurrent workers can finish in any
// order, including after their parent's turn or UI has closed.
func shellHistoryRoot(id string, create bool) (*os.Root, error) {
	if err := fs.ValidateSessionID(id); err != nil {
		return nil, err
	}
	if create {
		if err := os.MkdirAll(dir(), 0700); err != nil {
			return nil, err
		}
	}
	root, err := os.OpenRoot(dir())
	if err != nil {
		return nil, err
	}
	defer cleanup.Close(root)
	path := filepath.Join(id, "shell-processes")
	if err := taskManagementDirectory(root, path, create); err != nil {
		return nil, err
	}
	return root.OpenRoot(path)
}

func SaveShellProcess(session string, row protocol.ShellProcess) {
	if session == "" {
		return
	}
	if err := writeShellProcess(session, row); err != nil {
		slog.Warn("Could not save shell process history", "session", session, "process", row.ID, "error", err)
	}
}

func writeShellProcess(session string, row protocol.ShellProcess) error {
	if err := uuid.Validate(row.ID); err != nil {
		return err
	}
	if err := fs.ValidateSessionID(session); err != nil {
		return err
	}
	activity, err := filelock.SessionActivity(filepath.Join(dir(), session), false)
	if err != nil {
		return err
	}
	defer cleanup.Close(activity)
	root, err := shellHistoryRoot(session, true)
	if err != nil {
		return err
	}
	defer cleanup.Close(root)
	// The first array element is the list record. A decoder can stop there
	// without scanning the log, and replacement still commits both together.
	log := row.LogTail
	row.LogTail = ""
	data, err := json.Marshal([2]any{row, log})
	if err != nil {
		return err
	}
	_, err = replaceRootFile(root, row.ID+".json", data, 0600)
	return err
}

// The archive is sorted only when its directory changes. Each changed record
// is read independently. Keep at most one archived log in memory.
type ShellHistory struct {
	mu         sync.Mutex
	session    string
	dirInfo    os.FileInfo
	files      map[string]shellHistoryFile
	rows       []protocol.ShellProcess
	detail     protocol.ShellProcess
	detailInfo os.FileInfo
}

type shellHistoryFile struct {
	info os.FileInfo
	row  protocol.ShellProcess
}

func sameShellRevision(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func readShellRecord(root *os.Root, id string, detail bool) (protocol.ShellProcess, error) {
	f, err := fs.OpenRegularFileAt(root, id+".json")
	if err != nil {
		return protocol.ShellProcess{}, err
	}
	defer cleanup.Close(f)
	reader := bufio.NewReader(io.LimitReader(f, 16<<20))
	first, err := reader.Peek(1)
	if err != nil {
		return protocol.ShellProcess{}, err
	}
	var row protocol.ShellProcess
	dec := json.NewDecoder(reader)
	if first[0] == '[' {
		_, err = dec.Token()
		if err == nil {
			err = dec.Decode(&row)
		}
		if err == nil && detail {
			err = dec.Decode(&row.LogTail)
		}
	} else {
		// Early archives used a single object with its log inline.
		err = dec.Decode(&row)
	}
	if err != nil {
		return protocol.ShellProcess{}, err
	}
	if row.ID != id {
		return protocol.ShellProcess{}, fmt.Errorf("shell record ID does not match its filename")
	}
	if row.Status == "running" {
		row.Status, row.Duration = "unknown", ""
	}
	if !detail {
		row.LogTail, row.OutputPath = "", ""
	}
	return row, nil
}

func shellBefore(a, b protocol.ShellProcess) bool {
	if (a.Status == "running") != (b.Status == "running") {
		return a.Status == "running"
	}
	if !a.EndedAt.Equal(b.EndedAt) {
		return a.EndedAt.After(b.EndedAt)
	}
	if !a.StartedAt.Equal(b.StartedAt) {
		return a.StartedAt.After(b.StartedAt)
	}
	return a.ID < b.ID
}

func (h *ShellHistory) refreshIndex(root *os.Root, session string) error {
	st, err := root.Stat(".")
	if err != nil {
		return err
	}
	if h.session == session && sameShellRevision(h.dirInfo, st) {
		return nil
	}
	entries, err := iofs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	files := make(map[string]shellHistoryFile, len(entries))
	rows := make([]protocol.ShellProcess, 0, len(entries))
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || uuid.Validate(id) != nil || !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		record := h.files[id]
		if h.session != session || !sameShellRevision(record.info, info) {
			row, err := readShellRecord(root, id, false)
			if err != nil {
				continue
			}
			record = shellHistoryFile{info: info, row: row}
		}
		rows = append(rows, record.row)
		files[id] = record
	}
	sort.Slice(rows, func(i, j int) bool { return shellBefore(rows[i], rows[j]) })
	if h.session != session || !sameShellRevision(h.detailInfo, files[h.detail.ID].info) {
		h.detail, h.detailInfo = protocol.ShellProcess{}, nil
	}
	h.session, h.dirInfo, h.files, h.rows = session, st, files, rows
	return nil
}

// Page merges the live registry with the chronological archive. Live records
// own their status and logs even when the ID also has a persisted snapshot.
func (h *ShellHistory) Page(session, detail string, offset, limit int, live []protocol.ShellProcess) (protocol.ShellProcessPage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if session == "" {
		return protocol.ShellProcessPage{}, nil
	}
	root, err := shellHistoryRoot(session, false)
	if errors.Is(err, os.ErrNotExist) {
		h.session, h.dirInfo, h.files, h.rows = session, nil, nil, nil
		h.detail, h.detailInfo = protocol.ShellProcess{}, nil
	} else if err != nil {
		return protocol.ShellProcessPage{}, err
	} else {
		defer cleanup.Close(root)
		if err := h.refreshIndex(root, session); err != nil {
			return protocol.ShellProcessPage{}, err
		}
	}
	page := protocol.ShellProcessPage{Total: len(h.rows)}
	liveIDs := make(map[string]bool, len(live))
	unique := make([]protocol.ShellProcess, 0, len(live))
	for _, row := range live {
		if liveIDs[row.ID] {
			continue
		}
		if row.ID == detail {
			full := row
			page.Detail = &full
		}
		row.LogTail, row.OutputPath = "", ""
		liveIDs[row.ID] = true
		unique = append(unique, row)
		if _, archived := h.files[row.ID]; !archived {
			page.Total++
		}
	}
	if record, ok := h.files[detail]; page.Detail == nil && ok {
		if h.detail.ID != detail || !sameShellRevision(h.detailInfo, record.info) {
			row, err := readShellRecord(root, detail, true)
			if err != nil {
				return protocol.ShellProcessPage{}, err
			}
			h.detail, h.detailInfo = row, record.info
		}
		full := h.detail
		page.Detail = &full
	}
	start, end := protocol.ShellProcessWindow(page.Total, offset, limit)
	page.Offset = start
	// Archived-only browsing can seek directly even in a long transcript.
	if len(live) == 0 {
		page.Rows = append([]protocol.ShellProcess(nil), h.rows[page.Offset:end]...)
		return page, nil
	}
	sort.Slice(unique, func(i, j int) bool { return shellBefore(unique[i], unique[j]) })
	page.Rows = make([]protocol.ShellProcess, 0, end-start)
	var l, a int
	for n := 0; n < end; n++ {
		for a < len(h.rows) && liveIDs[h.rows[a].ID] {
			a++
		}
		var row protocol.ShellProcess
		if l < len(unique) && (a == len(h.rows) || shellBefore(unique[l], h.rows[a])) {
			row = unique[l]
			l++
		} else {
			row = h.rows[a]
			a++
		}
		if n >= page.Offset {
			page.Rows = append(page.Rows, row)
		}
	}
	return page, nil
}

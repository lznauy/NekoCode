package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"nekocode/internal/testutil"
	"nekocode/protocol"
)

func TestShellHistorySurvivesRestartWithoutRevivingProcesses(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const parent = "parent"
	h := &ShellHistory{}
	if page, err := h.Page(parent, "", 0, 50, nil); err != nil || len(page.Rows) != 0 {
		t.Fatal(page, err)
	}
	row := protocol.ShellProcess{ID: uuid.NewString(), Name: "build", Actor: "worker", CallID: "launch", Status: "running"}
	if err := writeShellProcess(parent, row); err != nil {
		t.Fatal(err)
	}
	if page, err := h.Page(parent, "", 0, 50, nil); err != nil || len(page.Rows) != 1 || page.Rows[0].Status != "unknown" {
		t.Fatal(page, err)
	}
	row.Status, row.ExitCode, row.LogTail = "failed", 7, "last line"
	if err := writeShellProcess(parent, row); err != nil {
		t.Fatal(err)
	}
	if page, err := h.Page(parent, row.ID, 0, 50, nil); err != nil || page.Detail == nil || *page.Detail != row || len(page.Rows) != 1 || page.Rows[0].LogTail != "" {
		t.Fatal(page, err)
	}
	h = &ShellHistory{}
	if page, err := h.Page("other", "", 0, 50, nil); err != nil || len(page.Rows) != 0 {
		t.Fatal(page, err)
	}
	if page, err := h.Page(parent, row.ID, 0, 50, nil); err != nil || page.Detail == nil || *page.Detail != row || len(page.Rows) != 1 || page.Rows[0].LogTail != "" {
		t.Fatal(page, err)
	}
	if err := deleteSnapshot(parent); err != nil {
		t.Fatal(err)
	}
	if err := writeShellProcess(parent, row); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("late worker recreated deleted session", err)
	}
	if page, err := h.Page(parent, "", 0, 50, nil); err != nil || len(page.Rows) != 0 {
		t.Fatal(page, err)
	}
}

func TestShellHistoryPagesMergeLiveAndLegacyRows(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const parent = "project"
	var rows []protocol.ShellProcess
	for n := 0; n < 5; n++ {
		row := protocol.ShellProcess{ID: uuid.NewString(), Name: fmt.Sprint(n), EndedAt: time.Unix(int64(n), 0).UTC(), Status: "done", LogTail: "log " + fmt.Sprint(n), OutputPath: "path"}
		rows = append(rows, row)
		if err := writeShellProcess(parent, row); err != nil {
			t.Fatal(err)
		}
	}
	// Replace one row with the single-object format shipped by early clients.
	root, err := shellHistoryRoot(parent, false)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, root.Close)
	legacy, err := json.Marshal(rows[1])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := replaceRootFile(root, rows[1].ID+".json", legacy, 0600); err != nil {
		t.Fatal(err)
	}
	live := rows[0]
	live.Status, live.LogTail = "running", "live tail"
	var h ShellHistory
	active := []protocol.ShellProcess{live, live}
	for _, tc := range []struct {
		offset int
		want   []int
	}{{0, []int{0, 4}}, {2, []int{3, 2}}, {4, []int{1}}, {99, []int{1}}} {
		page, err := h.Page(parent, rows[1].ID, tc.offset, 2, active)
		if err != nil || page.Total != len(rows) || len(page.Rows) != len(tc.want) || page.Detail == nil || *page.Detail != rows[1] {
			t.Fatalf("page %d = %+v, %v", tc.offset, page, err)
		}
		for i, n := range tc.want {
			if page.Rows[i].ID != rows[n].ID || page.Rows[i].LogTail != "" || page.Rows[i].OutputPath != "" {
				t.Fatal(page.Rows)
			}
		}
	}
	page, err := h.Page(parent, live.ID, 2, 2, []protocol.ShellProcess{live})
	if err != nil || page.Detail == nil || *page.Detail != live || active[0] != live {
		t.Fatal(page, err)
	}
}

func TestShellHistoryReadsLogOnlyForDetail(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	id := uuid.NewString()
	root, err := shellHistoryRoot("parent", true)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, root.Close)
	// The truncated second JSON value should affect only this record's detail.
	value := []byte(fmt.Sprintf(`[{"ID":%q,"Status":"done"},`, id))
	if _, err := replaceRootFile(root, id+".json", value, 0600); err != nil {
		t.Fatal(err)
	}
	var h ShellHistory
	page, err := h.Page("parent", "", 0, 50, nil)
	if err != nil || len(page.Rows) != 1 || page.Rows[0].ID != id {
		t.Fatal(page, err)
	}
	if _, err := h.Page("parent", id, 0, 50, nil); err == nil {
		t.Fatal("expected malformed log error")
	}
}

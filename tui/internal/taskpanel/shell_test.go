package taskpanel

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/internal/i18n"
	"nekocode/protocol"
	rt "nekocode/runtime"
)

func TestShellListKeepsSelectedCommandVisibleOnResize(t *testing.T) {
	m := Model{language: i18n.Chinese}
	rows := []protocol.ShellProcess{
		{Status: "running", Command: "sleep 30"},
		{Status: "failed", Command: "exit 23", ExitCode: 23, Duration: "1s"},
	}
	for _, width := range []int{30, 50, 80} {
		view := ansi.Strip(m.shellListView(rows, 1, width, 2))
		header, row, ok := strings.Cut(view, "\n")
		if !ok || !strings.HasPrefix(row, "› 失败") || !strings.Contains(row, "exit 23") || strings.Contains(view, "sleep") {
			t.Fatalf("width %d lost the selection:\n%s", width, view)
		}
		if strings.Contains(header, "退出码") != (width >= 44) || strings.Contains(header, "启动者") != (width >= 66) {
			t.Fatalf("width %d shows wrong columns: %s", width, header)
		}
		if head, _, _ := strings.Cut(header, "命令"); head != header {
			prefix, _, _ := strings.Cut(row, "exit 23")
			if ansi.StringWidth(head) != ansi.StringWidth(prefix) {
				t.Fatalf("width %d command column shifted:\n%s", width, view)
			}
		}
	}
}

func TestShellStatementLinesKeepsShellSyntax(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{`echo "开始; $(echo a; echo b)"; sleep 30; printf 'a\nb\n'`, "echo \"开始; $(echo a; echo b)\";\nsleep 30;\nprintf 'a\\nb\\n'"},
		{`for x in a b; do echo "$x"; done; echo a\;b`, "for x in a b; do echo \"$x\"; done;\necho a\\;b"},
		{"cat <<'EOF'\na;b\nEOF", "cat <<'EOF'\na;b\nEOF"},
		{"echo 'incomplete;", "echo 'incomplete;"},
	} {
		if got := shellStatementLines(tc.input); got != tc.want {
			t.Errorf("input %q: got %q, want %q", tc.input, got, tc.want)
		}
	}
}

type archivedShellTaskRuntime struct{ taskFakeRuntime }

func (*archivedShellTaskRuntime) SubagentAttempts(_, _ string, before, _ int) (rt.SubagentAttemptPage, error) {
	if before == 0 {
		return rt.SubagentAttemptPage{HasMore: true, Before: 2, Attempts: []rt.SubagentAttemptSummary{{ID: "retry", Seq: 2}}}, nil
	}
	return rt.SubagentAttemptPage{Attempts: []rt.SubagentAttemptSummary{{ID: "original", Seq: 1, TranscriptStart: 1, TranscriptEnd: 4}}}, nil
}

func TestShellOriginOpensOriginalSubtaskAttemptAfterRetry(t *testing.T) {
	m := openedTaskModel(t)
	m.Runtime = &archivedShellTaskRuntime{}
	row := protocol.ShellProcess{ID: "p1", Actor: "test-agent", AttemptID: "original", CallID: "shell-1"}
	m.overlay.shell = &shellProcessPage{detail: true, selected: row.ID, rows: []protocol.ShellProcess{row}}
	load := m.openShellOrigin(row)
	m.Update(load())
	d := m.overlay.detail
	if m.overlay.shell != nil || d == nil || d.attempt == nil || d.attempt.ID != "original" || d.process == nil {
		t.Fatal("did not open the original subtask execution")
	}
}

type pagedShellRuntime struct {
	taskFakeRuntime
	reads int
}

func (r *pagedShellRuntime) ShellProcessPage(session, detail string, offset, limit int) (protocol.ShellProcessPage, error) {
	r.reads++
	page := protocol.ShellProcessPage{Offset: offset, Total: 62}
	for n := offset; n < min(62, offset+limit); n++ {
		page.Rows = append(page.Rows, protocol.ShellProcess{ID: fmt.Sprint(n), Status: "done"})
	}
	if detail != "" {
		page.Detail = &protocol.ShellProcess{ID: detail, LogTail: "tail " + detail}
	}
	return page, nil
}

func TestShellPagesLoadOutsideUpdateAndIgnoreStaleResponses(t *testing.T) {
	m := openedTaskModel(t)
	rt := &pagedShellRuntime{}
	m.Runtime = rt
	load := m.Key(tea.KeyPressMsg{Code: tea.KeyTab})
	if load == nil || rt.reads != 0 {
		t.Fatal("tab read the archive inside Update")
	}
	m.Update(load())
	p := m.overlay.shell
	if len(p.rows) != shellPageSize || p.total != 62 {
		t.Fatal(p)
	}
	stale := m.refreshShellPage()
	load = m.shellPageKey(tea.KeyPressMsg{Code: tea.KeyPgDown})
	if load == nil {
		t.Fatal("next page missing")
	}
	m.Update(load())
	m.Update(stale())
	if p.offset != 50 || p.selected != "50" || len(p.rows) != 12 {
		t.Fatal(p)
	}
	load = m.shellPageKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.Update(load())
	if p.current().LogTail != "tail 50" {
		t.Fatal(p.current())
	}
	old := m.refreshShellPage()
	m.Close()
	m.Update(old())
	if m.overlay.shell != nil {
		t.Fatal("late result reopened closed page")
	}
}

func TestShellPageNavigationKeepsCommittedRowsUntilSuccess(t *testing.T) {
	m := openedTaskModel(t)
	m.Runtime = &pagedShellRuntime{}
	m.Update(m.Key(tea.KeyPressMsg{Code: tea.KeyTab})())
	p := m.overlay.shell
	m.Key(tea.KeyPressMsg{Code: tea.KeyDown})
	first := p.selected
	load := m.Key(tea.KeyPressMsg{Code: tea.KeyPgDown})
	failed := load().(shellPageLoaded)
	failed.err = errors.New("read failed")
	view := ansi.Strip(m.View(m.width, m.height))
	if p.offset != 0 || p.selected != first || strings.Contains(view, "51–100") || !strings.Contains(view, m.language.Text("正在翻页", "Loading page")) {
		t.Fatal(view)
	}
	m.Update(failed)
	view = ansi.Strip(m.View(m.width, m.height))
	if p.selected != first || p.pending != nil || p.offset != 0 || !strings.Contains(view, "read failed") {
		t.Fatal(view)
	}
	load = m.Key(tea.KeyPressMsg{Code: tea.KeyPgDown})
	m.Key(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m.Update(load())
	if p.selected != first || p.offset != 0 || p.pending != nil {
		t.Fatal("cancelled navigation changed the committed page")
	}
	load = m.Key(tea.KeyPressMsg{Code: tea.KeyEnd})
	m.Update(load())
	if p.selected != "61" || p.offset != 50 {
		t.Fatalf("end selected %q at offset %d", p.selected, p.offset)
	}
}

func TestShellDetailReturnsToUsableListAfterRowsMove(t *testing.T) {
	m := openedTaskModel(t)
	m.Runtime = &pagedShellRuntime{}
	m.Update(m.Key(tea.KeyPressMsg{Code: tea.KeyTab})())
	p := m.overlay.shell
	p.selected = "49"
	m.Update(m.shellPageKey(tea.KeyPressMsg{Code: tea.KeyEnter})())
	// A new process displaces the selected row, but its detail is still
	// available by ID. The next automatic refresh need not succeed.
	refresh := m.refreshShellPage()().(shellPageLoaded)
	refresh.result.Rows[49].ID = "new"
	m.Update(refresh)
	if !p.detail || p.current().ID != "49" {
		t.Fatal("lost the open detail when the process moved to another page")
	}
	load := m.shellPageKey(tea.KeyPressMsg{Code: tea.KeyEsc})
	if p.detail || p.current() == nil {
		t.Error("returning from detail left no selection in the committed list")
	}
	failed := load().(shellPageLoaded)
	failed.err = errors.New("archive unavailable")
	m.Update(failed)
	m.shellPageKey(tea.KeyPressMsg{Code: tea.KeyDown})
	if p.selected != "1" || p.current() == nil {
		t.Fatalf("navigation after failed refresh selected %q", p.selected)
	}
}

func TestShellPageEndReusesPendingRead(t *testing.T) {
	m := openedTaskModel(t)
	m.Runtime = &pagedShellRuntime{}
	m.Update(m.Key(tea.KeyPressMsg{Code: tea.KeyTab})())
	load := m.shellPageKey(tea.KeyPressMsg{Code: tea.KeyPgDown})
	for range 2 {
		if cmd := m.shellPageKey(tea.KeyPressMsg{Code: tea.KeyEnd}); cmd != nil {
			t.Error("restarted an in-flight read of the last page")
		}
	}
	m.Update(load())
	if p := m.overlay.shell; p.offset != 50 || p.selected != "61" {
		t.Fatalf("end selected %q at offset %d", p.selected, p.offset)
	}
}

func (*pagedShellRuntime) StopShellProcess(string, string) error { return nil }

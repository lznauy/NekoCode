package tui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nekocode/client/tui/components"
	"nekocode/internal/fs"
	"nekocode/internal/testutil"
)

// Submitting text from any TUI test can persist input history.
func TestMain(m *testing.M) { testutil.RunWithTempHome(m) }

func TestNormalizeInputHistory(t *testing.T) {
	var entries []string
	for i := 0; i < maxInputHistoryEntries+5; i++ {
		entries = append(entries, fmt.Sprintf("cmd-%03d", i))
	}
	entries = append([]string{"", "  first  ", "first"}, entries...)

	got := normalizeInputHistory(entries)
	if len(got) != maxInputHistoryEntries {
		t.Fatalf("len = %d, want %d", len(got), maxInputHistoryEntries)
	}
	if got[0] != "cmd-005" {
		t.Fatalf("oldest retained entry = %q, want cmd-005", got[0])
	}
	if got[len(got)-1] != "cmd-204" {
		t.Fatalf("last entry = %q, want cmd-204", got[len(got)-1])
	}
}

func isolateInputHistory(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
}

func TestInputHistoryPersistsAndReloads(t *testing.T) {
	isolateInputHistory(t)

	if _, err := persistInputs([]string{"first command", "second command"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(inputHistoryPath()); err != nil {
		t.Fatalf("history file was not written: %v", err)
	}

	in := components.NewInput(80)
	in.SetHistory(loadInputHistory())
	in.HistoryUp()
	if got := in.Value(); got != "second command" {
		t.Fatalf("first history up = %q, want second command", got)
	}
	in.HistoryUp()
	if got := in.Value(); got != "first command" {
		t.Fatalf("second history up = %q, want first command", got)
	}
}

func TestTwoOpenComposersPreserveBothInputHistories(t *testing.T) {
	isolateInputHistory(t)
	first := &Model{Input: components.NewInput(80)}
	second := &Model{Input: components.NewInput(80)}
	first.rememberInput("from the first window")
	second.rememberInput("from the second window")
	first.rememberInput("final message")
	want := []string{"from the first window", "from the second window", "final message"}
	if got := loadInputHistory(); !slices.Equal(got, want) {
		t.Fatalf("saved history = %q, want %q", got, want)
	}
}

func TestInputHistoryRedactsTelegramToken(t *testing.T) {
	history := appendInputHistory(nil, "/connect telegram token 123:super-secret")
	if len(history) != 1 {
		t.Fatalf("history len = %d", len(history))
	}
	if strings.Contains(history[0], "super-secret") || !strings.Contains(history[0], "[redacted]") {
		t.Fatalf("history was not redacted: %q", history[0])
	}

	history = appendInputHistory(nil, "/connect telegram add personal 123:super-secret")
	if len(history) != 1 {
		t.Fatalf("history len = %d", len(history))
	}
	if strings.Contains(history[0], "super-secret") || history[0] != "/connect telegram add personal [redacted]" {
		t.Fatalf("add history was not redacted: %q", history[0])
	}

	history = appendInputHistory(nil, "/connect telegram add 123:super-secret")
	if len(history) != 1 {
		t.Fatalf("history len = %d", len(history))
	}
	if strings.Contains(history[0], "super-secret") || history[0] != "/connect telegram add [redacted]" {
		t.Fatalf("short add history was not redacted: %q", history[0])
	}
}

func TestInputHistoryRedactsPreviouslySavedCredentials(t *testing.T) {
	isolateInputHistory(t)
	path := inputHistoryPath()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"entries":["/connect telegram token example-old-value","ordinary message"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	want := []string{"/connect telegram token [redacted]", "ordinary message"}
	if !slices.Equal(loadInputHistory(), want) {
		t.Error("recalled history does not mask a previously saved credential")
	}
	m := &Model{Input: components.NewInput(80)}
	m.rememberInput("new message")
	entries, err := readInputHistory(path)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(entries, append(want, "new message")) {
		t.Error("rewritten history does not mask the old credential or preserve the other messages")
	}
}

func TestInputHistoryRetriesPendingEntriesAfterWriteFailure(t *testing.T) {
	isolateInputHistory(t)
	m := &Model{Input: components.NewInput(80)}
	// Temporarily block the history file with a directory.
	path := inputHistoryPath()
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	m.rememberInput("pending")
	if got := m.Input.History(); !slices.Equal(got, []string{"pending"}) {
		t.Fatalf("in-memory entries = %q", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	other := &Model{Input: components.NewInput(80)}
	other.rememberInput("other window")
	m.rememberInput("next command")
	want := []string{"other window", "pending", "next command"}
	if got := loadInputHistory(); !slices.Equal(got, want) {
		t.Fatalf("saved history after retry = %q, want %q", got, want)
	}
}

func TestRecalledMultilineInputKeepsItsIndentation(t *testing.T) {
	isolateInputHistory(t)
	input := "    first line\n    second line"
	m := &Model{Input: components.NewInput(80)}
	m.Input.SetValue(input)
	m.rememberInput(m.Input.Value())
	restored := components.NewInput(80)
	restored.SetHistory(loadInputHistory())
	restored.HistoryUp()
	if got := restored.Value(); got != input {
		t.Fatalf("recalled input = %q, want %q", got, input)
	}
}

func TestReadInputHistoryRejectsSpecialFiles(t *testing.T) {
	if _, err := readInputHistory(os.DevNull); !errors.Is(err, fs.ErrNotRegular) {
		t.Fatalf("read input history from device: %v", err)
	}
}

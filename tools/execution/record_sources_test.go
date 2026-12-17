package execution

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"nekocode/tools/workspace"
)

func allowRecordRead(context.Context, string) bool { return true }

func TestRecordCheckRequiresAccessToAliasAndDestination(t *testing.T) {
	dir := t.TempDir()
	ws := workspace.New(dir, nil)
	path := filepath.Join(dir, "file")
	data := []byte("contents")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	state := NewExecutionState()
	id := state.Reads.Record(path, data, "preview")
	state.TrackRecord("saved", []RecordSource{state.Reads.RecordSource(id, "file")})
	check := &RecordCheck{Remaining: 100}
	status := func() string { return state.RecordStatus(t.Context(), ws, "saved", check) }
	const unavailable = "source versions unavailable"
	if got := status(); got != unavailable || check.Remaining != 100 {
		t.Fatalf("missing policy allowed a read: %q", got)
	}
	for _, denied := range []string{"file", path} {
		check.CanRead = func(_ context.Context, name string) bool { return name != denied }
		if got := status(); got != unavailable || check.Remaining != 100 {
			t.Fatalf("read despite denial of %s: %q", denied, got)
		}
	}
	check.CanRead = allowRecordRead
	if got := status(); got != "" || check.Remaining != 100-int64(len(data)) {
		t.Fatalf("permitted read: %q", got)
	}
	check.CanRead = func(_ context.Context, name string) bool { return name != path }
	if got := status(); got != unavailable {
		t.Fatalf("cached hash bypassed denial: %q", got)
	}
}

func TestRecordSourceChecks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	data := []byte("old")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	ws := workspace.New(dir, nil)
	s := NewExecutionState()
	id := s.Reads.Record(path, data, "preview")
	src := s.Reads.RecordSource(id, "file")
	s.TrackRecord("record", []RecordSource{src, src})
	s.Reads.Reset()
	check := func(limit int64, want string) {
		t.Helper()
		if got := s.RecordStatus(t.Context(), ws, "record", &RecordCheck{Remaining: limit, CanRead: allowRecordRead}); got != want {
			t.Fatalf("got %q want %q", got, want)
		}
	}
	check(3, "")
	s.TrackRecord("other", []RecordSource{src})
	budget := RecordCheck{Remaining: int64(len(data)), CanRead: allowRecordRead}
	for _, path := range []string{"record", "other"} {
		if got := s.RecordStatus(t.Context(), ws, path, &budget); got != "" {
			t.Errorf("shared input for %s: %s", path, got)
		}
	}
	check(2, "source versions unavailable")
	if err := s.Reads.Check(path, data); err == nil {
		t.Fatal("source check authorized editing")
	}
	ws.Configure(t.TempDir(), nil)
	if got := s.RecordStatus(t.Context(), ws, "other", &budget); got != "source versions unavailable" {
		t.Fatalf("cached hash bypassed workspace check: %q", got)
	}
	ws.Configure(dir, nil)
	if err := os.WriteFile(path, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	check(100, `source content changed. Original input files: "file"`)
	s = NewExecutionState()
	check(100, "source versions unavailable")
}

func TestRecordRecheckUsesMostRecentSourceForSamePath(t *testing.T) {
	dir := t.TempDir()
	ws := workspace.New(dir, nil)
	s := NewExecutionState()
	path := filepath.Join(dir, "data")
	for _, value := range []string{"first", "second"} {
		data := []byte(value)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		id := s.Reads.Record(path, data, "preview")
		s.TrackRecord("record", []RecordSource{s.Reads.RecordSource(id, "data")})
	}
	if got := s.RecordStatus(t.Context(), ws, "record", &RecordCheck{Remaining: 100, CanRead: allowRecordRead}); got != "" {
		t.Fatal(got)
	}
}

func TestRecordDeduplicatesOnlyIdenticalObservations(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "data")
	if err := os.WriteFile(path, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	s := NewExecutionState()
	source := func(name, value string) RecordSource {
		id := s.Reads.Record(path, []byte(value), "preview")
		return s.Reads.RecordSource(id, name)
	}
	first, latest, alias := source("data", "old"), source("data", "new"), source("./data", "new")
	input := []RecordSource{first, latest, first, alias, latest}
	s.TrackRecord("record", input)
	input[0] = latest
	got := s.records.recent[0].sources
	if len(got) != 3 || got[0] != first || got[1] != latest || got[2] != alias {
		t.Fatalf("lost version or path identity, retained %d sources", len(got))
	}
	status := s.RecordStatus(t.Context(), workspace.New(dir, nil), "record", &RecordCheck{Remaining: 3, CanRead: allowRecordRead})
	if status != `source content changed. Original input files: "data"` {
		t.Fatal(status)
	}
}

func BenchmarkRepeatSource(b *testing.B) {
	root := b.TempDir()
	path := filepath.Join(root, "input")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		b.Fatal(err)
	}
	ws := workspace.New(root, nil)
	s := NewExecutionState()
	src := s.Reads.RecordSource(s.Reads.Record(path, []byte("old"), "preview"), "input")
	sources := slices.Repeat([]RecordSource{src}, 48)
	b.ReportAllocs()
	for b.Loop() {
		s.TrackRecord("saved", sources)
		if got := s.RecordStatus(b.Context(), ws, "saved", &RecordCheck{Remaining: 3, CanRead: allowRecordRead}); got != "" {
			b.Fatal(got)
		}
	}
}

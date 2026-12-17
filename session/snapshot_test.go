package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/types"
	toolcore "nekocode/tools/core"
)

func TestNewSaveLoad(t *testing.T) {
	td := t.TempDir()
	t.Setenv("HOME", td) // override dir() to use temp dir

	s := newSnapshot(td)
	if s.ID == "" || s.CWD != td {
		t.Errorf("bad session: %+v", s)
	}

	// Save + Load.
	s.SystemPrompt = "test prompt"
	s.Messages = nil // reset for clean save
	if err := s.save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	path := filepath.Join(dir(), s.ID, "session.json")
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("session mode after save = %v, %v; want 600", info, err)
	}

	loaded, err := load(s.ID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if loaded.SystemPrompt != "test prompt" {
		t.Errorf("loaded prompt = %q", loaded.SystemPrompt)
	}

}

func TestSequentialChecklistSurvivesSessionSave(t *testing.T) {
	td := t.TempDir()
	t.Setenv("HOME", td)
	m := ctxmgr.New(ctxmgr.Config{})
	ordered := true
	_, err := m.ApplyTodos(protocol.TodoUpdate{Patch: true, Sequential: &ordered, Items: []protocol.TodoItem{{Content: "first", Status: "pending"}, {Content: "second", Status: "pending"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := newSnapshot(td)
	s.CaptureContext(m.Snapshot(), 0, 0, nil)
	if err = s.save(); err != nil {
		t.Fatal(err)
	}
	saved, err := load(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	restored := ctxmgr.New(ctxmgr.Config{})
	restored.Restore(saved.ContextSnapshot())
	if _, err = restored.ApplyTodos(protocol.TodoUpdate{Patch: true, Items: []protocol.TodoItem{{Step: 2, Status: "completed", Result: "verified"}}}, nil); err == nil {
		t.Fatal("reloaded sequential plan accepted an out-of-order completion")
	}
	if _, err = restored.ApplyTodos(protocol.TodoUpdate{Patch: true, Items: []protocol.TodoItem{{Step: 1, Status: "completed", Result: "verified"}}}, nil); err != nil {
		t.Fatal("lost step reference on reload", err)
	}
}
func TestList(t *testing.T) {
	td := t.TempDir()
	t.Setenv("HOME", td)

	s1 := newSnapshot(td)
	time.Sleep(1 * time.Second)
	s2 := newSnapshot(td)
	s1.UpdatedAt = time.Now().Unix()
	s2.UpdatedAt = time.Now().Add(-time.Hour).Unix()
	testutil.Check(t, s1.save())
	testutil.Check(t, s2.save())

	list := list()
	if len(list) < 2 {
		t.Fatalf("expected >= 2 sessions, got %d", len(list))
	}
	if list[0].UpdatedAt < list[1].UpdatedAt {
		t.Error("list not sorted by UpdatedAt desc")
	}
}

func TestListDerivesForkSourceDeletionFromDirectories(t *testing.T) {
	td := t.TempDir()
	t.Setenv("HOME", td)

	source := newSnapshot(td)
	if err := source.save(); err != nil {
		t.Fatal(err)
	}
	deletedSource := newSnapshot(td)
	if err := deletedSource.save(); err != nil {
		t.Fatal(err)
	}
	if err := deleteSnapshot(deletedSource.ID); err != nil {
		t.Fatal(err)
	}
	corruptSource := newSnapshot(td)
	if err := corruptSource.save(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir(), corruptSource.ID, "session.json"), []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}

	present := newSnapshot(td)
	present.ForkedFrom = source.ID
	deleted := newSnapshot(td)
	deleted.ForkedFrom = deletedSource.ID
	corrupt := newSnapshot(td)
	corrupt.ForkedFrom = corruptSource.ID
	for _, snapshot := range []*Snapshot{present, deleted, corrupt} {
		if err := snapshot.save(); err != nil {
			t.Fatal(err)
		}
	}

	metas := make(map[string]Meta)
	for _, meta := range list() {
		metas[meta.ID] = meta
	}
	if len(metas) != 4 {
		t.Fatalf("listed sessions = %+v, want four readable sessions", metas)
	}
	for _, test := range []struct {
		id      string
		source  string
		deleted bool
	}{
		{id: source.ID},
		{id: present.ID, source: source.ID},
		{id: deleted.ID, source: deletedSource.ID, deleted: true},
		{id: corrupt.ID, source: corruptSource.ID},
	} {
		meta := metas[test.id]
		if meta.ForkedFrom != test.source || meta.ForkSourceDeleted != test.deleted {
			t.Errorf("session %s fork metadata = (%q, %v), want (%q, %v)", test.id, meta.ForkedFrom, meta.ForkSourceDeleted, test.source, test.deleted)
		}
	}
}

func TestMetaAge(t *testing.T) {
	now := time.Now().Unix()
	tests := []struct {
		offset time.Duration
		want   string
	}{
		{0, "just now"},
		{-30 * time.Second, "just now"},
		{-2 * time.Minute, "2m ago"},
		{-3 * time.Hour, "3h ago"},
		{-48 * time.Hour, "2d ago"},
	}
	for _, tt := range tests {
		m := Meta{CreatedAt: now + int64(tt.offset.Seconds())}
		if got := m.Age(); got != tt.want {
			t.Errorf("Age(%v) = %q, want %q", tt.offset, got, tt.want)
		}
	}
}

func TestLoadMissing(t *testing.T) {
	td := t.TempDir()
	t.Setenv("HOME", td)
	_, err := load("nonexistent")
	if err == nil || !os.IsNotExist(err) {
		t.Errorf("expected NotExist error, got %v", err)
	}
}

func TestSessionIDValidationProtectsSessionDirectory(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newSnapshot("/tmp/work")
	if err := s.save(); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"", ".", "..", "../escape", "nested/session"} {
		if _, err := load(id); err == nil {
			t.Fatalf("Load accepted unsafe id %q", id)
		}
		if err := deleteSnapshot(id); err == nil {
			t.Fatalf("Delete accepted unsafe id %q", id)
		}
	}
	if _, err := load(s.ID); err != nil {
		t.Fatalf("unsafe delete removed valid session: %v", err)
	}

	s.ID = "../escape"
	if err := s.save(); err == nil {
		t.Fatal("Save accepted an unsafe snapshot id")
	}
}

func TestLoadRejectsMismatchedSnapshotID(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newSnapshot("/tmp/work")
	requestedID := s.ID
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir(), requestedID, "session.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), requestedID, "../escape", 1))
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := load(requestedID); err == nil {
		t.Fatal("Load accepted a mismatched snapshot id")
	}
}

func TestToolOutputsFollowSessionDeletion(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	role := types.RoleIdentity{ID: "builtin/default", Revision: "test"}
	dir, err := RoleOutputDir("session-one", role)
	if err != nil {
		t.Fatal(err)
	}
	path, err := toolcore.NewOutputStore(dir).PreserveOutput("retained output")
	if err != nil {
		t.Fatal(err)
	}
	otherDir, _ := RoleOutputDir("session-two", role)
	otherPath, err := toolcore.NewOutputStore(otherDir).PreserveOutput("other output")
	if err != nil {
		t.Fatal(err)
	}
	if err := deleteSnapshot("session-one"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("session deletion left its tool output")
	}
	if _, err := os.Stat(otherPath); err != nil {
		t.Fatal("session deletion removed another session's output")
	}
	if _, err := RoleOutputDir("../escape", role); err == nil {
		t.Fatal("accepted invalid session id")
	}
}

func TestResumeClassifiesSnapshotFailures(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := New(t.TempDir())
	check := func(id string, want protocol.SessionErrorCode) {
		t.Helper()
		_, err := m.LoadLazy(id)
		var failure *protocol.SessionError
		if !errors.As(err, &failure) || failure.Code != want {
			t.Fatalf("%s: got %v; want %s", id, err, want)
		}
	}
	check("missing", protocol.SessionUnavailable)
	if err := os.MkdirAll(dir(), 0700); err != nil {
		t.Fatal(err)
	}
	check("missing", protocol.SessionNotFound)
	s := m.Current()
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir(), s.ID)
	if err := os.Remove(messagesPath(base, 0)); err != nil {
		t.Fatal(err)
	}
	check(s.ID, protocol.SessionCorrupt)
	for _, tc := range []struct {
		data string
		code protocol.SessionErrorCode
	}{
		{"{", protocol.SessionCorrupt},
		{`{"id":"` + s.ID + `","format_version":1}`, protocol.SessionIncompatible},
	} {
		if err := os.WriteFile(filepath.Join(base, "session.json"), []byte(tc.data), 0600); err != nil {
			t.Fatal(err)
		}
		check(s.ID, tc.code)
	}
	if err := os.Remove(filepath.Join(base, "session.json")); err != nil {
		t.Fatal(err)
	}
	check(s.ID, protocol.SessionCorrupt)
}

func TestMetaAgeWithoutCreationTime(t *testing.T) {
	if age := (Meta{UpdatedAt: time.Now().Unix()}).Age(); age != "unknown" {
		t.Fatalf("missing creation time: %q", age)
	}
}

func TestForkSourceWithOnlyRunHistoryIsDeleted(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	source := newSnapshot("/project")
	if err := source.save(); err != nil {
		t.Fatal(err)
	}
	child := newSnapshot("/project")
	child.ForkedFrom = source.ID
	if err := child.save(); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir(), source.ID, "runs"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := source.discardDraft(); err != nil {
		t.Fatal(err)
	}
	items := list()
	if len(items) != 1 || items[0].ID != child.ID || !items[0].ForkSourceDeleted {
		t.Fatalf("fork with discarded source: %+v", items)
	}
}

func TestSaveRejectsSessionIDThatJSONCannotRoundTrip(t *testing.T) {
	isolateSaveTestHome(t)
	s := newSnapshot("/workspace")
	s.ID = "session-" + string([]byte{0xff})
	if err := s.save(); err == nil {
		t.Fatal("saved an ID that cannot match its manifest on reload")
	}
}

func TestSessionManagementKeepsWorkspaceLockNamespaceReserved(t *testing.T) {
	isolateSaveTestHome(t)
	for _, id := range []string{".workspace-locks", ".WORKSPACE-LOCKS", ".workspace-locks. "} {
		s := newSnapshot("/workspace")
		s.ID = id
		if err := s.save(); err == nil {
			t.Errorf("accepted reserved session name %q", id)
		}
		if lease, err := BeginDeletion(id); err == nil {
			testutil.Cleanup(t, lease.Close)
			t.Errorf("admitted deletion of reserved name %q", id)
		}
	}
}

func TestSessionListIncludesValidDotPrefixedSession(t *testing.T) {
	isolateSaveTestHome(t)
	s := newSnapshot("/workspace")
	s.ID = ".notes"
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir(), ".workspace-locks"), 0700); err != nil {
		t.Fatal(err)
	}
	items := list()
	if len(items) != 1 || items[0].ID != s.ID {
		t.Fatalf("saved session missing from list: %+v", items)
	}
}

func TestListRetainsForkSourceDuringManifestRecovery(t *testing.T) {
	isolateSaveTestHome(t)
	parent := newSnapshot(t.TempDir())
	if err := parent.save(); err != nil {
		t.Fatal(err)
	}
	child := newSnapshot(parent.CWD)
	child.ForkedFrom = parent.ID
	if err := child.save(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir(), parent.ID, "session.json")); err != nil {
		t.Fatal(err)
	}
	items := list()
	if len(items) != 1 || items[0].ID != child.ID || items[0].ForkSourceDeleted {
		t.Fatalf("recoverable fork source marked deleted: %+v", items)
	}
}

func TestSessionIDsAtSameInstant(t *testing.T) {
	now := time.Date(2026, 12, 13, 7, 56, 27, 166949915, time.UTC)
	first, second := newSessionID(now), newSessionID(now)
	if first == second || !strings.HasPrefix(first, "20261213T075627-166949915-") {
		t.Fatalf("same clock tick: %q %q", first, second)
	}
}

func TestRetiredHarnessIsReadOnlyOnLoad(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newSnapshot(t.TempDir())
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir(), s.ID, "session.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	withKey := func(key string) string { return strings.Replace(string(raw), "{", `{"`+key+`":"guided",`, 1) }
	if _, err := decodeManifest([]byte(withKey("unexpected")), s.ID); err == nil {
		t.Fatal("accepted unknown field")
	}
	if err := os.WriteFile(path, []byte(withKey("harness")), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := load(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	loaded.SystemPrompt = "new prompt"
	if err := loaded.save(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), `"harness"`) {
		t.Fatalf("retired setting persisted: %v", err)
	}
}

func TestGoalObservationsNormalizeOnLoad(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	s := newSnapshot(t.TempDir())
	testutil.Check(t, s.save())
	raw, err := os.ReadFile(filepath.Join(dir(), s.ID, "session.json"))
	testutil.Check(t, err)
	decode := func(fields string) (diskSnapshot, error) {
		return decodeManifest([]byte(strings.Replace(string(raw), "{", `{"goal":{"objective":"verify","status":"active",`+fields+`},`, 1)), s.ID)
	}
	for _, tc := range []struct{ fields, want string }{
		{`"last_observation":"old"`, "old"},
		{`"last_observation":"old","recent_observations":["current"]`, "current"},
		{`"recent_observations":["current"]`, "current"},
	} {
		d, err := decode(tc.fields)
		testutil.Check(t, err)
		if g := d.Goal; g == nil || g.Status != "active" || g.Objective != "verify" || len(g.RecentObservations) != 1 || g.RecentObservations[0] != tc.want {
			t.Errorf("%s: goal = %+v", tc.fields, g)
		}
		encoded, err := json.Marshal(d)
		testutil.Check(t, err)
		if strings.Contains(string(encoded), `"last_observation"`) {
			t.Error("retired observation persisted")
		}
	}
	if _, err := decode(`"unknown_field":1`); err == nil {
		t.Error("accepted unknown goal field")
	}
}

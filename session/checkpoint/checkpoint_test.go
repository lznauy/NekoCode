package checkpoint

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"nekocode/internal/filelock"
	"nekocode/internal/fs"
	"nekocode/internal/testutil"
)

func TestChangeKindKeepsManifestJSONCompatible(t *testing.T) {
	var item entry
	if err := json.Unmarshal([]byte(`{"path":"main.go","change":"modified"}`), &item); err != nil {
		t.Fatal(err)
	}
	if item.Change != ChangeModified {
		t.Fatalf("decoded change = %q, want %q", item.Change, ChangeModified)
	}
	data, err := json.Marshal(entry{Path: "main.go", Change: ChangeCreated})
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"path":"main.go","before":"","change":"created"}` {
		t.Fatalf("encoded entry = %s", data)
	}
}

func TestFinalizeReportsFailureToPersistWrittenVersion(t *testing.T) {
	m := New(t.TempDir())
	testutil.Check(t, m.Activate("session", nil, 0))
	turn, err := m.BeginMessage("session", "create")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "created.txt")
	if err := m.Capture(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("created"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := m.turnDir("session", turn)
	manifestPath := filepath.Join(dir, manifestName)
	savedPath := filepath.Join(dir, "saved-manifest")
	if err := os.Rename(manifestPath, savedPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(manifestPath, 0o700); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = os.Remove(manifestPath)
		_ = os.Rename(savedPath, manifestPath)
	}()
	if err := m.Finalize(path); err == nil {
		t.Fatal("missing written version persistence error")
	}
}

func TestFinalizeNoOpFailureRetainsSnapshotAndCapture(t *testing.T) {
	m := New(t.TempDir())
	testutil.Check(t, m.Activate("session", nil, 0))
	turn, err := m.BeginMessage("session", "no-op")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "unchanged.txt")
	if err := os.WriteFile(path, []byte("same"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.Capture(path); err != nil {
		t.Fatal(err)
	}
	dir := m.turnDir("session", turn)
	manifestPath := filepath.Join(dir, manifestName)
	savedPath := filepath.Join(dir, "saved-manifest")
	if err := os.Rename(manifestPath, savedPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(manifestPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := m.Finalize(path); err == nil {
		t.Fatal("finalize unexpectedly succeeded with an unwritable manifest")
	}
	snapshotPath := filepath.Join(dir, snapshotName(path))
	if _, err := os.Stat(snapshotPath); err != nil {
		t.Fatalf("failed finalize removed snapshot: %v", err)
	}
	if len(m.active.Entries) != 1 {
		t.Fatalf("failed finalize removed capture: %+v", m.active.Entries)
	}
	if err := os.Remove(manifestPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(savedPath, manifestPath); err != nil {
		t.Fatal(err)
	}
	if err := m.Finalize(path); err != nil {
		t.Fatal(err)
	}
	if len(m.active.Entries) != 0 {
		t.Fatalf("successful retry retained no-op capture: %+v", m.active.Entries)
	}
	if _, err := os.Stat(snapshotPath); !os.IsNotExist(err) {
		t.Fatalf("successful retry retained snapshot: %v", err)
	}
}

func TestRewindRestoresModifiedCreatedAndDeletedFiles(t *testing.T) {
	root := t.TempDir()
	work := t.TempDir()
	modified := filepath.Join(work, "modified.bin")
	created := filepath.Join(work, "created.txt")
	deleted := filepath.Join(work, "deleted.txt")
	original := []byte{0, 1, 2, '\r', '\n', 255}
	if err := os.WriteFile(modified, original, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(deleted, []byte("restore me"), 0o600); err != nil {
		t.Fatal(err)
	}

	m := New(root)
	testutil.Check(t, m.Activate("session-1", nil, 0))
	turn, err := m.BeginMessage("session-1", "Update binary handling")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{modified, created, deleted} {
		if err := m.Capture(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(modified, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(created, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(deleted); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{modified, created, deleted} {
		if err := m.Finalize(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Finish("session-1"); err != nil {
		t.Fatal(err)
	}
	history, err := m.History("session-1")
	if err != nil || len(history) != 1 || len(history[0].Changes) != 3 {
		t.Fatalf("history = %+v err=%v", history, err)
	}

	// Simulate session reload: only the persisted turn index is carried in
	// session.json; manifests and bytes remain on disk.
	reloaded := New(root)
	testutil.Check(t, reloaded.Activate("session-1", m.Index("session-1"), m.Next("session-1")))
	result, err := reloaded.Rewind("session-1", turn)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Changes) != 3 {
		t.Fatalf("rollback changes = %+v, want 3 unique paths", result.Changes)
	}
	actions := make(map[string]string, len(result.Changes))
	for _, change := range result.Changes {
		actions[change.Path] = change.Action
	}
	if actions[created] != RollbackRemovedCreatedFile || actions[modified] != RollbackRestoredFile || actions[deleted] != RollbackRestoredDeletedFile {
		t.Fatalf("rollback actions = %+v", actions)
	}
	got, err := os.ReadFile(modified)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, original) {
		t.Fatalf("modified bytes = %v, want %v", got, original)
	}
	info, err := os.Stat(modified)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("modified mode = %v, want 0640", info.Mode().Perm())
	}
	if _, err := os.Stat(created); !os.IsNotExist(err) {
		t.Fatalf("created file survived rewind: %v", err)
	}
	if got, err := os.ReadFile(deleted); err != nil || string(got) != "restore me" {
		t.Fatalf("deleted file restore = %q err=%v", got, err)
	}
	if index := reloaded.Index("session-1"); len(index) != 0 {
		t.Fatalf("rewound index = %v, want empty", index)
	}
	firstChange := result.Changes[0]
	result.Changes[0].Path = "changed by caller"
	pending := reloaded.Recovered("session-1")
	if len(pending) != 1 || pending[0].RewindID != result.RewindID || pending[0].Turn != turn {
		t.Fatalf("pending committed rewind = %+v", pending)
	}
	if pending[0].Changes[0] != firstChange {
		t.Fatal("caller modified pending rewind through return value")
	}
	pending[0].Changes[0].Path = "changed again"
	if reloaded.Recovered("session-1")[0].Changes[0] != firstChange {
		t.Fatal("recovered changes share mutable storage")
	}
	if err := reloaded.AcknowledgeRecovered("session-1", result.RewindID); err != nil {
		t.Fatal(err)
	}
	if next, err := reloaded.BeginMessage("session-1", "Continue work"); err != nil || next != "2" {
		t.Fatalf("next turn after rewind = %q err=%v, want 2", next, err)
	}
}

func TestHistoryRejectsManifestWithoutValidAuthentication(t *testing.T) {
	m := New(t.TempDir())
	testutil.Check(t, m.Activate("session", nil, 0))
	turn, err := m.BeginMessage("session", "original")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Finish("session"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(m.turnDir("session", turn), manifestName)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tampered := strings.Replace(string(data), "original", "modified", 1)
	if err := os.WriteFile(path, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	history, err := m.History("session")
	if err == nil || !strings.Contains(err.Error(), "authentication failed") {
		t.Fatalf("unauthenticated manifest history = %+v err=%v", history, err)
	}
}

func TestUnsignedCheckpointRequiresCurrentManifest(t *testing.T) {
	root := t.TempDir()
	work := t.TempDir()
	path := filepath.Join(work, "legacy.txt")
	if err := os.WriteFile(path, []byte("after"), 0o644); err != nil {
		t.Fatal(err)
	}
	turnDir := filepath.Join(root, "session", "1")
	if err := secureDir(turnDir); err != nil {
		t.Fatal(err)
	}
	legacy := manifest{
		Turn: "1",
		Entries: []entry{{
			Path: path, Before: "file", Change: ChangeModified,
			Snapshot: snapshotName(path), Mode: 0o644,
		}},
	}
	if err := os.WriteFile(filepath.Join(turnDir, snapshotName(path)), []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(legacy, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(turnDir, manifestName), data, 0o600); err != nil {
		t.Fatal(err)
	}

	m := New(root)
	testutil.Check(t, m.Activate("session", []string{"1"}, 1))
	if _, err := m.History("session"); err == nil || !strings.Contains(err.Error(), "unsupported manifest version") {
		t.Fatalf("old checkpoint accepted: %v", err)
	}
	if _, err := m.Rewind("session", "1"); err == nil {
		t.Fatal("rewound an unsigned checkpoint")
	}
	after, err := os.ReadFile(filepath.Join(turnDir, manifestName))
	if err != nil || string(after) != string(data) {
		t.Fatal("old checkpoint was modified", err)
	}
}

func TestConcurrentManagersPublishOneCompleteAuthenticationKey(t *testing.T) {
	root := t.TempDir()
	start := make(chan struct{})
	errCh := make(chan error, 8)
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			m := New(root)
			sessionID := "session-" + strconv.Itoa(worker)
			if err := m.Activate(sessionID, nil, 0); err != nil {
				errCh <- err
				return
			}
			if _, err := m.BeginMessage(sessionID, "concurrent"); err != nil {
				errCh <- err
				return
			}
			if err := m.Finish(sessionID); err != nil {
				errCh <- err
			}
		}(worker)
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	key, err := readAuthKey(filepath.Join(root, macKeyName))
	if err != nil || len(key) != 32 {
		t.Fatalf("published authentication key length = %d err=%v", len(key), err)
	}
}

func TestAuthenticatedManifestCannotMoveAcrossSessions(t *testing.T) {
	root := t.TempDir()
	m := New(root)
	testutil.Check(t, m.Activate("session-a", nil, 0))
	if _, err := m.BeginMessage("session-a", "signed for A"); err != nil {
		t.Fatal(err)
	}
	if err := m.Finish("session-a"); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(m.turnDir("session-a", "1"), manifestName)
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	destinationDir := m.turnDir("session-b", "1")
	if err := secureDir(destinationDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destinationDir, manifestName), data, 0o600); err != nil {
		t.Fatal(err)
	}
	testutil.Check(t, m.Activate("session-b", []string{"1"}, 1))
	if _, err := m.History("session-b"); err == nil || !strings.Contains(err.Error(), "manifest session") {
		t.Fatalf("cross-session manifest error = %v", err)
	}
}

func TestFinishRetainsNoOpMessageAnchor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "same.txt")
	if err := os.WriteFile(path, []byte("same"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := New(t.TempDir())
	testutil.Check(t, m.Activate("session", nil, 0))
	turn, err := m.BeginMessage("session", "Inspect this file without changing it")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Capture(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Finalize(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Finish("session"); err != nil {
		t.Fatal(err)
	}
	if turns := m.Index("session"); !reflect.DeepEqual(turns, []string{turn}) {
		t.Fatalf("message anchor index = %v, want [%s]", turns, turn)
	}
	history, err := m.History("session")
	if err != nil || len(history) != 1 || history[0].UserMessage != "Inspect this file without changing it" || len(history[0].Changes) != 0 {
		t.Fatalf("message anchor history = %+v err=%v", history, err)
	}
	if _, err := m.Rewind("session", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.turnDir("session", turn)); !os.IsNotExist(err) {
		t.Fatalf("rewound message anchor survived: %v", err)
	}
}

func TestBeginRejectsOverlappingTurns(t *testing.T) {
	m := New(t.TempDir())
	testutil.Check(t, m.Activate("session", nil, 0))
	if _, err := m.BeginMessage("session", "first"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.BeginMessage("session", "overlap"); err == nil {
		t.Fatal("second Begin replaced an active checkpoint turn")
	}
	if err := m.Finish("session"); err != nil {
		t.Fatal(err)
	}
	if turn, err := m.BeginMessage("session", "second"); err != nil || turn != "2" {
		t.Fatalf("Begin after Finish = %q, %v", turn, err)
	}
}

func TestFinishKeepsLatestHundredMessageAnchors(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(path, []byte("0"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := New(root)
	testutil.Check(t, m.Activate("session", nil, 0))
	for i := 1; i <= 102; i++ {
		if _, err := m.BeginMessage("session", "Change file"); err != nil {
			t.Fatal(err)
		}
		if err := m.Capture(path); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte{byte(i)}, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := m.Finalize(path); err != nil {
			t.Fatal(err)
		}
		if err := m.Finish("session"); err != nil {
			t.Fatal(err)
		}
	}

	wantTurns := make([]string, 0, MaxTurnsPerSession)
	for i := 3; i <= 102; i++ {
		wantTurns = append(wantTurns, strconv.Itoa(i))
	}
	if got := m.Index("session"); !reflect.DeepEqual(got, wantTurns) {
		t.Fatalf("retained turns = %v, want %v", got, wantTurns)
	}
	for _, turn := range []string{"1", "2"} {
		if _, err := os.Stat(m.turnDir("session", turn)); !os.IsNotExist(err) {
			t.Fatalf("pruned turn %s survived: %v", turn, err)
		}
	}
	history, err := m.History("session")
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != MaxTurnsPerSession || history[0].Turn != "102" || history[len(history)-1].Turn != "3" {
		t.Fatalf("history order = %+v", history)
	}
}

func TestRewindRejectsInFlightMutation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "busy.txt")
	if err := os.WriteFile(path, []byte("before"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := New(t.TempDir())
	testutil.Check(t, m.Activate("session", nil, 0))
	if _, err := m.BeginMessage("session", "Modify busy file"); err != nil {
		t.Fatal(err)
	}
	if err := m.Capture(path); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Rewind("session", ""); err == nil {
		t.Fatal("rewind succeeded while mutation was in flight")
	}
	if err := os.WriteFile(path, []byte("after"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.Finalize(path); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Rewind("session", ""); err != nil {
		t.Fatal(err)
	}
}

func TestBeginStoresBoundedSingleLineMessagePreview(t *testing.T) {
	m := New(t.TempDir())
	testutil.Check(t, m.Activate("session", nil, 0))
	message := "  first \x1bline\n\t" + strings.Repeat("界", maxMessageRunes) + "  "
	if _, err := m.BeginMessage("session", message); err != nil {
		t.Fatal(err)
	}
	if err := m.Finish("session"); err != nil {
		t.Fatal(err)
	}
	history, err := m.History("session")
	if err != nil || len(history) != 1 {
		t.Fatalf("history = %+v err=%v", history, err)
	}
	if strings.ContainsAny(history[0].UserMessage, "\x1b\n\t") || !strings.HasSuffix(history[0].UserMessage, "…") || len([]rune(history[0].UserMessage)) != maxMessageRunes {
		t.Fatalf("message preview = %q", history[0].UserMessage)
	}
}

func TestHistoryAndRewindStripPersistedFormatControls(t *testing.T) {
	m := New(t.TempDir())
	testutil.Check(t, m.Activate("session", nil, 0))
	turn, err := m.BeginMessage("session", "safe")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Finish("session"); err != nil {
		t.Fatal(err)
	}
	mf, err := m.readManifest(m.turnDir("session", turn))
	if err != nil {
		t.Fatal(err)
	}
	mf.UserMessage = "visible\u202Espoof\u2066text"
	if err := m.writeManifest(m.turnDir("session", turn), mf); err != nil {
		t.Fatal(err)
	}
	history, err := m.History("session")
	if err != nil || len(history) != 1 {
		t.Fatalf("history = %+v err=%v", history, err)
	}
	if strings.ContainsAny(history[0].UserMessage, "\u202E\u2066") {
		t.Fatalf("history exposed bidi controls: %q", history[0].UserMessage)
	}
	result, err := m.Rewind("session", turn)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(result.UserMessage, "\u202E\u2066") {
		t.Fatalf("rewind result exposed bidi controls: %q", result.UserMessage)
	}
}

type snapshotWriter func([]byte) (int, error)

func (write snapshotWriter) Write(data []byte) (int, error) { return write(data) }

func TestSnapshotRejectsConcurrentSourceChange(t *testing.T) {
	for _, change := range []string{"replace", "write", "mode"} {
		t.Run(change, func(t *testing.T) {
			if runtime.GOOS == "windows" && change != "write" {
				t.Skip("open file replacement and Unix modes")
			}
			path := filepath.Join(t.TempDir(), "source")
			testutil.Check(t, os.WriteFile(path, []byte("first"), 0600))
			old := time.Unix(1600000000, 0)
			testutil.Check(t, os.Chtimes(path, old, old))
			writes := 0
			_, err := streamVersion(path, snapshotWriter(func(b []byte) (int, error) {
				writes++
				switch change {
				case "replace":
					testutil.Check(t, os.WriteFile(path+".new", []byte("other"), 0600))
					testutil.Check(t, os.Chtimes(path+".new", old, old))
					testutil.Check(t, os.Rename(path+".new", path))
				case "write":
					testutil.Check(t, os.WriteFile(path, []byte("other"), 0600))
				case "mode":
					testutil.Check(t, os.Chmod(path, 0700))
				}
				return len(b), nil
			}))
			if writes != 1 || err == nil {
				t.Fatalf("source changed mid-stream: writes=%d err=%v", writes, err)
			}
		})
	}
}

func TestRewindSnapshotDigestFailureLeavesEveryFileUnchanged(t *testing.T) {
	root := t.TempDir()
	work := t.TempDir()
	first := filepath.Join(work, "a.txt")
	second := filepath.Join(work, "b.txt")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte("before"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m := New(root)
	testutil.Check(t, m.Activate("session", nil, 0))
	turn, err := m.BeginMessage("session", "change both")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{first, second} {
		if err := m.Capture(path); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("after"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := m.Finalize(path); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.Finish("session"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.turnDir("session", turn), snapshotName(second)), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	original := make(map[string]os.FileInfo)
	for _, path := range []string{first, second} {
		updated := time.Unix(1600000000, 0)
		testutil.Check(t, os.Chtimes(path, updated, updated))
		original[path], err = os.Stat(path)
		testutil.Check(t, err)
	}
	if _, err := m.Rewind("session", turn); err == nil {
		t.Fatal("rewind unexpectedly succeeded with a tampered snapshot")
	}
	for _, path := range []string{first, second} {
		current, err := os.Stat(path)
		testutil.Check(t, err)
		if !os.SameFile(original[path], current) || !original[path].ModTime().Equal(current.ModTime()) {
			t.Errorf("failed verification replaced %s", filepath.Base(path))
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != "after" {
			t.Fatalf("%s changed after failed rewind: %q err=%v", path, data, err)
		}
	}
	if got := m.Index("session"); !reflect.DeepEqual(got, []string{turn}) {
		t.Fatalf("failed rewind changed checkpoint index: %v", got)
	}
}

func TestRewindFailureAfterStagingOnlyUndoesPublishedFiles(t *testing.T) {
	for _, change := range []string{"snapshot", "workspace"} {
		t.Run(change, func(t *testing.T) {
			m := New(t.TempDir())
			turn, err := m.BeginMessage("s", "edit")
			testutil.Check(t, err)
			dir := t.TempDir()
			first, second := filepath.Join(dir, "a"), filepath.Join(dir, "b")
			for _, path := range []string{first, second} {
				testutil.Check(t, os.WriteFile(path, []byte("before"), 0o600))
				testutil.Check(t, m.Capture(path))
				testutil.Check(t, os.WriteFile(path, []byte("after"), 0o600))
				testutil.Check(t, m.Finalize(path))
			}
			testutil.Check(t, m.Finish("s"))
			stage, err := os.MkdirTemp(m.sessionDir("s"), ".rewind-")
			testutil.Check(t, err)
			j := rewindJournal{ID: filepath.Base(stage), Session: "s", Target: turn, Turns: []string{turn}, Phase: "prepared"}
			plan, err := m.planRewind(&j)
			testutil.Check(t, err)
			testutil.Check(t, m.prepareRewind(stage, plan, &j))
			testutil.Check(t, m.stageRewind(stage, plan, j))
			want := "after"
			if change == "snapshot" {
				testutil.Check(t, os.WriteFile(filepath.Join(stage, turn, snapshotName(second)), []byte("damaged"), 0o600))
			} else {
				want = "someone else's edit"
				testutil.Check(t, os.WriteFile(second, []byte(want), 0o600))
			}
			unmodified, err := os.Stat(second)
			testutil.Check(t, err)
			if err := m.applyRewind(stage, plan, j); err == nil {
				t.Fatal("rewound after a change during staging")
			}
			for path, expected := range map[string]string{first: "after", second: want} {
				data, err := os.ReadFile(path)
				testutil.Check(t, err)
				if string(data) != expected {
					t.Fatalf("%s=%q, want %q", path, data, expected)
				}
			}
			current, err := os.Stat(second)
			testutil.Check(t, err)
			if !os.SameFile(unmodified, current) {
				t.Fatal("unpublished target was replaced")
			}
			entries, err := os.ReadDir(dir)
			testutil.Check(t, err)
			if len(entries) != 2 {
				t.Fatalf("failed rewind left temporary files: %v", entries)
			}
			if _, err := os.Stat(m.turnDir("s", turn)); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(stage); !os.IsNotExist(err) {
				t.Fatalf("staging area left behind: %v", err)
			}
		})
	}
}

func TestActivateRecoversInterruptedRewindJournal(t *testing.T) {
	root, path, turn := stageInterruptedRewind(t)

	reloaded := New(root)
	testutil.Check(t, reloaded.Activate("session", []string{turn}, 1))
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "after" {
		t.Fatalf("recovered workspace = %q err=%v", data, err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("recovered mode = %v err=%v", info, err)
	}
	if got := reloaded.Index("session"); !reflect.DeepEqual(got, []string{turn}) {
		t.Fatalf("recovered checkpoint index = %v", got)
	}
	if _, err := os.Stat(reloaded.turnDir("session", turn)); err != nil {
		t.Fatalf("checkpoint turn was not restored: %v", err)
	}
	if matches, _ := filepath.Glob(filepath.Join(root, "session", ".rewind-*")); len(matches) != 0 {
		t.Fatalf("rewind staging area survived recovery: %v", matches)
	}
}

func TestRewindRejectsTamperedManifestPathsAndSnapshots(t *testing.T) {
	m := New(t.TempDir())
	testutil.Check(t, m.Activate("session", nil, 0))
	turn, err := m.BeginMessage("session", "safe")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Finish("session"); err != nil {
		t.Fatal(err)
	}
	mf, err := m.readManifest(m.turnDir("session", turn))
	if err != nil {
		t.Fatal(err)
	}
	mf.Entries = []entry{{Path: filepath.Join(t.TempDir(), "victim"), Before: "file", Change: ChangeModified, Snapshot: "../outside", Mode: 0o644}}
	if err := m.writeManifest(m.turnDir("session", turn), mf); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Rewind("session", turn); err == nil || !strings.Contains(err.Error(), "invalid snapshot") {
		t.Fatalf("tampered manifest error = %v", err)
	}
}

func TestRotateMessageCreatesAFileRestoreBoundary(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(path, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := New(root)
	testutil.Check(t, m.Activate("session", nil, 0))
	first, err := m.BeginMessage("session", "First request")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Capture(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("first"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.Finalize(path); err != nil {
		t.Fatal(err)
	}
	if err := m.RotateMessage("Steer the running agent"); err != nil {
		t.Fatal(err)
	}
	if err := m.Capture(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("steered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.Finalize(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Finish("session"); err != nil {
		t.Fatal(err)
	}
	history, err := m.History("session")
	if err != nil || len(history) != 2 || history[0].UserMessage != "Steer the running agent" || history[1].Turn != first {
		t.Fatalf("history = %+v err=%v", history, err)
	}
	if _, err := m.Rewind("session", history[0].Turn); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "first" {
		t.Fatalf("rewind to steering boundary = %q err=%v", data, err)
	}
}

func TestHistoryReconcilesMissingPersistedManifest(t *testing.T) {
	m := New(t.TempDir())
	testutil.Check(t, m.Activate("session", nil, 0))
	first, err := m.BeginMessage("session", "First")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Finish("session"); err != nil {
		t.Fatal(err)
	}
	second, err := m.BeginMessage("session", "Second")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Finish("session"); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(m.turnDir("session", first)); err != nil {
		t.Fatal(err)
	}
	history, err := m.History("session")
	if err != nil || len(history) != 1 || history[0].Turn != second {
		t.Fatalf("reconciled history = %+v err=%v", history, err)
	}
	if got := m.Index("session"); !reflect.DeepEqual(got, []string{second}) {
		t.Fatalf("reconciled index = %v", got)
	}
}

func TestRotateMessageFailureKeepsPreviousAnchorActive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(path, []byte("before"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := New(t.TempDir())
	testutil.Check(t, m.Activate("session", nil, 0))
	first, err := m.BeginMessage("session", "Initial request")
	if err != nil {
		t.Fatal(err)
	}
	// Block creation of the next checkpoint directory without disturbing the
	// current manifest, simulating a filesystem failure during rotation.
	if err := os.WriteFile(m.turnDir("session", "2"), []byte("blocked"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.RotateMessage("Steering request"); err == nil {
		t.Fatal("rotation unexpectedly succeeded")
	}
	if err := m.Capture(path); err != nil {
		t.Fatalf("previous anchor was not restored: %v", err)
	}
	if err := os.WriteFile(path, []byte("after"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.Finalize(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Finish("session"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Rewind("session", first); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "before" {
		t.Fatalf("restored file = %q err=%v", data, err)
	}
}

func TestChangedFileStates(t *testing.T) {
	const chunk = 32 * 1024
	for _, tc := range []struct {
		name                      string
		before, after             string
		absentBefore, absentAfter bool
		mode                      os.FileMode
		wantChanged               bool
		wantKind                  ChangeKind
	}{
		{name: "unchanged empty", wantKind: ChangeModified},
		{name: "unchanged multiple chunks", before: strings.Repeat("a", chunk*3+1), after: strings.Repeat("a", chunk*3+1), wantKind: ChangeModified},
		{name: "unchanged exact chunk", before: strings.Repeat("a", chunk), after: strings.Repeat("a", chunk), wantKind: ChangeModified},
		{name: "changed last byte", before: strings.Repeat("a", chunk*3), after: strings.Repeat("a", chunk*3-1) + "b", wantChanged: true, wantKind: ChangeModified},
		{name: "different size", before: "before", after: "after", wantChanged: true, wantKind: ChangeModified},
		{name: "permissions only", before: "same", after: "same", mode: 0644, wantChanged: true, wantKind: ChangeModified},
		{name: "created", absentBefore: true, after: "new", wantChanged: true, wantKind: ChangeCreated},
		{name: "still absent", absentBefore: true, absentAfter: true},
		{name: "deleted", before: "old", absentAfter: true, wantChanged: true, wantKind: ChangeDeleted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := New(t.TempDir())
			if _, err := m.BeginMessage("session", "Update the workspace"); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "file")
			if !tc.absentBefore {
				if err := os.WriteFile(path, []byte(tc.before), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := m.Capture(path); err != nil {
				t.Fatal(err)
			}
			if tc.absentAfter {
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			} else {
				if err := os.WriteFile(path, []byte(tc.after), 0600); err != nil {
					t.Fatal(err)
				}
				if tc.mode != 0 {
					if err := os.Chmod(path, tc.mode); err != nil {
						t.Fatal(err)
					}
				}
			}
			changed, kind, _, err := m.changed(m.active.Entries[0])
			if err != nil {
				t.Fatal(err)
			}
			if changed != tc.wantChanged || kind != tc.wantKind {
				t.Fatalf("got (%v,%q), want (%v,%q)", changed, kind, tc.wantChanged, tc.wantKind)
			}
		})
	}
}

func TestChangedRetainsSnapshotErrorsForDifferentSize(t *testing.T) {
	m := New(t.TempDir())
	if _, err := m.BeginMessage("session", "Update the workspace"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.Capture(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("changed size"), 0600); err != nil {
		t.Fatal(err)
	}
	item := m.active.Entries[0]
	snapshot := filepath.Join(m.activeDir(), item.Snapshot)
	if err := os.Remove(snapshot); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.changed(item); err == nil {
		t.Fatal("missing snapshot was ignored")
	}
	if err := os.Mkdir(snapshot, 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := m.changed(item); err == nil {
		t.Fatal("non-file snapshot was ignored")
	}
}

func BenchmarkChangedLargeUnmodifiedFile(b *testing.B) {
	m := New(b.TempDir())
	if _, err := m.BeginMessage("session", "Update the workspace"); err != nil {
		b.Fatal(err)
	}
	path := filepath.Join(b.TempDir(), "file")
	const size = 8 * 1024 * 1024
	if err := os.WriteFile(path, []byte(strings.Repeat("a", size)), 0600); err != nil {
		b.Fatal(err)
	}
	if err := m.Capture(path); err != nil {
		b.Fatal(err)
	}
	item := m.active.Entries[0]
	b.SetBytes(size)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		changed, _, _, err := m.changed(item)
		if err != nil || changed {
			b.Fatalf("changed=%v, err=%v", changed, err)
		}
	}
}

func TestRestartPreservesTurnMissingFromSessionIndex(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(t.TempDir(), "notes")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	m := New(root)
	testutil.Check(t, m.Activate("session", nil, 0))
	turn, err := m.BeginMessage("session", "first")
	if err != nil {
		t.Fatal(err)
	}
	if err = m.Capture(path); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("updated"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = m.Finalize(path); err != nil {
		t.Fatal(err)
	}

	// The workspace and checkpoint reached disk before the session manifest did.
	restarted := New(root)
	testutil.Check(t, restarted.Activate("session", nil, 0))
	next, err := restarted.BeginMessage("session", "next")
	if err != nil || next == turn {
		t.Fatalf("turn reused: first=%q next=%q err=%v", turn, next, err)
	}
	if err = restarted.Finish("session"); err != nil {
		t.Fatal(err)
	}
	history, err := restarted.History("session")
	if err != nil || len(history) != 2 || history[1].UserMessage != "first" || len(history[1].Changes) != 1 {
		t.Fatalf("history=%+v err=%v", history, err)
	}
	if _, err = restarted.Rewind("session", turn); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "original" {
		t.Fatalf("rewound file=%q err=%v", data, err)
	}
}

func stageInterruptedRewind(t *testing.T) (string, string, string) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(path, []byte("before"), 0o640); err != nil {
		t.Fatal(err)
	}
	m := New(root)
	testutil.Check(t, m.Activate("session", nil, 0))
	turn, err := m.BeginMessage("session", "change")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Capture(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("after"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.Finalize(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Finish("session"); err != nil {
		t.Fatal(err)
	}

	stageDir, err := os.MkdirTemp(filepath.Join(root, "session"), ".rewind-")
	if err != nil {
		t.Fatal(err)
	}
	rollbackDir := filepath.Join(stageDir, rewindRollbackDir)
	if err := secureDir(rollbackDir); err != nil {
		t.Fatal(err)
	}
	rollbackName := snapshotName(path)
	if err := os.WriteFile(filepath.Join(rollbackDir, rollbackName), []byte("after"), 0o600); err != nil {
		t.Fatal(err)
	}
	saved, err := currentVersion(filepath.Join(rollbackDir, rollbackName))
	testutil.Check(t, err)
	journal := rewindJournal{
		ID: filepath.Base(stageDir), Session: "session", Phase: "staged", Target: turn, Turns: []string{turn},
		Files:   []rewindRollback{{Path: path, Exists: true, Snapshot: rollbackName, Digest: saved.Digest, Mode: 0o640}},
		Changes: []RollbackChange{{Path: path, Action: RollbackRestoredFile}},
	}
	if err := m.writeRewindJournal(stageDir, journal); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(m.turnDir("session", turn), filepath.Join(stageDir, turn)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("before"), 0o640); err != nil {
		t.Fatal(err)
	}

	return root, path, turn
}

func TestReloadClearsRewindAcknowledgedByAnotherWindow(t *testing.T) {
	root := t.TempDir()
	first := New(root)
	turn, err := first.BeginMessage("session", "first")
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Finish("session"); err != nil {
		t.Fatal(err)
	}
	result, err := first.Rewind("session", turn)
	if err != nil {
		t.Fatal(err)
	}
	second := New(root)
	if err := second.Activate("session", nil, 1); err != nil {
		t.Fatal(err)
	}
	if err := second.AcknowledgeRecovered("session", result.RewindID); err != nil {
		t.Fatal(err)
	}
	if err := first.Activate("session", nil, 1); err != nil {
		t.Fatal(err)
	}
	if pending := first.Recovered("session"); len(pending) != 0 {
		t.Fatalf("already acknowledged rewind still pending: %+v", pending)
	}
}

func TestVisibleHistoryRetainsTemporarilyStagedTurns(t *testing.T) {
	root, _, turn := stageInterruptedRewind(t)
	reader := New(root)
	reader.ActivateView("session", []string{turn}, 1)
	if history, err := reader.VisibleHistory("session"); err != nil || len(history) != 0 {
		t.Fatalf("history during staging = %v, %v", history, err)
	}

	writer := New(root)
	if err := writer.Activate("session", []string{turn}, 1); err != nil {
		t.Fatal(err)
	}
	history, err := reader.VisibleHistory("session")
	if err != nil || len(history) != 1 || history[0].Turn != turn {
		t.Fatalf("history after recovery = %v, %v", history, err)
	}
}

func TestRecoverInterruptedRewindWithBracketedDataDirectory(t *testing.T) {
	root, path, turn := stageInterruptedRewind(t)
	bracketed := filepath.Join(t.TempDir(), "Local [Work]")
	if err := os.Rename(root, bracketed); err != nil {
		t.Fatal(err)
	}
	m := New(bracketed)
	m.ActivateView("session", []string{turn}, 1)
	reserved, released := false, false
	err := m.PrepareWrite("session", func(paths []string) (func(), error) {
		if !reflect.DeepEqual(paths, []string{path}) {
			t.Errorf("recovery paths = %v", paths)
		}
		reserved = true
		return func() { released = true }, nil
	})
	if err != nil || !reserved || !released {
		t.Fatalf("recovery reservation acquired=%v released=%v: %v", reserved, released, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "after" {
		t.Fatalf("interrupted rewind left workspace at %q, %v", data, err)
	}
}

func TestRecoverInterruptedRewindKeepsLaterEdits(t *testing.T) {
	root, path, turn := stageInterruptedRewind(t)
	if err := os.WriteFile(path, []byte("later edit"), 0600); err != nil {
		t.Fatal(err)
	}
	m := New(root)
	if err := m.Activate("session", []string{turn}, 1); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "later edit" {
		t.Fatalf("workspace=%q err=%v", data, err)
	}
	if got := m.Index("session"); !reflect.DeepEqual(got, []string{turn}) {
		t.Fatal(got)
	}
}

func TestRecoveryChecksStageIdentityBeforeReservingFiles(t *testing.T) {
	root, path, turn := stageInterruptedRewind(t)
	stages, err := filepath.Glob(filepath.Join(root, "session", ".rewind-*"))
	if err != nil || len(stages) != 1 {
		t.Fatalf("staged rewind: %v %v", stages, err)
	}
	misplaced := filepath.Join(root, "session", ".rewind-wrong")
	testutil.Check(t, os.Rename(stages[0], misplaced))
	m := New(root)
	m.ActivateView("session", []string{turn}, 9)
	err = m.PrepareWrite("session", func([]string) (func(), error) {
		t.Error("reserved workspace paths before verifying the journal identity")
		return nil, filelock.ErrWorkspaceBusy
	})
	if err == nil || errors.Is(err, filelock.ErrWorkspaceBusy) {
		t.Fatalf("misplaced journal error = %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "before" {
		t.Fatalf("invalid journal changed workspace: %q, %v", data, err)
	}
	testutil.Check(t, os.Rename(misplaced, stages[0]))
	testutil.Check(t, m.PrepareWrite("session", nil))
	if turns, next := m.SnapshotIndex("session"); !reflect.DeepEqual(turns, []string{turn}) || next != 9 {
		t.Fatalf("retry lost saved index: turns=%v next=%d", turns, next)
	}
}

func TestRecoveryCanReserveTargetsReplacedByOtherFileTypes(t *testing.T) {
	for _, replacement := range []string{"regular parent", "dangling link"} {
		t.Run(replacement, func(t *testing.T) {
			root, path, turn := stageInterruptedRewind(t)
			changed := path
			if replacement == "regular parent" {
				changed = filepath.Dir(path)
				if err := os.Rename(changed, filepath.Join(t.TempDir(), "previous")); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(changed, []byte("replacement"), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("missing", path); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
			}
			m := New(root)
			m.ActivateView("session", []string{turn}, 1)
			reserved := false
			err := m.PrepareWrite("session", func(paths []string) (func(), error) {
				lease, err := filelock.WorkspaceWriter(filepath.Join(t.TempDir(), "session", "state"), paths...)
				if err != nil {
					return nil, err
				}
				reserved = true
				return lease.Close, nil
			})
			if err != nil || !reserved {
				t.Fatalf("cannot reserve replaced target: reserved=%v, err=%v", reserved, err)
			}
			if replacement == "regular parent" {
				if data, err := os.ReadFile(changed); err != nil || string(data) != "replacement" {
					t.Fatalf("replacement changed: %q, %v", data, err)
				}
			} else if target, err := os.Readlink(path); err != nil || target != "missing" {
				t.Fatalf("replacement link changed: %q, %v", target, err)
			}
		})
	}
}

func TestLateInterruptedRewindReservesRecoveryTargets(t *testing.T) {
	root, file, turn := stageInterruptedRewind(t)
	matches, err := filepath.Glob(filepath.Join(root, "session", ".rewind-*"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("staged rewind: %v %v", matches, err)
	}
	stage := matches[0]
	// Recreate the moment at which the second window opened, with no interrupted rewind yet.
	hidden := filepath.Join(t.TempDir(), "journal")
	if err := os.Rename(stage, hidden); err != nil {
		t.Fatal(err)
	}
	m := New(root)
	anchor := m.turnDir("session", turn)
	if err := os.Rename(filepath.Join(hidden, turn), anchor); err != nil {
		t.Fatal(err)
	}
	if err := m.Activate("session", []string{turn}, 1); err != nil {
		t.Fatal(err)
	}
	// Window A subsequently reaches the staged phase and exits before saving its session.
	if err := os.Rename(anchor, filepath.Join(hidden, turn)); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(hidden, stage); err != nil {
		t.Fatal(err)
	}
	// A different workspace writer now owns the old target, outside B's current project.
	store := filepath.Join(t.TempDir(), "sessions", "s", "background.json")
	lease, err := filelock.WorkspaceWriter(store, file)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	reserve := func(targets []string) (func(), error) {
		v, err := filelock.WorkspaceWriter(store, targets...)
		if err != nil {
			return nil, err
		}
		return v.Close, nil
	}
	if err := m.PrepareWrite("session", reserve); !errors.Is(err, filelock.ErrWorkspaceBusy) {
		t.Fatalf("writer admission did not respect the busy target: %v", err)
	}
	_, err = m.RewindWithWriter("session", turn, reserve)
	if !errors.Is(err, filelock.ErrWorkspaceBusy) {
		t.Fatalf("expected busy, got %v", err)
	}
	data, err := os.ReadFile(file)
	if err != nil || string(data) != "before" {
		t.Fatalf("rejected recovery overwrote the file: %q %v", data, err)
	}
	if _, err = os.Stat(stage); err != nil {
		t.Fatalf("rejected recovery consumed journal: %v", err)
	}
	lease.Close()
	var admitted []string
	_, err = m.RewindWithWriter("session", turn, func(targets []string) (func(), error) {
		release, err := reserve(targets)
		if err == nil {
			data, readErr := os.ReadFile(file)
			if readErr != nil {
				t.Fatal(readErr)
			}
			admitted = append(admitted, string(data))
		}
		return release, err
	})
	if err != nil || !reflect.DeepEqual(admitted, []string{"before", "after"}) {
		t.Fatalf("recovery followed by requested rewind: files at admission %v, err %v", admitted, err)
	}
}

func TestRewindPreservesOtherSessionsFiles(t *testing.T) {
	for _, scenario := range []string{"later edit", "deleted", "interleaved in turn", "interleaved between turns", "legacy"} {
		t.Run(scenario, func(t *testing.T) {
			root, project := t.TempDir(), t.TempDir()
			m := New(root)
			first, err := m.BeginMessage("session", "change both files")
			if err != nil {
				t.Fatal(err)
			}
			change := func(path, content string) {
				t.Helper()
				if err := m.Capture(path); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0600); err != nil {
					t.Fatal(err)
				}
				if err := m.Finalize(path); err != nil {
					t.Fatal(err)
				}
			}
			a, b := filepath.Join(project, "a"), filepath.Join(project, "b")
			change(a, "first")
			change(b, "first")
			if scenario == "legacy" {
				mf, err := m.readManifest(m.activeDir())
				if err != nil {
					t.Fatal(err)
				}
				mf.Entries[1].After = nil
				if err := m.writeManifest(m.activeDir(), mf); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "deleted" {
				if err := os.Remove(b); err != nil {
					t.Fatal(err)
				}
			} else if scenario != "legacy" {
				if err := os.WriteFile(b, []byte("second"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			wantB := "second"
			switch scenario {
			case "legacy":
				wantB = "first"
			case "interleaved between turns":
				if err := m.Finish("session"); err != nil {
					t.Fatal(err)
				}
				if _, err := m.BeginMessage("session", "change b again"); err != nil {
					t.Fatal(err)
				}
				fallthrough
			case "interleaved in turn":
				change(b, "third")
				wantB = "third"
			}
			if err := m.Finish("session"); err != nil {
				t.Fatal(err)
			}
			turns := m.Index("session")
			reader := New(root)
			testutil.Check(t, reader.Activate("session", turns, len(turns)))
			if _, err := reader.Rewind("session", first); err == nil {
				t.Fatal("expected conflict")
			}
			if data, err := os.ReadFile(a); err != nil || string(data) != "first" {
				t.Fatalf("partial rewind: %q %v", data, err)
			}
			data, err := os.ReadFile(b)
			if scenario == "deleted" {
				if !os.IsNotExist(err) {
					t.Fatal("deleted target recreated")
				}
			} else if err != nil || string(data) != wantB {
				t.Fatalf("other edit lost: %q %v", data, err)
			}
			if !reflect.DeepEqual(reader.Index("session"), turns) {
				t.Fatal("conflict consumed history")
			}
		})
	}
}

func TestUnfinishedRepeatEditRetainsInterveningConflict(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(t.TempDir(), "draft")
	m := New(root)
	turn, err := m.BeginMessage("session", "update draft")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Capture(path); err != nil {
		t.Fatal(err)
	}
	put := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put("draft")
	if err := m.Finalize(path); err != nil {
		t.Fatal(err)
	}
	put("other session")
	if err := m.Capture(path); err != nil {
		t.Fatal(err)
	}
	put("draft")
	// The process exits after the second write, before Finalize can persist
	// its result. The surviving first receipt describes the same bytes.
	restarted := New(root)
	if err := restarted.Activate("session", []string{turn}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Rewind("session", turn); err == nil {
		t.Fatal("rewound across an interrupted edit that observed another writer")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "draft" {
		t.Fatalf("workspace changed: %q %v", data, err)
	}
}

func TestRewindDetectsRelocatedProjectDirectory(t *testing.T) {
	for _, kind := range []string{"symlink", "directory"} {
		t.Run(kind, func(t *testing.T) {
			project := t.TempDir()
			dir := filepath.Join(project, "module")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "notes")
			m := New(t.TempDir())
			turn, err := m.BeginMessage("session", "write notes")
			if err != nil {
				t.Fatal(err)
			}
			if err := m.Capture(path); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("same notes"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := m.Finalize(path); err != nil {
				t.Fatal(err)
			}
			if err := m.Finish("session"); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(dir, filepath.Join(project, "archive")); err != nil {
				t.Fatal(err)
			}
			checkout := replacementDirectory(t, dir, kind)
			copyPath := filepath.Join(checkout, "notes")
			if err := os.WriteFile(copyPath, []byte("same notes"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := m.Rewind("session", turn); err == nil {
				t.Fatal("expected relocated path conflict")
			}
			if data, err := os.ReadFile(copyPath); err != nil || string(data) != "same notes" {
				t.Fatalf("other checkout changed: %q %v", data, err)
			}
		})
	}
}

func TestRecoverySkipsRelocatedProjectDirectory(t *testing.T) {
	for _, kind := range []string{"symlink", "directory"} {
		t.Run(kind, func(t *testing.T) {
			root, path, turn := stageInterruptedRewind(t)
			dir := filepath.Dir(path)
			if err := os.Rename(dir, filepath.Join(t.TempDir(), "archive")); err != nil {
				t.Fatal(err)
			}
			other := replacementDirectory(t, dir, kind)
			otherFile := filepath.Join(other, filepath.Base(path))
			if err := os.WriteFile(otherFile, []byte("before"), 0o640); err != nil {
				t.Fatal(err)
			}
			if err := New(root).Activate("session", []string{turn}, 1); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(otherFile); err != nil || string(data) != "before" {
				t.Fatalf("recovery changed other checkout: %q %v", data, err)
			}
		})
	}
}

func replacementDirectory(t *testing.T, dir, kind string) string {
	t.Helper()
	if kind == "directory" {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	dest := t.TempDir()
	if err := os.Symlink(dest, dir); err != nil {
		t.Skipf("directory symlink unavailable: %v", err)
	}
	return dest
}

func TestRejectedRepeatEditPreservesLastWrittenVersion(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(t.TempDir(), "draft")
	m := New(root)
	turn, err := m.BeginMessage("session", "create draft")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Capture(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("mine"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.Finalize(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("theirs"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.Capture(path); err != nil {
		t.Fatal(err)
	}
	// The stale tool call exits without touching the other writer's file.
	if err := m.Finalize(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Finish("session"); err != nil {
		t.Fatal(err)
	}
	restarted := New(root)
	if err := restarted.Activate("session", []string{turn}, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Rewind("session", turn); err == nil {
		t.Fatal("rejected call claimed another writer's result")
	}
	if err := os.WriteFile(path, []byte("mine"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Rewind("session", turn); err != nil {
		t.Fatalf("original receipt was lost after failed edit: %v", err)
	}
}

func TestRewindAcrossNestedDirectoryCreationAndRemoval(t *testing.T) {
	project := t.TempDir()
	dir := filepath.Join(project, "nested")
	path := filepath.Join(dir, "new.txt")
	m := New(t.TempDir())
	first, err := m.BeginMessage("session", "create nested file")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Capture(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("draft"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.Finalize(path); err != nil {
		t.Fatal(err)
	}
	if err := m.RotateMessage("remove last file in directory"); err != nil {
		t.Fatal(err)
	}
	if err := m.Capture(path); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := m.Finalize(path); err != nil {
		t.Fatal(err)
	}
	if err := m.Finish("session"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Rewind("session", first); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("nested file was recreated: %v", err)
	}
}

func TestFinalizeRefusesReplacedDirectory(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "draft")
	m := New(t.TempDir())
	if _, err := m.BeginMessage("session", "write draft"); err != nil {
		t.Fatal(err)
	}
	if err := m.Capture(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, filepath.Join(t.TempDir(), "previous")); err != nil {
		t.Fatal(err)
	}
	replacementDirectory(t, dir, "directory")
	if err := os.WriteFile(path, []byte("other checkout"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.Finalize(path); err == nil {
		t.Fatal("claimed output from a different directory")
	}
	if _, err := m.Rewind("session", ""); err == nil {
		t.Fatal("rewind used unfinished capture")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "other checkout" {
		t.Fatalf("other checkout changed: %q, %v", data, err)
	}
}

func TestRewindAfterDeletionOfLastFileInDirectory(t *testing.T) {
	for _, scenario := range []string{"recreated before rewind", "project replaced before rewind", "same directory at recovery", "replaced before recovery", "project replaced before recovery"} {
		t.Run(scenario, func(t *testing.T) {
			root, project := t.TempDir(), t.TempDir()
			dir := filepath.Join(project, "module")
			path := filepath.Join(dir, "notes.txt")
			if err := os.Mkdir(dir, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("notes"), 0644); err != nil {
				t.Fatal(err)
			}
			m := New(root)
			turn, err := m.BeginMessage("session", "delete last tracked file")
			if err != nil {
				t.Fatal(err)
			}
			if err := m.Capture(path); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
			if err := m.Finalize(path); err != nil {
				t.Fatal(err)
			}
			if err := m.Finish("session"); err != nil {
				t.Fatal(err)
			}
			replaceProject := func() string {
				t.Helper()
				archive := filepath.Join(t.TempDir(), "archive")
				if err := os.Rename(project, archive); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(project, 0755); err != nil {
					t.Fatal(err)
				}
				return archive
			}
			if scenario == "recreated before rewind" || scenario == "project replaced before rewind" {
				if scenario == "project replaced before rewind" {
					replaceProject()
				} else if err := os.Mkdir(dir, 0755); err != nil {
					t.Fatal(err)
				}
				if _, err := m.Rewind("session", turn); err == nil {
					t.Error("rewind accepted the directory created by another session")
				}
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("rewind populated the other directory: %v", err)
				}
				return
			}
			result, err := m.Rewind("session", turn)
			if err != nil {
				t.Fatal(err)
			}
			// Recreate the crash boundary between applying the last file and
			// committing the rewind journal, retaining all actual staging data.
			stage := filepath.Join(root, "session", result.RewindID)
			journal, err := m.readRewindJournal(stage)
			if err != nil {
				t.Fatal(err)
			}
			journal.Phase = "staged"
			if err := m.writeRewindJournal(stage, journal); err != nil {
				t.Fatal(err)
			}
			if scenario == "project replaced before recovery" {
				archive := replaceProject()
				// Even a moved directory with the expected inode belongs to
				// the new checkout now.
				if err := os.Rename(filepath.Join(archive, "module"), dir); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "replaced before recovery" {
				if err := os.Rename(dir, filepath.Join(project, "archived")); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(dir, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("notes"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			if err := New(root).Activate("session", []string{turn}, 1); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if scenario == "same directory at recovery" {
				if !os.IsNotExist(err) {
					t.Fatalf("recovery failed to undo interrupted rewind: %q, %v", data, err)
				}
			} else if err != nil || string(data) != "notes" {
				t.Fatalf("recovery removed another session's file: %q, %v", data, err)
			}
		})
	}
}

func TestRecoverPartiallyRecreatedDirectoriesAndRetry(t *testing.T) {
	for _, phase := range []string{"prepared", "staged"} {
		t.Run(phase, func(t *testing.T) {
			root, project := t.TempDir(), t.TempDir()
			module := filepath.Join(project, "module")
			nested := filepath.Join(module, "sub")
			if err := os.MkdirAll(nested, 0755); err != nil {
				t.Fatal(err)
			}
			files := []string{filepath.Join(module, "first"), filepath.Join(nested, "second")}
			m := New(root)
			turn, err := m.BeginMessage("session", "delete directory tree")
			if err != nil {
				t.Fatal(err)
			}
			for _, path := range files {
				if err := os.WriteFile(path, []byte("draft"), 0644); err != nil {
					t.Fatal(err)
				}
				if err := m.Capture(path); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.RemoveAll(module); err != nil {
				t.Fatal(err)
			}
			for _, path := range files {
				if err := m.Finalize(path); err != nil {
					t.Fatal(err)
				}
			}
			result, err := m.Rewind("session", turn)
			if err != nil {
				t.Fatal(err)
			}
			stage := filepath.Join(root, "session", result.RewindID)
			journal, err := m.readRewindJournal(stage)
			if err != nil {
				t.Fatal(err)
			}
			journal.Phase = phase
			if err := os.Remove(files[1]); err != nil {
				t.Fatal(err)
			}
			if phase == "prepared" {
				// The first directory was published. The second exists only
				// under its transaction-private name, before its ID was saved.
				if err := os.Remove(files[0]); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(nested, journal.parentTemp(nested)); err != nil {
					t.Fatal(err)
				}
				journal.CreatedParents[nested] = ""
			}
			if err := m.writeRewindJournal(stage, journal); err != nil {
				t.Fatal(err)
			}
			restarted := New(root)
			if err := restarted.Activate("session", []string{turn}, 1); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(module); !os.IsNotExist(err) {
				t.Fatalf("interrupted restore left a directory in the workspace: %v", err)
			}
			if _, err := restarted.Rewind("session", turn); err != nil {
				t.Fatal(err)
			}
			for _, path := range files {
				if data, err := os.ReadFile(path); err != nil || string(data) != "draft" {
					t.Fatalf("retry did not restore %s: %q, %v", path, data, err)
				}
			}
		})
	}
}

func TestRewindRejectsDirectoryRecreatedBetweenTurns(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "module")
	path := filepath.Join(dir, "draft")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("original"), 0644); err != nil {
		t.Fatal(err)
	}
	m := New(t.TempDir())
	turn, err := m.BeginMessage("session", "delete module")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Capture(path); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := m.Finalize(path); err != nil {
		t.Fatal(err)
	}
	if err := m.RotateMessage("add draft to new module"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := m.Capture(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("new module draft"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := m.Finalize(path); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Rewind("session", turn); err == nil {
		t.Fatal("rewound across a directory recreated between turns")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "new module draft" {
		t.Fatalf("replacement directory changed: %q %v", data, err)
	}
}

func TestRewindSiblingDeletionsRestoresDirectoryModes(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run("legacy="+strconv.FormatBool(legacy), func(t *testing.T) {
			root, project := t.TempDir(), t.TempDir()
			parent := filepath.Join(project, "private")
			child := filepath.Join(parent, "group")
			a, b := filepath.Join(child, "a"), filepath.Join(child, "b")
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			must(os.Mkdir(parent, 0700))
			must(os.Mkdir(child, 0700))
			must(os.Chmod(child, 0750))
			must(os.WriteFile(a, []byte("first"), 0644))
			must(os.WriteFile(b, []byte("last"), 0644))
			m := New(root)
			first, err := m.BeginMessage("s", "remove first file")
			must(err)
			must(m.Capture(a))
			must(os.Remove(a))
			must(m.Finalize(a))
			must(m.RotateMessage("remove final file"))
			must(m.Capture(b))
			must(os.Remove(b))
			must(os.Remove(child))
			must(os.Remove(parent))
			must(m.Finalize(b))
			if legacy {
				// Previous manifests only identify the direct parent.
				m.active.Entries[0].RemovedParents = nil
				must(m.writeManifest(m.activeDir(), m.active))
			}
			must(m.Finish("s"))
			result, err := m.Rewind("s", first)
			must(err)
			wantChild := os.FileMode(0750)
			if legacy {
				wantChild = 0700
			}
			for dir, want := range map[string]os.FileMode{parent: 0700, child: wantChild} {
				info, err := os.Stat(dir)
				must(err)
				if runtime.GOOS != "windows" && info.Mode().Perm() != want {
					t.Fatalf("%s: mode %o, want %o", dir, info.Mode().Perm(), want)
				}
			}
			for path, want := range map[string]string{a: "first", b: "last"} {
				data, err := os.ReadFile(path)
				must(err)
				if string(data) != want {
					t.Fatalf("%s: content %q", path, data)
				}
			}
			// Recover from the point after both files were published but before
			// the rewind committed, then retry with the recovered anchors.
			stage := filepath.Join(root, "s", result.RewindID)
			j, err := m.readRewindJournal(stage)
			must(err)
			j.Phase = "staged"
			must(m.writeRewindJournal(stage, j))
			restarted := New(root)
			must(restarted.Activate("s", j.Turns, len(j.Turns)))
			if _, err := os.Stat(parent); !os.IsNotExist(err) {
				t.Fatalf("interrupted rewind left its restore tree: %v", err)
			}
			_, err = restarted.Rewind("s", first)
			must(err)
		})
	}
}

func TestNamedSessionCheckpointLifecycle(t *testing.T) {
	for _, id := range []string{"项目 A", ".auth-key", "session~named", ".notes"} {
		t.Run(id, func(t *testing.T) {
			root := t.TempDir()
			m := New(root)
			turn, err := m.BeginMessage(id, "named session")
			if err != nil {
				t.Fatal(err)
			}
			if err := m.Finish(id); err != nil {
				t.Fatal(err)
			}
			if id == ".notes" {
				if _, err := os.Stat(filepath.Join(root, id, turn, manifestName)); err != nil {
					t.Fatalf("legacy checkpoint path: %v", err)
				}
			}
			m = New(root)
			if err := m.Activate(id, nil, 0); err != nil {
				t.Fatal(err)
			}
			if history, err := m.History(id); err != nil || len(history) != 1 || history[0].Turn != turn {
				t.Fatalf("reopened history = %v, err = %v", history, err)
			}
			result, err := m.Rewind(id, turn)
			if err != nil {
				t.Fatal(err)
			}
			m = New(root)
			if err := m.Activate(id, []string{turn}, 1); err != nil {
				t.Fatal(err)
			}
			if results := m.Recovered(id); len(results) != 1 || results[0].RewindID != result.RewindID {
				t.Fatalf("recovered rewinds = %v", results)
			}
			if err := m.AcknowledgeRecovered(id, result.RewindID); err != nil {
				t.Fatal(err)
			}
			if err := m.Delete(id); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(root, macKeyName)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDeletingNamedSessionPreservesOtherCheckpoints(t *testing.T) {
	root := t.TempDir()
	m := New(root)
	turn, err := m.BeginMessage("ordinary", "keep")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Finish("ordinary"); err != nil {
		t.Fatal(err)
	}
	if err := m.Delete(macKeyName); err != nil {
		t.Fatal(err)
	}
	m = New(root)
	if err := m.Activate("ordinary", []string{turn}, 1); err != nil {
		t.Fatal(err)
	}
	if history, err := m.History("ordinary"); err != nil || len(history) != 1 {
		t.Fatalf("other session history = %v, err = %v", history, err)
	}
}

func TestCheckpointOpensAfterLegacyKeyNameCollision(t *testing.T) {
	root := t.TempDir()
	// Older versions left this empty directory after the first turn failed.
	if err := os.Mkdir(filepath.Join(root, macKeyName), 0700); err != nil {
		t.Fatal(err)
	}
	m := New(root)
	if _, err := m.BeginMessage(macKeyName, "retry"); err != nil {
		t.Fatal(err)
	}
	if _, err := readAuthKey(filepath.Join(root, macKeyName)); err != nil {
		t.Fatal(err)
	}
}

func TestRetryRecoveryAfterCheckpointReadFailure(t *testing.T) {
	root := t.TempDir()
	writer := New(root)
	for _, text := range []string{"first message", "second message"} {
		if _, err := writer.BeginMessage("session", text); err != nil {
			t.Fatal(err)
		}
		if err := writer.Finish("session"); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(writer.turnDir("session", "2"), manifestName)
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	reader := New(root)
	reader.ActivateView("session", []string{"1"}, 1)
	if err := reader.Activate("session", nil, 0); !errors.Is(err, fs.ErrNotRegular) {
		t.Errorf("recovery error = %v, want regular-file error", err)
	}
	if got := reader.Index("session"); !reflect.DeepEqual(got, []string{"1"}) || reader.Next("session") != 1 {
		t.Fatalf("failed activation changed index: %v, next %d", got, reader.Next("session"))
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".saved", path); err != nil {
		t.Fatal(err)
	}
	if err := reader.PrepareWrite("session", nil); err != nil {
		t.Fatal(err)
	}
	if got := reader.Index("session"); !reflect.DeepEqual(got, []string{"1", "2"}) {
		t.Fatalf("after retry: %v", got)
	}
}

func TestDeleteFailureRetainsActiveCheckpoint(t *testing.T) {
	root := filepath.Join(t.TempDir(), "checkpoints")
	m := New(root)
	turn, err := m.BeginMessage("session", "first")
	if err != nil {
		t.Fatal(err)
	}
	backup := root + ".saved"
	if err := os.Rename(root, backup); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, root); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := m.Delete("session"); err == nil {
		t.Fatal("delete succeeded with inaccessible checkpoint directory")
	}
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(backup, root); err != nil {
		t.Fatal(err)
	}
	if turns := m.Index("session"); !reflect.DeepEqual(turns, []string{turn}) || m.Next("session") != 1 {
		t.Fatalf("lost checkpoint state after failed delete: %v, next %d", turns, m.Next("session"))
	}
	if _, err := m.BeginMessage("other", "overlap"); err == nil {
		t.Fatal("failed delete released active turn")
	}
	if err := m.Finish("session"); err != nil {
		t.Fatal(err)
	}
	if err := m.Delete("session"); err != nil {
		t.Fatal(err)
	}
	if len(m.Index("session")) != 0 || m.Next("session") != 0 {
		t.Fatal("successful retry retained deleted checkpoint")
	}
}

func TestRewindPreservesOtherActiveSession(t *testing.T) {
	m := New(t.TempDir())
	if _, err := m.BeginMessage("archive", "old"); err != nil {
		t.Fatal(err)
	}
	if err := m.Finish("archive"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.BeginMessage("live", "active"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Rewind("archive", ""); err != nil {
		t.Fatal(err)
	}
	if err := m.RotateMessage("next"); err != nil {
		t.Fatalf("rewind lost active session: %v", err)
	}
	if got := m.Index("live"); !reflect.DeepEqual(got, []string{"1", "2"}) {
		t.Fatalf("active turns=%v", got)
	}
}

func BenchmarkActivateCheckpointView(b *testing.B) {
	for _, n := range []int{100, 1000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			m := New(b.TempDir())
			turns := make([]string, n)
			for i := range turns {
				turns[i] = strconv.Itoa(i + 1)
			}
			b.ReportAllocs()
			for b.Loop() {
				m.ActivateView("session", turns, 0)
			}
		})
	}
}

func TestSnapshotIndexPreservesOrderAndReservedNumbers(t *testing.T) {
	m := New(t.TempDir())
	for _, tc := range []struct {
		turns   []string
		next    int
		want    []string
		highest int
	}{
		{[]string{"1", "2", "5"}, 90, []string{"1", "2", "5"}, 90},
		{[]string{"1", "2", "2", "1", "3", "7", "6"}, 0, []string{"1", "2", "3", "7", "6"}, 7},
		{[]string{"2", "02", "old", "../bad", "old", "9", "2", "9999999999999999999999"}, -1, []string{"2", "02", "old", "9", "9999999999999999999999"}, 9},
		{[]string{"..", ""}, -1, nil, 0},
	} {
		m.ActivateView("session", tc.turns, tc.next)
		tc.turns[0] = "changed"
		got, next := m.SnapshotIndex("session")
		if !reflect.DeepEqual(got, tc.want) || next != tc.highest {
			t.Fatalf("got %v/%d, want %v/%d", got, next, tc.want, tc.highest)
		}
		if len(got) > 0 {
			got[0] = "modified"
			if !reflect.DeepEqual(m.Index("session"), tc.want) {
				t.Fatal("snapshot aliases the manager")
			}
		}
	}
}

func TestRewindReservesTurnNumberAcrossRestart(t *testing.T) {
	root := t.TempDir()
	m := New(root)
	for _, input := range []string{"first", "second"} {
		if _, err := m.BeginMessage("session", input); err != nil {
			t.Fatal(err)
		}
		if err := m.Finish("session"); err != nil {
			t.Fatal(err)
		}
	}
	res, err := m.Rewind("session", "2")
	if err != nil {
		t.Fatal(err)
	}
	if err = m.AcknowledgeRecovered("session", res.RewindID); err != nil {
		t.Fatal(err)
	}
	turns, next := m.SnapshotIndex("session")
	if !reflect.DeepEqual(turns, []string{"1"}) || next != 2 {
		t.Fatalf("after rewind %v/%d", turns, next)
	}
	restored := New(root)
	if err := restored.Activate("session", turns, next); err != nil {
		t.Fatal(err)
	}
	if id, err := restored.BeginMessage("session", "third"); err != nil || id != "3" {
		t.Fatalf("next turn %q, err %v", id, err)
	}
}

func TestJournalPublicationKeepsOtherStagingFiles(t *testing.T) {
	m := New(t.TempDir())
	dir := t.TempDir()
	prior := filepath.Join(dir, ".rewind.tmp")
	testutil.Check(t, os.WriteFile(prior, []byte("keep"), 0600))
	j := rewindJournal{ID: "rewind", Session: "active", Target: "turn", Turns: []string{"turn"}}
	for _, phase := range []string{"prepared", "staged", "committed", "acknowledged"} {
		j.Phase = phase
		testutil.Check(t, m.writeRewindJournal(dir, j))
		read, err := m.readRewindJournal(dir)
		testutil.Check(t, err)
		if read.Phase != phase || read.MAC == "" {
			t.Fatalf("published journal = %+v", read)
		}
		data, err := os.ReadFile(prior)
		if err != nil || string(data) != "keep" {
			t.Fatalf("unrelated file was reused during %s: %v", phase, err)
		}
	}
}

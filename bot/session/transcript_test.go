package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/bot/policy/ledger"
	"nekocode/bot/provider/types"
)

func TestRejectedManifestAndMessageSlotLeaveSessionIntact(t *testing.T) {
	for _, damage := range []string{"unknown field", "missing messages", "corrupt messages", "wrong message count"} {
		t.Run(damage, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			m := New(t.TempDir())
			s := m.Current()
			s.Messages = []types.Message{{Role: "user", Content: "original"}}
			s.Transcript = append([]types.Message(nil), s.Messages...)
			if err := m.Save(s); err != nil {
				t.Fatal(err)
			}
			d := filepath.Join(dir(), s.ID)
			path := filepath.Join(d, "session.json")
			manifest, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch damage {
			case "unknown field":
				manifest = append([]byte(`{"unsupported":true,`), manifest[1:]...)
				err = os.WriteFile(path, manifest, 0600)
			case "wrong message count":
				manifest = bytes.Replace(manifest, []byte(`"count": 1`), []byte(`"count": 99`), 1)
				err = os.WriteFile(path, manifest, 0600)
			case "missing messages":
				err = os.Remove(messagesPath(d, 0))
			case "corrupt messages":
				err = os.WriteFile(messagesPath(d, 0), []byte("damaged"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			history := mustReadTranscript(t, d)
			if _, err := m.Load(s.ID); err == nil {
				t.Fatal("loaded damaged session")
			}
			if err := m.Rename(s.ID, "renamed"); err == nil {
				t.Error("renamed damaged session")
			}
			// A transcript-only event leaves the active message slot unchanged.
			s.Transcript = append(s.Transcript, types.Message{Role: "user", Content: "not committed"})
			s.PromptTokens++
			if err := m.Save(s); err == nil {
				t.Error("saved damaged session")
			}
			s.Messages = append(s.Messages, types.Message{Role: "user", Content: "new context"})
			if err := m.Save(s); err == nil {
				t.Error("replaced damaged slot while saving new context")
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, manifest) || !bytes.Equal(history, mustReadTranscript(t, d)) {
				t.Fatalf("failed operation changed the manifest or transcript: %v", err)
			}
		})
	}
}

func TestSnapshotSeparatesTranscriptFromActiveContext(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	manager := New("/tmp/work")
	snapshot := manager.Current()
	snapshot.Messages = []types.Message{{Role: "user", Content: "recent"}}
	snapshot.Transcript = []types.Message{
		{Role: "user", Content: "old"},
		{Role: "assistant", Content: "answer"},
		{Role: "user", Content: "recent"},
	}
	if err := manager.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	loaded, err := manager.Load(snapshot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Messages) != 1 || loaded.Messages[0].Content != "recent" {
		t.Fatalf("active context = %+v", loaded.Messages)
	}
	if len(loaded.Transcript) != 3 || loaded.Transcript[0].Content != "old" {
		t.Fatalf("transcript = %+v", loaded.Transcript)
	}
}

func TestUnsupportedSessionIsNotListedOrResumed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	draft := New("/tmp/work").Current()
	draft.FormatVersion--
	if err := draft.saveAt(dir()); err == nil || !strings.Contains(err.Error(), "unsupported session format") {
		t.Fatalf("save unsupported draft: %v", err)
	}
	for _, data := range []string{
		`{"id":"old","messages":[]}`,
		`{"id":"old","format_version":1,"messages":[]}`,
		`{"id":"old","format_version":2,"messages":[]}`,
		`{"id":"old","format_version":3,"messages":[]}`,
		`{"id":"old","format_version":99,"messages":[]}`,
	} {
		folder := filepath.Join(dir(), "old")
		if err := os.MkdirAll(folder, 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(folder, "session.json")
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		// A previous build may already have cached this entry in the picker.
		cached, err := json.Marshal(listProjection{Version: listProjectionVersion - 1, SourceSize: info.Size(), SourceTime: info.ModTime().UnixNano(), Meta: Meta{ID: "old"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "list-meta.json"), cached, 0600); err != nil {
			t.Fatal(err)
		}
		if got := list(); len(got) != 0 {
			t.Fatalf("unsupported session in picker: %+v", got)
		}
		if _, err := load("old"); err == nil || !strings.Contains(err.Error(), "unsupported session format") {
			t.Fatalf("load unsupported session: %v", err)
		}
	}
}

func TestLoadRejectsMissingTranscriptWithWatermark(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	manager := New("/tmp/work")
	snapshot := manager.Current()
	snapshot.Messages = []types.Message{{Role: "user", Content: "recent"}}
	snapshot.Transcript = []types.Message{
		{Role: "user", Content: "old"},
		{Role: "user", Content: "recent"},
	}
	if err := manager.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir(), snapshot.ID, transcriptFileName)); err != nil {
		t.Fatal(err)
	}
	_, err := load(snapshot.ID)
	if err == nil || !strings.Contains(err.Error(), "transcript.jsonl is missing") {
		t.Fatalf("missing transcript with watermark should fail: %v", err)
	}
}

func TestBackupCurrentPreservesPreCompactionSnapshot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	manager := New("/tmp/work")
	snapshot := manager.Current()
	snapshot.Messages = []types.Message{{Role: "user", Content: "before"}}
	snapshot.Transcript = append([]types.Message(nil), snapshot.Messages...)
	if err := manager.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	backup, err := manager.BackupCurrent("compact-1")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	var header snapshotHeader
	if err := json.Unmarshal(data, &header); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"later", "latest"} {
		snapshot.Messages[0].Content = content
		if err := manager.Save(snapshot); err != nil {
			t.Fatal(err)
		}
	}
	ref := header.Messages
	liveDir := filepath.Join(dir(), snapshot.ID)
	for _, file := range []string{"session.json", filepath.Base(messagesPath(liveDir, ref.Slot))} {
		content, err := os.ReadFile(filepath.Join(filepath.Dir(backup), file))
		if err != nil {
			t.Fatal(err)
		}
		if err := writeAtomic(filepath.Join(liveDir, file), content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	restored, err := manager.Load(snapshot.ID)
	if err != nil {
		t.Fatal(err)
	}
	messages := restored.Messages
	if len(messages) != 1 || messages[0].Content != "before" || len(restored.Transcript) != 1 || restored.Transcript[0].Content != "before" {
		t.Fatalf("backup context = %+v, transcript = %+v", messages, restored.Transcript)
	}
	second, err := manager.BackupCurrent("compact-1")
	if err != nil || second == backup {
		t.Fatalf("second backup = %q, %v", second, err)
	}
}

func TestSnapshotSaveSkipsUnchangedAndReusesMessagesForMetadata(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	manager := New("/tmp/work")
	snapshot := manager.Current()
	snapshot.Messages = []types.Message{{Role: "user", Content: "context"}}
	snapshot.Transcript = append([]types.Message(nil), snapshot.Messages...)
	if err := manager.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	d := filepath.Join(dir(), snapshot.ID)
	manifestPath := filepath.Join(d, "session.json")
	manifestInfo, err := os.Stat(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	messagesInfo, err := os.Stat(messagesPath(d, 0))
	if err != nil {
		t.Fatal(err)
	}
	updatedAt := snapshot.UpdatedAt
	if err := manager.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	afterManifest, _ := os.Stat(manifestPath)
	afterMessages, _ := os.Stat(messagesPath(d, 0))
	if !os.SameFile(manifestInfo, afterManifest) || !os.SameFile(messagesInfo, afterMessages) || snapshot.UpdatedAt != updatedAt {
		t.Fatal("unchanged save replaced durable files or changed updated_at")
	}

	snapshot.PromptTokens = 123
	if err := manager.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	afterManifest, _ = os.Stat(manifestPath)
	afterMessages, _ = os.Stat(messagesPath(d, 0))
	if os.SameFile(manifestInfo, afterManifest) {
		t.Fatal("metadata-only save did not update session.json")
	}
	if !os.SameFile(messagesInfo, afterMessages) {
		t.Fatal("metadata-only save rewrote active messages")
	}
	if _, err := os.Stat(messagesPath(d, 1)); !os.IsNotExist(err) {
		t.Fatalf("metadata-only save created another messages slot: %v", err)
	}
	loaded, err := manager.Load(snapshot.ID)
	if err != nil || loaded.PromptTokens != 123 || len(loaded.Messages) != 1 || loaded.Messages[0].Content != "context" {
		t.Fatalf("metadata-only reload = %+v err=%v", loaded, err)
	}
}

func TestSnapshotMessageSlotsIgnoreUncommittedAndRejectCorruption(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	manager := New("/tmp/work")
	snapshot := manager.Current()
	snapshot.Messages = []types.Message{{Role: "user", Content: "old"}}
	if err := manager.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	snapshot.Messages = []types.Message{{Role: "user", Content: "committed"}}
	if err := manager.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	d := filepath.Join(dir(), snapshot.ID)
	orphan, err := json.Marshal([]types.Message{{Role: "user", Content: "uncommitted"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(messagesPath(d, 0), orphan, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := manager.Load(snapshot.ID)
	if err != nil || len(loaded.Messages) != 1 || loaded.Messages[0].Content != "committed" {
		t.Fatalf("uncommitted slot replaced active context: %+v err=%v", loaded, err)
	}
	if err := os.WriteFile(messagesPath(d, 1), []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Load(snapshot.ID); err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("corrupt active slot should fail despite complete inactive slot: %v", err)
	}
}

func TestLoadTranscriptToleratesTornTail(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	manager := New("/tmp/work")
	snapshot := manager.Current()
	snapshot.Messages = []types.Message{{Role: "user", Content: "one"}}
	snapshot.Transcript = append([]types.Message(nil), snapshot.Messages...)
	if err := manager.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	dir := transcriptDirFor(t, snapshot.ID)

	// Simulate a crash between append and fsync: a half-written record that
	// the session.json watermark never confirmed.
	if err := os.WriteFile(filepath.Join(dir, transcriptFileName),
		append(mustReadTranscript(t, dir), []byte(`{"seq":2,"mess`)...), 0o600); err != nil {
		t.Fatal(err)
	}
	messages, err := loadTranscript(dir, snapshot.TranscriptSeq)
	if err != nil {
		t.Fatalf("loadTranscript with torn tail: %v", err)
	}
	if len(messages) != 1 || messages[0].Content != "one" {
		t.Fatalf("messages = %+v", messages)
	}
	if got := mustReadTranscript(t, dir); strings.Count(string(got), "\n") != 1 || strings.Contains(string(got), `"seq":2`) {
		t.Fatalf("torn tail was not truncated: %q", got)
	}

	// A later append must land on its own line instead of concatenating.
	snapshot.Transcript = append(snapshot.Transcript, types.Message{Role: "assistant", Content: "two"})
	snapshot.Messages = snapshot.Transcript[len(snapshot.Transcript)-1:]
	if err := manager.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	messages, err = loadTranscript(dir, snapshot.TranscriptSeq)
	if err != nil {
		t.Fatalf("reload after repair: %v", err)
	}
	if len(messages) != 2 || messages[1].Content != "two" {
		t.Fatalf("reloaded messages = %+v", messages)
	}
}

func TestLoadTranscriptRejectsMidFileCorruption(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	lines := []string{
		`{"seq":1,"message":{"role":"user","content":"a"}}`,
		`{"seq":1,"message":{"role":"user","content":"duplicate-seq"}}`,
		`{"seq":2,"message":{"role":"user","content":"b"}}`,
	}
	if err := os.WriteFile(filepath.Join(dir, transcriptFileName), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadTranscript(dir, len(lines)); err == nil {
		t.Fatal("loadTranscript accepted a mid-file duplicate sequence")
	}
}

func TestLoadDoesNotTruncateCorruptConfirmedTail(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	manager := New("/tmp/work")
	snapshot := manager.Current()
	snapshot.Messages = []types.Message{{Role: "user", Content: "one"}}
	snapshot.Transcript = append([]types.Message(nil), snapshot.Messages...)
	if err := manager.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	d := transcriptDirFor(t, snapshot.ID)
	path := filepath.Join(d, transcriptFileName)
	corrupt := []byte(`{"seq":1,"mess`)
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := load(snapshot.ID); err == nil {
		t.Fatal("load accepted a corrupt watermark-confirmed record")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(corrupt) {
		t.Fatalf("confirmed corruption was modified: %q, %v", got, err)
	}
}

func TestLoadRejectsNegativeWatermarkBeforeTouchingTranscript(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	manager := New("/tmp/work")
	snapshot := manager.Current()
	snapshot.Messages = []types.Message{{Role: "user", Content: "one"}}
	snapshot.Transcript = append([]types.Message(nil), snapshot.Messages...)
	if err := manager.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	d := transcriptDirFor(t, snapshot.ID)
	snapshotPath := filepath.Join(d, "session.json")
	data, err := os.ReadFile(snapshotPath)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), `"transcript_seq": 1`, `"transcript_seq": -1`, 1))
	if err := os.WriteFile(snapshotPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	transcriptPath := filepath.Join(d, transcriptFileName)
	corrupt := []byte(`{"seq":1,"mess`)
	if err := os.WriteFile(transcriptPath, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := load(snapshot.ID); err == nil || !strings.Contains(err.Error(), "negative transcript watermark") {
		t.Fatalf("negative watermark error = %v", err)
	}
	if got, err := os.ReadFile(transcriptPath); err != nil || string(got) != string(corrupt) {
		t.Fatalf("negative watermark modified transcript: %q, %v", got, err)
	}
}

func TestLoadRecoversTranscriptTailFromZeroWatermark(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	manager := New("/tmp/work")
	snapshot := manager.Current()
	snapshot.Transcript = []types.Message{{Role: "user", Content: "first message"}}
	if err := manager.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	d := transcriptDirFor(t, snapshot.ID)
	snapshotPath := filepath.Join(d, "session.json")
	data, err := os.ReadFile(snapshotPath)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), `"transcript_seq": 1`, `"transcript_seq": 0`, 1))
	if err := os.WriteFile(snapshotPath, data, 0o600); err != nil {
		t.Fatal(err)
	}

	loaded, err := load(snapshot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Messages) != 1 || loaded.Messages[0].Content != "first message" {
		t.Fatalf("zero-watermark recovery lost active messages: %+v", loaded.Messages)
	}
}

func TestTranscriptSyncErrorDoesNotDuplicateOnRetry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	manager := New("/tmp/work")
	snapshot := manager.Current()
	snapshot.Messages = []types.Message{{Role: "user", Content: "one"}}
	snapshot.Transcript = append([]types.Message(nil), snapshot.Messages...)

	original := syncTranscriptDir
	syncTranscriptDir = func(string) error { return errors.New("injected directory sync failure") }
	if err := manager.Save(snapshot); err == nil {
		t.Fatal("Save succeeded despite injected sync failure")
	}
	syncTranscriptDir = original
	t.Cleanup(func() { syncTranscriptDir = original })

	if err := manager.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	data := mustReadTranscript(t, transcriptDirFor(t, snapshot.ID))
	if got := strings.Count(string(data), "\n"); got != 1 {
		t.Fatalf("retry appended duplicate transcript records: %d lines\n%s", got, data)
	}
}

// A crash can leave a fully written final record whose newline never reached
// the disk. The repair must append the newline (not truncate the record away,
// which would drop a watermark-confirmed message) so the next append lands on
// its own line.
func TestLoadTranscriptRepairsMissingFinalNewline(t *testing.T) {
	dir := t.TempDir()
	line := `{"seq":1,"message":{"role":"user","content":"one"}}`
	if err := os.WriteFile(filepath.Join(dir, transcriptFileName), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	messages, err := loadTranscript(dir, 1)
	if err != nil {
		t.Fatalf("loadTranscript without final newline: %v", err)
	}
	if len(messages) != 1 || messages[0].Content != "one" {
		t.Fatalf("messages = %+v", messages)
	}
	data, err := os.ReadFile(filepath.Join(dir, transcriptFileName))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != line+"\n" {
		t.Fatalf("newline not repaired: %q", data)
	}

	// The next append must stay on its own line.
	if _, err := appendTranscriptFrom(dir, 1, 0, []types.Message{
		{Role: "user", Content: "one"}, {Role: "assistant", Content: "two"},
	}); err != nil {
		t.Fatal(err)
	}
	messages, err = loadTranscript(dir, 2)
	if err != nil {
		t.Fatalf("reload after repair: %v", err)
	}
	if len(messages) != 2 || messages[1].Content != "two" {
		t.Fatalf("reloaded messages = %+v", messages)
	}
}

func mustReadTranscript(t *testing.T, dir string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, transcriptFileName))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func transcriptDirFor(t *testing.T, id string) string {
	t.Helper()
	d := filepath.Join(dir(), id)
	if _, err := os.Stat(d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestLargeCRLFTranscriptRoundTrip(t *testing.T) {
	dir := t.TempDir()
	want := strings.Repeat("a", 16<<20)
	messages := []types.Message{{Role: "user", Content: want}, {Role: "assistant", Content: "done"}}
	if _, err := appendTranscriptFrom(dir, 0, 0, messages); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, transcriptFileName)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	crlf := strings.ReplaceAll(string(raw), "\n", "\r\n")
	if err := os.WriteFile(path, []byte(crlf), 0600); err != nil {
		t.Fatal(err)
	}
	store := &HistoryStore{dir: dir}
	if _, err := store.Count(2, true); err != nil {
		t.Fatal(err)
	}
	page, err := store.Page(0, 2, 32<<20, 2)
	if err != nil || len(page.Messages) != 2 || page.Messages[0].Content != want {
		t.Fatalf("indexed read: %v", err)
	}
	got, err := loadTranscript(dir, 2)
	if err != nil || len(got) != 2 || got[0].Content != want {
		t.Fatalf("full read: %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != crlf {
		t.Fatal("valid transcript changed", err)
	}
}

func TestOversizedTranscriptRecordRollsBackBatch(t *testing.T) {
	dir := t.TempDir()
	messages := []types.Message{{Role: "user", Content: "saved"}}
	if _, err := appendTranscriptFrom(dir, 0, 0, messages); err != nil {
		t.Fatal(err)
	}
	before := string(mustReadTranscript(t, dir))
	messages = append(messages, types.Message{Role: "assistant", Content: "pending"}, types.Message{Role: "user", Content: strings.Repeat("x", maxTranscriptRecordBytes)})
	if count, err := appendTranscriptFrom(dir, 1, 0, messages); err == nil || count != 1 {
		t.Fatalf("oversized append: count=%d err=%v", count, err)
	}
	if string(mustReadTranscript(t, dir)) != before {
		t.Fatal("partial batch persisted")
	}
	// A damaged on-disk record may bypass the writer.
	path := filepath.Join(dir, transcriptFileName)
	if err := os.Truncate(path, int64(len(before)+maxTranscriptRecordBytes+1)); err != nil {
		t.Fatal(err)
	}
	if _, err := loadTranscript(dir, 1); err == nil {
		t.Fatal("oversized record was accepted")
	}
}

func TestSaveAdjacentTaskSequencesAboveFloatPrecision(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	manager := New(t.TempDir())
	snapshot := manager.Current()
	snapshot.Goal = &Goal{Status: "active"}
	snapshot.Ledger.ToolErrors = []ledger.ToolEvent{{Args: map[string]any{"id": json.Number("9007199254740993")}}}
	snapshot.TaskUpdateSequence = 1 << 53
	if err := manager.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	snapshot.TaskUpdateSequence++
	if err := manager.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	loaded, err := manager.Load(snapshot.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := loaded.Ledger.ToolErrors[0].Args["id"]; got != json.Number("9007199254740993") {
		t.Fatalf("reloaded tool argument = %v (%T)", got, got)
	}
	if loaded.TaskUpdateSequence != snapshot.TaskUpdateSequence {
		t.Fatalf("saved sequence = %d, want %d", loaded.TaskUpdateSequence, snapshot.TaskUpdateSequence)
	}
}

func TestLongCompactionIDCanPublishIndependentBackups(t *testing.T) {
	isolateSaveTestHome(t)
	m := New(t.TempDir())
	s := m.Current()
	s.Messages = []types.Message{{Role: "user", Content: "before compaction"}}
	s.Transcript = types.CloneMessages(s.Messages)
	if err := m.Save(s); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("猫", 80)
	first, err := m.BackupCurrent(id)
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.BackupCurrent(id)
	if err != nil || first == second {
		t.Fatalf("repeat backup = %q, %v; previous %q", second, err, first)
	}
	for _, path := range []string{first, second} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		stored, err := decodeManifest(raw, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		messages, _, err := readMessageSlot(nil, filepath.Dir(path), stored.Messages)
		if err != nil || len(messages) != 1 || messages[0].Content != "before compaction" {
			t.Fatalf("backed up messages = %+v, %v", messages, err)
		}
	}
}

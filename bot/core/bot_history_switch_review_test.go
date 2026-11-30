package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"nekocode/bot/provider/types"
	"nekocode/util/fs"
)

func TestFailedHistoryCommitSurvivesSwitchExportAndAppend(t *testing.T) {
	b := newPersistTestBot(t)
	b.ctxMgr.Add("user", "first")
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	id := b.CurrentSessionID()
	path := filepath.Join(fs.NekocodeDataDir("sessions"), id, "session.json")
	metadata, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	b.ctxMgr.Add("user", "second")
	if err := b.saveSession(); err == nil {
		t.Fatal("expected failed metadata commit")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, metadata, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.NewSession(); err != nil {
		t.Fatal(err)
	}
	b.ctxMgr.Add("user", "unrelated")
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	if err := b.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	base, tail, _ := b.ctxMgr.TranscriptTail()
	if base != 2 || len(tail) != 0 {
		t.Fatalf("recovered base=%d pending=%d", base, len(tail))
	}
	b.ctxMgr.Add("user", "third")
	export := filepath.Join(t.TempDir(), "history.json")
	base, tail, _ = b.ctxMgr.TranscriptTail()
	_, count, err := b.sess.ExportHistory(base, tail, export)
	if err != nil || count != 3 {
		t.Fatalf("export count=%d err=%v", count, err)
	}
	data, err := os.ReadFile(export)
	if err != nil {
		t.Fatal(err)
	}
	var exported []types.Message
	if err := json.Unmarshal(data, &exported); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"first", "second", "third"} {
		if exported[i].Content != want {
			t.Fatalf("export[%d]=%q want %q", i, exported[i].Content, want)
		}
	}
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	stored, err := b.sess.Load(id)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Transcript) != 3 {
		t.Fatalf("stored transcript=%d", len(stored.Transcript))
	}
}

func TestJournalTailReprojectsRoleWorkflowBeforeNextTurn(t *testing.T) {
	t.Chdir(t.TempDir())
	a := newPersistTestBot(t)
	a.EnsureSessionIdentity()
	a.ctxMgr.Add("user", "Review the outline", "user")
	if err := a.saveSession(); err != nil {
		t.Fatal(err)
	}
	id := a.CurrentSessionID()
	path := filepath.Join(fs.NekocodeDataDir("sessions"), id, "session.json")
	manifest, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	writeRoleFixture(t, filepath.Join(".nekocode", "roles", "editor", "role.yaml"), "schema_version: 2\nid: editor\ninstructions: Edit.\ntools: [builtin/read]\n")
	b, err := NewWithRole("editor")
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if err := b.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	b.ctxMgr.AddSkillWorkflow("outlining", "Use the local outline template.", "command")
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	// The journal append survived, the manifest still describes A's last turn.
	if err := os.WriteFile(path, manifest, 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	if _, mixed := a.ctxMgr.RoleState(); !mixed {
		t.Fatal("foreign journal tail was not reprojected")
	}
	for _, msg := range a.ctxMgr.Build() {
		if msg.Content == "Use the local outline template." {
			t.Fatal("foreign workflow survived recovery")
		}
	}
}

func TestRejectedRoleHistorySwitchKeepsCurrentSession(t *testing.T) {
	t.Chdir(t.TempDir())
	source := newPersistTestBot(t)
	target := source.EnsureSessionIdentity()
	source.ctxMgr.Add("user", "Review the outline", "user")
	if err := source.saveSession(); err != nil {
		t.Fatal(err)
	}
	if _, err := source.sess.LoadLazy(target); err != nil {
		t.Fatal(err)
	}
	// A valid index lets lazy loading succeed, but reading the historical
	// record for another role must still reject the corrupted transcript.
	path := filepath.Join(fs.NekocodeDataDir("sessions"), target, "transcript.jsonl")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt([]byte("x"), 0)
	if closeErr := f.Close(); err != nil || closeErr != nil {
		t.Fatalf("change transcript: %v %v", err, closeErr)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	writeRoleFixture(t, filepath.Join(".nekocode", "roles", "editor", "role.yaml"), "schema_version: 2\nid: editor\ninstructions: Edit.\ntools: [builtin/read]\n")
	editor, err := NewWithRole("editor")
	if err != nil {
		t.Fatal(err)
	}
	defer editor.Close()
	old := editor.EnsureSessionIdentity()
	editor.ctxMgr.Add("user", "Keep my draft", "user")
	if _, err := editor.sess.LoadLazy(target); err != nil {
		t.Fatalf("failure occurred before role projection: %v", err)
	}
	if err := editor.ResumeSession(target); err == nil {
		t.Fatal("opened corrupt role history")
	}
	if editor.CurrentSessionID() != old || editor.sessionOutput.id != old {
		t.Fatalf("rejected switch selected %q, output belongs to %q, want %q", editor.CurrentSessionID(), editor.sessionOutput.id, old)
	}
	if _, tail, _ := editor.ctxMgr.TranscriptTail(); len(tail) != 1 || tail[0].Content != "Keep my draft" {
		t.Fatal("rejected switch changed the previous conversation")
	}
}

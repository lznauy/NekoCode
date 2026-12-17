package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/internal/fs"
	"nekocode/internal/testutil"
	"nekocode/provider/types"
)

func TestFailedHistoryCommitSurvivesSwitchExportAndAppend(t *testing.T) {
	b := newPersistTestBot(t)
	b.sessions.ctxMgr.Add("user", "first")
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
	b.sessions.ctxMgr.Add("user", "second")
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
	b.sessions.ctxMgr.Add("user", "unrelated")
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	if err := b.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	base, tail, _ := b.sessions.ctxMgr.TranscriptTail()
	if base != 2 || len(tail) != 0 {
		t.Fatalf("recovered base=%d pending=%d", base, len(tail))
	}
	b.sessions.ctxMgr.Add("user", "third")
	export := filepath.Join(t.TempDir(), "history.json")
	_, count, err := b.sessions.store.ActiveTranscript(b.sessions.ctxMgr).Export(t.Context(), export)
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
	stored, err := b.sessions.store.Load(id)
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
	a.sessions.ctxMgr.Add("user", "Review the outline", "user")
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
	defer testutil.Cleanup(t, b.Close)
	if err := b.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	b.sessions.ctxMgr.AddSkillWorkflow("outlining", "Use the local outline template.", "command")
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
	if _, mixed := a.sessions.ctxMgr.RoleState(); !mixed {
		t.Fatal("foreign journal tail was not reprojected")
	}
	for _, msg := range a.sessions.ctxMgr.Build() {
		if msg.Content == "Use the local outline template." {
			t.Fatal("foreign workflow survived recovery")
		}
	}
}

func TestRejectedRoleHistorySwitchKeepsCurrentSession(t *testing.T) {
	t.Chdir(t.TempDir())
	source := newPersistTestBot(t)
	target := source.EnsureSessionIdentity()
	source.sessions.ctxMgr.Add("user", "Review the outline", "user")
	if err := source.saveSession(); err != nil {
		t.Fatal(err)
	}
	// A well-formed journal can be indexed but a historical assistant message
	// without an attributed role must still fail during projection.
	path := filepath.Join(fs.NekocodeDataDir("sessions"), target, "transcript.jsonl")
	record := `{"seq":1,"message":{"role":"assistant","content":"Review the outline"}}`
	if err := os.WriteFile(path, []byte(record+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	writeRoleFixture(t, filepath.Join(".nekocode", "roles", "editor", "role.yaml"), "schema_version: 2\nid: editor\ninstructions: Edit.\ntools: [builtin/read]\n")
	editor, err := NewWithRole("editor")
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, editor.Close)
	old := editor.EnsureSessionIdentity()
	editor.sessions.ctxMgr.Add("user", "Keep my draft", "user")
	if _, err := editor.sessions.store.LoadLazy(target); err != nil {
		t.Fatalf("failure occurred before role projection: %v", err)
	}
	if err := editor.ResumeSession(target); err == nil || !strings.Contains(err.Error(), "missing a complete role identity") {
		t.Fatalf("expected role projection to reject the unattributed message, got %v", err)
	}
	if editor.CurrentSessionID() != old || editor.sessions.output.id != old {
		t.Fatalf("rejected switch selected %q, output belongs to %q, want %q", editor.CurrentSessionID(), editor.sessions.output.id, old)
	}
	if _, tail, _ := editor.sessions.ctxMgr.TranscriptTail(); len(tail) != 1 || tail[0].Content != "Keep my draft" {
		t.Fatal("rejected switch changed the previous conversation")
	}
}

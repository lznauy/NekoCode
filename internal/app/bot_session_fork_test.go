package app

import (
	"bytes"
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/agent"
	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/internal/attachment"
	"nekocode/internal/command"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/session"
	"nekocode/session/checkpoint"
	"nekocode/tools/catalog"
	"nekocode/tools/workspace"
)

func TestForkCommandSwitchesAndKeepsOriginalHistory(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	manager := session.New(cwd)
	contextManager := ctxmgr.New(ctxmgr.Config{})
	contextManager.SetRole(sessionTestActor, nil)
	contextManager.Add("user", "original question", "")
	contextManager.Add("assistant", "original answer", "")
	b := &Bot{cwd: cwd, sessions: sessionState{ctxMgr: contextManager, store: manager, checkpoints: checkpoint.New(t.TempDir())}}
	testutil.Check(t, b.sessions.checkpoints.Activate(manager.CurrentID(), nil, 0))
	b.cmd = command.New(command.Deps{CtxMgr: contextManager})
	b.registerSessionCommands(b.cmd.Parser)
	original := manager.CurrentID()
	if b.cmd.Parse("/fork").Local() {
		t.Fatal("fork can run during active work")
	}
	response, cmdErr := b.cmd.Parse("/fork").Execute(t.Context())
	if cmdErr != nil || response.Action != protocol.CommandHandled || !strings.Contains(response.Output, "Forked session") {
		t.Fatalf("fork: %s %v", response.Output, cmdErr)
	}
	branch := manager.CurrentID()
	if branch == original {
		t.Fatal("did not switch")
	}
	if got := b.sessions.ctxMgr.Snapshot(); len(got.Messages) != 2 || got.Messages[0].Content != "original question" {
		t.Fatalf("context: %+v", got)
	}
	contextManager.Add("user", "try alternative", "")
	if e := b.saveSession(); e != nil {
		t.Fatal(e)
	}
	if _, e := b.resumeSession(original); e != nil {
		t.Fatal(e)
	}
	if got := b.sessions.ctxMgr.Snapshot(); len(got.Messages) != 2 {
		t.Fatal("branch messages leaked into original")
	}
	if _, e := b.resumeSession(branch); e != nil {
		t.Fatal(e)
	}
	if got := b.sessions.ctxMgr.Snapshot(); len(got.Messages) != 3 || got.Messages[2].Content != "try alternative" {
		t.Fatal("branch continuation lost")
	}
	// Forking does not change workspace contents or create inherited checkpoints.
	file := filepath.Join(cwd, "same.txt")
	if e := os.WriteFile(file, []byte("shared workspace"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := b.ForkSession(t.Context()); e != nil {
		t.Fatal(e)
	}
	if got, _ := os.ReadFile(file); string(got) != "shared workspace" {
		t.Fatal("fork changed workspace file")
	}
	if saved, e := manager.Load(branch); e != nil || len(saved.Transcript) != 3 || saved.ForkedFrom != original {
		t.Fatalf("saved branch: %+v %v", saved, e)
	}
}
func TestForkSessionRejectsEmptyWithoutChangingIdentity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := &Bot{sessions: sessionState{ctxMgr: ctxmgr.New(ctxmgr.Config{}), store: session.New(t.TempDir())}}
	id := b.sessions.store.CurrentID()
	if _, e := b.ForkSession(t.Context()); e == nil {
		t.Fatal("forked empty conversation")
	}
	if b.sessions.store.CurrentID() != id {
		t.Fatal("empty fork changed identity")
	}
}

func TestForkResetsFileStateAndDropsTemporaryRoots(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd := t.TempDir()
	m := session.New(cwd)
	cm := ctxmgr.New(ctxmgr.Config{})
	toolbox := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(cwd, nil)})
	defer testutil.Cleanup(t, toolbox.Close)
	b := &Bot{cwd: cwd, sessions: sessionState{ctxMgr: cm, store: m, checkpoints: checkpoint.New(t.TempDir())}, toolbox: toolbox}
	b.ag = agent.New(t.Context(), agent.Config{Context: cm, Tools: toolbox.Registry})
	testutil.Check(t, b.sessions.checkpoints.Activate(m.CurrentID(), nil, 0))
	b.bindSessionResources(false)
	extra := t.TempDir()
	if _, e := toolbox.Workspace().AddSessionRoot(extra, workspace.AccessReadWrite); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(cwd, "cached.txt")
	if e := os.WriteFile(path, []byte("old read"), 0600); e != nil {
		t.Fatal(e)
	}
	b.ag.ToolExecutionState().FileCache.Put(path, []string{"old read"}, sha256.Sum256([]byte("old read")))
	cm.SetRole(sessionTestActor, nil)
	cm.Add("user", "continue from this point", "")
	parent := m.CurrentID()
	fork, e := b.ForkSession(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	if _, _, allowed, e := toolbox.Workspace().CheckRead(filepath.Join(extra, "file.txt")); e != nil || allowed {
		t.Fatalf("inherited temporary root: %v %v", allowed, e)
	}
	if _, ok := b.ag.ToolExecutionState().FileCache.Lines(path, sha256.Sum256([]byte("old read"))); ok {
		t.Fatal("inherited parent read authority")
	}
	parentImages, _ := attachment.ImageDir(parent)
	branchImages, _ := attachment.ImageDir(fork.ID)
	if _, _, allowed, e := toolbox.Workspace().CheckRead(filepath.Join(parentImages, "old.png")); e != nil || allowed {
		t.Fatalf("parent image authority remains: %v %v", allowed, e)
	}
	if _, _, allowed, e := toolbox.Workspace().CheckRead(filepath.Join(branchImages, "new.png")); e != nil || !allowed {
		t.Fatalf("branch image authority missing: %v %v", allowed, e)
	}
	if _, _, allowed, e := toolbox.Workspace().CheckWrite(filepath.Join(branchImages, "new.png")); e != nil || allowed {
		t.Fatalf("branch attachments writable: %v %v", allowed, e)
	}
}

func TestExportAndForkPreserveSourceRole(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	seedPersistConfig(t)
	oldExport := session.DefaultExportPath
	session.DefaultExportPath = filepath.Join(t.TempDir(), "export.json")
	t.Cleanup(func() { session.DefaultExportPath = oldExport })
	open := func(name string) *Bot {
		t.Helper()
		writeRoleFixture(t, filepath.Join(".nekocode", "roles", name, "role.yaml"), "schema_version: 2\nid: "+name+"\ninstructions: Help with planning.\ntools: [builtin/read]\n")
		b, err := NewWithRole(name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { testutil.Cleanup(t, b.Close) })
		return b
	}
	planner, reader := open("planner"), open("reader")
	planner.sessions.ctxMgr.Add("user", "Review the outline", "user")
	planner.sessions.ctxMgr.Add("assistant", "Add an introduction")
	if err := planner.saveSession(); err != nil {
		t.Fatal(err)
	}
	id := planner.CurrentSessionID()
	manifest := filepath.Join(os.Getenv("HOME"), ".nekocode", "sessions", id, "session.json")
	before, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"/export", "/fork"} {
		res, err := reader.ExecuteCommand(t.Context(), cmd, &subagentDemoHost{})
		if err != nil || strings.HasPrefix(res.Output, "Failed") {
			t.Fatalf("%s: %v %v", cmd, res, err)
		}
		after, err := os.ReadFile(manifest)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("%s changed the parent manifest: %v", cmd, err)
		}
	}
	fork, err := reader.sessions.store.Load(reader.CurrentSessionID())
	if err != nil {
		t.Fatal(err)
	}
	if fork.ID == id || fork.ContextRole.ID != reader.historyRole().ID || len(fork.Transcript) != 2 {
		t.Fatalf("fork role %v, transcript length %d", fork.ContextRole, len(fork.Transcript))
	}
}

package standard

import (
	"errors"
	"os"
	"strings"
	"testing"

	"nekocode/agent/mode"
	"nekocode/internal/testutil"
	"nekocode/provider/types"
	controlruntime "nekocode/runtime"
	"nekocode/session"
)

func TestSessionRunPreservesDraftAndReusesCommandContext(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	rt, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, rt.Close)
	if err := rt.SetInteractionMode(mode.Plan); err != nil {
		t.Fatal(err)
	}
	main := rt.CurrentSessionID()
	session := ""
	for i := 0; i < 3; i++ {
		id, selected, err := rt.StartRunInSession(t.Context(), session, controlruntime.Input{Text: "/help"})
		if err != nil {
			t.Fatal(err)
		}
		if session != "" && session != selected {
			t.Fatal("context session changed")
		}
		session = selected
		if err := rt.WaitRun(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		if rt.CurrentSessionID() != main || rt.InteractionMode().Selected != mode.Plan {
			t.Fatalf("foreground draft changed: id=%s want=%s mode=%s", rt.CurrentSessionID(), main, rt.InteractionMode().Selected)
		}
	}
	if err := rt.DeleteInactiveSession(session); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteInactiveSessionByCaseAliasPreservesActiveSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	m := session.New(cwd)
	s := m.Current()
	s.ID = "MixedCaseSession"
	s.ContextRole = types.RoleIdentity{ID: "builtin/default", Revision: "fixture"}
	s.Messages = []types.Message{{Role: "user", Source: "user", Actor: types.MessageActor{RoleIdentity: s.ContextRole}, Content: "first turn"}}
	if err := m.Save(s); err != nil {
		t.Fatal(err)
	}
	rt, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, rt.Close)
	if err := rt.ResumeSession(s.ID); err != nil {
		t.Fatal(err)
	}
	err = rt.DeleteInactiveSession(strings.ToLower(s.ID))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if rt.CurrentSessionID() != s.ID {
		t.Fatal("alias deletion cleared active session")
	}
	if _, err := m.Load(s.ID); err != nil {
		t.Fatalf("alias deletion removed active session: %v", err)
	}
}

func TestDraftModeChangePreservesRecordedRunsAcrossRestart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	rt, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, rt.Close)
	var runs []controlruntime.RunID
	for _, command := range []string{"/help", "/mode plan"} {
		id, err := rt.StartRun(t.Context(), controlruntime.Input{Text: command})
		if err != nil {
			t.Fatal(err)
		}
		if err := rt.WaitRun(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		runs = append(runs, id)
	}
	if rt.InteractionMode().Selected != mode.Plan {
		t.Fatal("mode selection failed")
	}
	testutil.Cleanup(t, rt.Close)
	reopened, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, reopened.Close)
	for _, id := range runs {
		run, found := reopened.LookupRun(id)
		if !found || run.Status != controlruntime.RunDone {
			t.Errorf("recorded command %s disappeared or failed: found=%v status=%s", id, found, run.Status)
		}
	}
}

func TestRejectedScopedSelectionKeepsForegroundAfterExternalDeletion(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	otherWindow := session.New(cwd)
	saved := otherWindow.Current()
	saved.ContextRole = types.RoleIdentity{ID: "builtin/default", Revision: "fixture"}
	msg := types.Message{Role: "user", Source: "user", Actor: types.MessageActor{RoleIdentity: saved.ContextRole}, Content: "foreground note"}
	saved.Messages, saved.Transcript = []types.Message{msg}, []types.Message{msg}
	if err := otherWindow.Save(saved); err != nil {
		t.Fatal(err)
	}
	rt, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, rt.Close)
	if err := rt.ResumeSession(saved.ID); err != nil {
		t.Fatal(err)
	}
	if err := otherWindow.Delete(saved.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := rt.StartRunInSession(t.Context(), "missing-remote-session", controlruntime.Input{Text: "/help"}); err == nil {
		t.Fatal("missing remote session accepted")
	}
	if rt.CurrentSessionID() != saved.ID {
		t.Fatalf("rejected A2A request replaced the open foreground session %s with %s", saved.ID, rt.CurrentSessionID())
	}
}

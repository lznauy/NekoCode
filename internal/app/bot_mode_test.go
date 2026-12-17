package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"nekocode/agent/mode"
	"nekocode/internal/fs"
	"nekocode/protocol"
)

func TestInteractionModePersistenceIsolationAndUnknownRecovery(t *testing.T) {
	b := newPersistTestBot(t)
	b.sessions.ctxMgr.Add("user", "saved conversation")
	if err := b.SetInteractionMode(mode.Plan); err != nil {
		t.Fatal(err)
	}
	id := b.CurrentSessionID()
	saved, err := b.sessions.store.Load(id)
	if err != nil || saved.InteractionMode != "plan" {
		t.Fatalf("saved mode: %+v %v", saved, err)
	}
	if _, err := b.NewSession(); err != nil {
		t.Fatal(err)
	}
	if b.InteractionMode() != mode.Standard {
		t.Fatal("new session inherited plan")
	}
	if err := b.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	if b.InteractionMode() != mode.Plan {
		t.Fatal("resume lost plan selection")
	}
	saved.InteractionMode = "future-mode"
	if err := b.sessions.store.Save(saved); err != nil {
		t.Fatal(err)
	}
	if err := b.ResumeSession(id); err != nil {
		t.Fatal(err)
	}
	if b.InteractionMode() != "future-mode" {
		t.Fatal("unknown mode silently downgraded")
	}
	if _, err := b.ResolveInteractionMode("execute"); err == nil {
		t.Fatal("unknown mode executable")
	}
	result, err := b.ExecuteCommand(context.Background(), "/mode standard", &subagentDemoHost{})
	if err != nil || result.Action != protocol.CommandHandled || b.InteractionMode() != mode.Standard {
		t.Fatalf("cannot recover unknown mode: %+v %v", result, err)
	}
}

func TestInteractionModeOneShotAndBusyBoundary(t *testing.T) {
	b := newPersistTestBot(t)
	snapshot, err := b.ResolveInteractionMode("/plan inspect")
	if err != nil || snapshot.ID != mode.Plan || b.InteractionMode() != mode.Standard {
		t.Fatalf("one-shot changed selection: %+v %v", snapshot, err)
	}
	if err := b.operations.acquire(t.Context(), foregroundOperation); err != nil {
		t.Fatal(err)
	}
	err = b.SetInteractionMode(mode.Plan)
	b.operations.release()
	if err == nil || b.InteractionMode() != mode.Standard {
		t.Fatal("mode switch raced a running operation")
	}
	if err := b.SetInteractionMode(mode.Plan); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := b.Run(ctx, "inspect", nil, &subagentDemoHost{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled run: %v", err)
	}
	if b.InteractionMode() != mode.Plan {
		t.Fatal("run cleanup cleared session selection")
	}
	if b.getAgent().Executor().AccessObservation().PlanMode {
		t.Fatal("run policy leaked after cleanup")
	}
}

func TestRejectedRoleRestoresOneShotMode(t *testing.T) {
	b := newPersistTestBot(t)
	ctx := protocol.WithTaskRole(t.Context(), protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "stale"}})
	if _, err := b.Run(ctx, "/plan inspect", nil, &subagentDemoHost{}); !errors.Is(err, protocol.ErrTaskRoleChanged) {
		t.Fatalf("unexpected error: %v", err)
	}
	if b.InteractionMode() != mode.Standard || b.getAgent().Executor().AccessObservation().PlanMode {
		t.Fatal("a rejected request left the executor in plan mode")
	}
	if b.operations.currentHost() != nil {
		t.Fatal("a rejected request retained the callback host")
	}
}

func TestInteractionModeKeepsEmptyDraftIdentity(t *testing.T) {
	for _, command := range []bool{false, true} {
		t.Run(fmt.Sprintf("command=%v", command), func(t *testing.T) {
			b := newPersistTestBot(t)
			id := b.CurrentSessionID()
			if command {
				if _, err := b.ExecuteCommand(t.Context(), "/mode plan", &subagentDemoHost{}); err != nil {
					t.Fatal(err)
				}
			} else if err := b.SetInteractionMode(mode.Plan); err != nil {
				t.Fatal(err)
			}
			if b.CurrentSessionID() != id {
				t.Fatalf("selecting Plan discarded draft identity: got %q, want %q", b.CurrentSessionID(), id)
			}
			// Another empty control-plane save must preserve the preference too.
			if _, err := b.ExecuteCommand(t.Context(), "/help", &subagentDemoHost{}); err != nil {
				t.Fatal(err)
			}
			if b.CurrentSessionID() != id || b.InteractionMode() != mode.Plan {
				t.Fatal("control command discarded Plan draft")
			}
			if len(b.ListSessions()) != 0 {
				t.Fatal("empty draft appeared in saved conversations")
			}
		})
	}
}

func TestSessionSwitchSaveFailureKeepsTargetMode(t *testing.T) {
	b := newPersistTestBot(t)
	b.sessions.ctxMgr.Add("user", "Plan session")
	if err := b.SetInteractionMode(mode.Plan); err != nil {
		t.Fatal(err)
	}
	target := b.CurrentSessionID()
	if _, err := b.NewSession(); err != nil {
		t.Fatal(err)
	}
	b.sessions.ctxMgr.Add("user", "Standard session")
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(fs.NekocodeDataDir("sessions"), target)
	manifest := filepath.Join(directory, "session.json")
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	// Inject a disk failure after the same switch used by /sessions, before
	// ExecuteCommand's trailing persistence. This does not depend on OS uid.
	b.cmd.RegisterInfo("test-resume", "", func(ctx context.Context, _ string) string {
		if err := b.ResumeSession(target); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(manifest); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(manifest, 0700); err != nil {
			t.Fatal(err)
		}
		return ""
	})
	defer func() { _ = os.Remove(manifest); _ = os.WriteFile(manifest, data, 0600) }()
	if _, err := b.ExecuteCommand(t.Context(), "/test-resume", &subagentDemoHost{}); err == nil {
		t.Fatal("expected trailing save failure")
	}

	if b.CurrentSessionID() != target {
		t.Fatal("fixture did not switch to target before save failure")
	}
	if b.InteractionMode() != mode.Plan {
		t.Fatalf("target mode rolled back to source mode %q", b.InteractionMode())
	}
}

func TestModeSaveFailureRollsBackWithinSameSession(t *testing.T) {
	for _, command := range []bool{false, true} {
		t.Run(fmt.Sprintf("command=%v", command), func(t *testing.T) {
			b := newPersistTestBot(t)
			b.sessions.ctxMgr.Add("user", "Plan session")
			if err := b.SetInteractionMode(mode.Plan); err != nil {
				t.Fatal(err)
			}
			id := b.CurrentSessionID()
			manifest := filepath.Join(fs.NekocodeDataDir("sessions"), id, "session.json")
			data, err := os.ReadFile(manifest)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(manifest); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(manifest, 0700); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.Remove(manifest); _ = os.WriteFile(manifest, data, 0600) }()
			if command {
				_, err = b.ExecuteCommand(t.Context(), "/mode standard", &subagentDemoHost{})
			} else {
				err = b.SetInteractionMode(mode.Standard)
			}
			if err == nil {
				t.Fatal("expected persistence failure")
			}
			if b.CurrentSessionID() != id || b.InteractionMode() != mode.Plan {
				t.Fatal("failed mutation relaxed Plan or changed session")
			}
		})
	}
}

func TestInteractionStrategiesFailClosed(t *testing.T) {
	for _, d := range mode.Definitions() {
		if err := validateStrategy(d.Strategy); err != nil {
			t.Fatalf("unbound mode %s: %v", d.ID, err)
		}
	}
	if err := validateStrategy("future"); err == nil {
		t.Fatal("unknown strategy fell through to direct execution")
	}
}

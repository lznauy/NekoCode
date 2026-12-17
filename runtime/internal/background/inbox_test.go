package background

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"nekocode/agent/mode"
	"nekocode/internal/filelock"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	backgroundstate "nekocode/runtime/internal/background/state"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/runcontrol"
	"nekocode/runtime/internal/sessionlease"
	"nekocode/runtime/internal/testsupport"
)

func TestInboxWriteFailureReleasesConsistentStateToOtherWindow(t *testing.T) {
	const sessionID, id = "session", "queued_note"
	for _, operation := range []string{"discard", "stop"} {
		t.Run(operation, func(t *testing.T) {
			services := testsupport.Services(t.TempDir())
			services.Modes.Current = func() mode.ID { return mode.Plan }
			path := services.Sessions.BackgroundStatePath(sessionID)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			saved, err := json.Marshal(backgroundstate.Snapshot{Version: 2, Demands: []backgroundstate.Demand{{ID: id, SessionID: sessionID, Input: core.Input{Text: "pending request"}, Status: "pending"}}})
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(path, saved, 0600); err != nil {
				t.Fatal(err)
			}
			runner := api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
				t.Error("unstarted request was replayed")
				return "", nil
			})
			other := newTestRuntime(runner, services)
			defer testutil.Cleanup(t, other.Close)
			var fail atomic.Bool
			var attempts atomic.Int32
			retried := make(chan struct{})
			services.Sessions.BackgroundStatePath = func(string) string {
				if fail.Load() {
					if attempts.Add(1) == 2 {
						close(retried)
					}
					return filepath.Join(path, "unwritable")
				}
				return path
			}
			first := newTestRuntime(runner, services)
			defer testutil.Cleanup(t, first.Close)
			// Inject the write failure only after acquisition and recovery.
			release, err := first.background.Acquire(sessionID)
			if err != nil {
				t.Fatal(err)
			}
			fail.Store(true)
			wantStatus := "pending"
			if operation == "discard" {
				err = first.DiscardBackgroundDemand(t.Context(), sessionID, id)
			} else {
				wantStatus = "cancelled"
				err = first.StopBackgroundTasks(t.Context(), sessionID)
			}
			release()
			if err == nil {
				t.Fatal("expected a storage error")
			}
			if operation == "stop" {
				// The stop already took effect locally. Keep its lease until the
				// scheduler can persist that decision without replaying the turn.
				testsupport.Await(t, retried)
				if err := other.DiscardBackgroundDemand(t.Context(), sessionID, id); !errors.Is(err, filelock.ErrSessionActive) {
					t.Fatalf("concurrent window acquired an uncommitted stop: %v", err)
				}
				fail.Store(false)
			}
			// A rolled-back discard can hand off even while its storage fails.
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			for {
				release, err = other.background.Acquire(sessionID)
				if err == nil {
					break
				}
				if !errors.Is(err, filelock.ErrSessionActive) {
					t.Fatal(err)
				}
				select {
				case <-ctx.Done():
					t.Fatal("idle scheduler retained its lease", err)
				case <-time.After(10 * time.Millisecond):
				}
			}
			defer release()
			demands, err := other.BackgroundDemands(sessionID)
			if err != nil || len(demands) != 1 || demands[0].ID != id || demands[0].Status != wantStatus {
				t.Fatalf("handoff after %s: %+v, %v", operation, demands, err)
			}
			if operation == "discard" {
				if err := other.DiscardBackgroundDemand(ctx, sessionID, id); err != nil {
					t.Fatalf("other window could not discard the pending request: %v", err)
				}
			}
		})
	}
}

func TestBackgroundInboxPersistsAcceptanceAndRequiresExplicitRecovery(t *testing.T) {
	const demand = "/tmp inspect this directory"
	root := t.TempDir()
	owner := protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "editor", Revision: "manual"}}
	services := testsupport.Services(root)
	services.Sessions.TaskRoleScope = func() protocol.TaskRoleScope { return owner }
	started := make(chan struct{})
	rt := newTestRuntime(api.RunnerFunc(func(ctx context.Context, _ string, _ api.RunHost) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}), services)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := rt.StartRun(ctx, core.Input{Text: "hold coordinator"}); err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, started)
	id, err := rt.StartRun(ctx, core.Input{Text: demand, Source: core.SourceRef{Kind: "gui_queue"}})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "session", "background.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved backgroundstate.Snapshot
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved.Demands) != 1 || saved.Demands[0].ID != id || saved.Demands[0].Status != "queued" || saved.Demands[0].Owner != owner.Role {
		t.Fatalf("receipt not durable: %+v", saved)
	}
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	ran := make(chan struct{}, 1)
	var foreign atomic.Bool
	foreign.Store(true)
	services.Sessions.TaskRoleScope = func() protocol.TaskRoleScope {
		if foreign.Load() {
			return protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "editor", Revision: "full"}}
		}
		return owner
	}
	recovered := newTestRuntime(api.RunnerFunc(func(_ context.Context, input string, _ api.RunHost) (string, error) {
		if input != demand {
			t.Errorf("wrong demand: %q", input)
		}
		ran <- struct{}{}
		return "done", nil
	}), services)
	defer testutil.Cleanup(t, recovered.Close)
	inbox, err := recovered.BackgroundDemands("session")
	if err != nil {
		t.Fatal(err)
	}
	if len(inbox) != 1 || inbox[0].Status != "pending" {
		t.Fatalf("not recovered as pending: %+v", inbox)
	}
	select {
	case <-ran:
		t.Fatal("replayed without explicit resume")
	default:
	}
	if err := recovered.ResumeBackgroundDemand(ctx, "other", id); err == nil {
		t.Fatal("cross-session resume accepted")
	}
	if err := recovered.ResumeBackgroundDemand(ctx, "session", id); !errors.Is(err, protocol.ErrTaskRoleChanged) {
		t.Fatalf("recovered under a different role: %v", err)
	}
	foreign.Store(false)
	if err := recovered.ResumeBackgroundDemand(ctx, "session", id); err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, ran)
	if err := recovered.WaitRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	inbox, err = recovered.BackgroundDemands("session")
	if err != nil || inbox[0].Status != "done" {
		t.Fatalf("receipt not settled: %+v %v", inbox, err)
	}
	if err := recovered.ResumeBackgroundDemand(ctx, "session", id); err == nil {
		t.Fatal("completed demand replayed")
	}
}

func TestBackgroundInboxNeverReplaysClaimedTurn(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "session")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(backgroundstate.Snapshot{Version: 2, Demands: []backgroundstate.Demand{{ID: "queued_claimed", SessionID: "session", Input: core.Input{Text: "may have modified files"}, Status: "claimed"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "background.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
		t.Error("claimed turn replayed")
		return "", nil
	}), testsupport.Services(root))
	defer testutil.Cleanup(t, rt.Close)
	inbox, err := rt.BackgroundDemands("session")
	if err != nil {
		t.Fatal(err)
	}
	if inbox[0].Status != "interrupted" {
		t.Fatalf("unsafe recovery: %+v", inbox)
	}
	if err := rt.ResumeBackgroundDemand(t.Context(), "session", inbox[0].ID); err == nil {
		t.Fatal("claimed turn resumed")
	}
	if err := rt.DiscardBackgroundDemand(t.Context(), "other", inbox[0].ID); err == nil {
		t.Fatal("cross-session discard")
	}
	if err := rt.DiscardBackgroundDemand(t.Context(), "session", inbox[0].ID); err != nil {
		t.Fatal(err)
	}
	inbox, err = rt.BackgroundDemands("session")
	if err != nil || inbox[0].Status != "cancelled" {
		t.Fatalf("discard not persisted: %+v %v", inbox, err)
	}
}

func TestBackgroundInboxAdmissionFailureDoesNotCreateGhostReceipt(t *testing.T) {
	root := t.TempDir()
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
		t.Error("failed acceptance executed")
		return "", nil
	}), testsupport.Services(root))
	defer testutil.Cleanup(t, rt.Close)
	b := rt.background
	if err := b.load("session"); err != nil {
		t.Fatal(err)
	}
	path := rt.background.host.Storage.StatePath("session")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.background.QueueInput(t.Context(), core.Input{Text: "must not acknowledge"}); err == nil {
		t.Fatal("storage failure ignored")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.inputs) != 0 || len(b.demands) != 0 || len(b.demandOrder) != 0 {
		t.Fatal("failed admission left a ghost")
	}
}

func TestDefaultRoleCannotAdoptUnownedDemand(t *testing.T) {
	services := testsupport.Services(t.TempDir())
	path := services.Sessions.BackgroundStatePath("session")
	state := backgroundstate.Snapshot{Demands: []backgroundstate.Demand{{ID: "queued_unowned", SessionID: "session", Input: core.Input{Text: "saved request"}, Status: "pending"}}}
	if err := state.Save(path); err != nil {
		t.Fatal(err)
	}
	rt := newTestRuntime(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
		t.Error("unexpected execution")
		return "", nil
	}), services)
	defer testutil.Cleanup(t, rt.Close)
	err := rt.background.ResumeDemand(t.Context(), "session", "queued_unowned", protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "builtin/default"}})
	if !errors.Is(err, protocol.ErrTaskRoleChanged) {
		t.Fatalf("resumed unowned receipt: %v", err)
	}
}

func TestCancelledRequestWaitingForBackgroundMutation(t *testing.T) {
	const session = "session"
	const demandID core.RunID = "queued_note"
	for _, operation := range []string{"resume", "discard", "retry", "append"} {
		t.Run(operation, func(t *testing.T) {
			owner := &sessionlease.Lease{}
			demand := &backgroundstate.Demand{ID: demandID, SessionID: session, Status: "pending", Input: core.Input{Text: "request"}}
			entry := &backgroundEntry{Task: backgroundstate.Task{ID: "task", SessionID: session, Status: "queued", ResultVersion: 1}}
			if operation == "retry" {
				entry.Status, entry.Delivery = "completed", "failed"
			}
			b := &Service{
				ctx:     t.Context(),
				owners:  map[string]*sessionlease.Lease{session: owner},
				demands: map[core.RunID]*backgroundstate.Demand{demandID: demand},
				entries: map[string]*backgroundEntry{entry.ID: entry},
			}
			b.host.EnsureOpen = func() error { return nil }
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			b.mutationMu.Lock()
			done := make(chan error, 1)
			go func() {
				switch operation {
				case "resume":
					done <- b.ResumeDemand(ctx, session, demandID, protocol.TaskRoleScope{})
				case "discard":
					done <- b.DiscardBackgroundDemand(ctx, session, demandID)
				case "retry":
					done <- b.RetryBackgroundNotification(ctx, session, entry.ID)
				case "append":
					done <- b.AppendBackgroundTask(ctx, session, entry.ID, "update")
				}
			}()
			deadline := time.Now().Add(5 * time.Second)
			for {
				b.mu.Lock()
				pinned := owner.InUse()
				b.mu.Unlock()
				if pinned {
					break
				}
				if time.Now().After(deadline) {
					cancel()
					b.mutationMu.Unlock()
					t.Logf("worker returned after timeout: %v", <-done)
					t.Fatal("request did not acquire session")
				}
				time.Sleep(time.Millisecond)
			}
			cancel()
			b.mutationMu.Unlock()
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Errorf("request returned %v", err)
			}
			if demand.Status != "pending" || len(b.inputs) != 0 || len(entry.PendingUpdates) != 0 || (operation == "retry" && entry.Delivery != "failed") {
				t.Errorf("cancelled request modified state: demand=%s pending=%d updates=%v delivery=%s", demand.Status, len(b.inputs), entry.PendingUpdates, entry.Delivery)
			}
		})
	}
}

func TestOwnerPinDuringHandoffKeepsInputLocal(t *testing.T) {
	host := storageHost(t.TempDir())
	host.Gate = runcontrol.NewGate()
	host.Session = func() string { return "session" }
	host.Role = func() protocol.TaskRoleScope { return protocol.TaskRoleScope{} }
	host.SuperAgent = func() bool { return false }
	host.IsSlashCommand = func(string) bool { return false }
	// Drive owner release explicitly, without a concurrent scheduler.
	b := &Service{host: host, ctx: t.Context(), wake: make(chan struct{}, 1)}
	id, err := b.QueueInput(t.Context(), core.Input{Text: "queued"})
	if err != nil {
		t.Fatal(err)
	}
	in := b.inputs.find(id)
	defer in.finish()
	defer func() {
		for _, owner := range b.owners {
			owner.Close()
		}
	}()
	// The activity guard is opened with the state lock released. A reader
	// joining at this point prevents the session from changing owners.
	var unpin func()
	b.host.Storage.StatePath = func(session string) string {
		unpin, err = b.Acquire(session)
		return host.Storage.StatePath(session)
	}
	if _, releaseErr := b.coordinate(); releaseErr != nil || err != nil || unpin == nil {
		t.Fatalf("pin during release: %v, %v", releaseErr, err)
	}
	b.host.Storage = host.Storage
	unpin()
	if in.handedOff || b.nextDemandLocked("session", host.Role()) != in || b.owners["session"] == nil {
		t.Fatal("owner retained a queued demand but made it unavailable for admission")
	}
	if _, err := b.coordinate(); err != nil {
		t.Fatal(err)
	}
	if !in.handedOff || b.owners["session"] != nil || b.DemandDone(id) != in.done {
		t.Fatal("handoff did not keep the original waiter after the reader left")
	}
	foreign := backgroundstate.Demand{ID: id, SessionID: "other"}
	if err := b.checkConflictsLocked("other", backgroundstate.Snapshot{Demands: []backgroundstate.Demand{foreign}}); err == nil {
		t.Fatal("another session reused an outstanding waiter ID")
	}
}

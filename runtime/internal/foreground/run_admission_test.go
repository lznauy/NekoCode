package foreground

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"nekocode/internal/testutil"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

func TestRunAdmissionWaitHonorsDeadline(t *testing.T) {
	rt := New(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
		t.Error("cancelled input executed")
		return "", nil
	}), api.ServiceGroups{})
	t.Cleanup(func() { testutil.Cleanup(t, rt.Close) })
	rt.mutationMu.Lock()
	defer rt.mutationMu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := rt.StartRun(WithDetachedRun(ctx), core.Input{Text: "task"}); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("admission blocked after deadline")
	}
	if runs := rt.Runs(100); len(runs) != 0 {
		t.Fatalf("cancelled admission created runs: %v", runs)
	}
}

func TestAddressedSteeringWaitsForAdmissionGate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		var delivered []string
		rt := New(api.RunnerFunc(func(ctx context.Context, _ string, _ api.RunHost) (string, error) {
			close(started)
			<-ctx.Done()
			return "", ctx.Err()
		}), api.ServiceGroups{Commands: api.CommandsServices{
			Steer: func(_ context.Context, text string) error { delivered = append(delivered, text); return nil },
		}})
		defer testutil.Cleanup(t, rt.Close)
		id, err := rt.StartRun(t.Context(), core.Input{Text: "work"})
		if err != nil {
			t.Fatal(err)
		}
		<-started
		// A background scheduler pass may hold the gate after RunStarted.
		rt.mutationMu.Lock()
		done := make(chan error, 1)
		go func() { done <- rt.SteerRun(t.Context(), id, core.Input{Text: "follow up"}) }()
		synctest.Wait()
		waiting, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		waitErr := rt.SteerRun(waiting, id, core.Input{Text: "expired"})
		rt.mutationMu.Unlock()
		if !errors.Is(waitErr, context.DeadlineExceeded) {
			t.Fatalf("steering deadline = %v", waitErr)
		}
		if err := <-done; err != nil || len(delivered) != 1 || delivered[0] != "follow up" {
			t.Fatalf("delivered = %v, err = %v", delivered, err)
		}
	})
}

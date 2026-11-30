package foreground

import (
	"context"
	"errors"
	"testing"
	"time"

	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

func TestRunAdmissionWaitHonorsDeadline(t *testing.T) {
	rt := New(api.RunnerFunc(func(context.Context, string, api.RunHost) (string, error) {
		t.Error("cancelled input executed")
		return "", nil
	}), api.ServiceGroups{})
	t.Cleanup(func() { rt.Close() })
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

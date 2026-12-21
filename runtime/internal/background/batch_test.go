package background

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	backgroundresult "nekocode/runtime/internal/background/result"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/testsupport"
)

func decodeBatchNotice(t *testing.T, input string) backgroundresult.Notice {
	t.Helper()
	start := strings.Index(input, "\n{")
	if start < 0 {
		t.Fatal("missing review data")
	}
	var review backgroundresult.Notice
	if err := json.Unmarshal([]byte(input[start+1:]), &review); err != nil {
		t.Fatal(err)
	}
	return review
}

func TestCleanBatchUsesOneCoordinatorReviewAndUserInputStillRuns(t *testing.T) {
	notices, user := make(chan string, 4), make(chan struct{}, 1)
	rt := newTestRuntime(api.RunnerFunc(func(ctx context.Context, input string, _ api.RunHost) (string, error) {
		if protocol.CoordinationFromContext(ctx).Notification {
			notices <- input
		} else {
			user <- struct{}{}
		}
		return "reviewed", nil
	}), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	a, b := make(chan struct{}), make(chan struct{})
	for _, spec := range []struct {
		id      string
		release chan struct{}
	}{{"a", a}, {"b", b}} {
		_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: spec.id, SessionID: "session", GroupID: "batch", ReviewPolicy: "batch", ReadOnly: true, Run: func(ctx context.Context, host protocol.BackgroundHost) (protocol.BackgroundResult, error) {
			select {
			case <-spec.release:
			case <-ctx.Done():
				return protocol.BackgroundResult{Text: ""}, ctx.Err()
			}
			review := cleanReviewFixture()
			return protocol.BackgroundResult{Review: &review}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
	}
	close(a)
	waitBackgroundStatus(t, rt, "a", "completed")
	rt.background.mu.Lock()
	ids, _ := rt.background.reviewIDsLocked("session", protocol.TaskRoleScope{})
	rt.background.mu.Unlock()
	if len(ids) != 0 {
		t.Fatal("clean batch completed prematurely")
	}
	run, err := rt.StartRun(t.Context(), core.Input{Text: "new user demand"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitRun(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, user)
	close(b)
	select {
	case text := <-notices:
		review := decodeBatchNotice(t, text)
		if len(review.Results) != 2 || review.PendingTasks != 0 || review.PendingReviews != 0 {
			t.Fatalf("batch was split or incomplete: %+v", review)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("settled batch did not wake coordinator")
	}
	waitBackgroundStatus(t, rt, "b", "completed")
	// A completed coordinator marks both exact entries consumed before yielding.
	deadline := time.Now().Add(5 * time.Second)
	consumed := false
	for time.Now().Before(deadline) {
		tasks, _ := rt.BackgroundTasks("session")
		if tasks[0].DeliverySettled() && tasks[1].DeliverySettled() {
			consumed = true
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !consumed {
		t.Fatal("batch deliveries were not consumed")
	}
	select {
	case text := <-notices:
		t.Fatalf("redundant coordinator review: %s", text)
	default:
	}
}

func TestBatchFailureFlushesBeforeSlowPeerCompletes(t *testing.T) {
	notices := make(chan string, 4)
	rt := newTestRuntime(api.RunnerFunc(func(_ context.Context, input string, _ api.RunHost) (string, error) {
		notices <- input
		return "reviewed", nil
	}), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "slow", SessionID: "session", GroupID: "batch", ReviewPolicy: "batch", ReadOnly: true, Run: func(ctx context.Context, _ protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		<-ctx.Done()
		return protocol.BackgroundResult{Text: ""}, ctx.Err()
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = rt.background.Submit(t.Context(), protocol.BackgroundWork{ID: "failed", SessionID: "session", GroupID: "batch", ReviewPolicy: "batch", ReadOnly: true, Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		return protocol.BackgroundResult{Text: "failure evidence"}, errors.New("regression failed")
	}})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case text := <-notices:
		review := decodeBatchNotice(t, text)
		if len(review.Results) != 1 || review.Results[0].Status != "failed" || review.PendingTasks != 1 {
			t.Fatalf("failure delayed or lost: %+v", review)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("failure waited for slow peer")
	}
}

func TestBatchReviewDoesNotBlockDependencyDispatch(t *testing.T) {
	notices, started := make(chan string, 4), make(chan struct{})
	rt := newTestRuntime(api.RunnerFunc(func(_ context.Context, input string, _ api.RunHost) (string, error) {
		notices <- input
		return "reviewed", nil
	}), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	services := rt.background
	// Hold dispatch while both nodes are admitted, so the upstream cannot be
	// delivered before its batch dependent exists.
	rt.background.host.Gate.Lock()
	_, err := services.Submit(t.Context(), protocol.BackgroundWork{ID: "a", SessionID: "session", GroupID: "batch", ReviewPolicy: "batch", ReadOnly: true, Run: func(_ context.Context, h protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		review := cleanReviewFixture()
		return protocol.BackgroundResult{Review: &review}, nil
	}})
	if err != nil {
		rt.background.host.Gate.Unlock()
		t.Fatal(err)
	}
	_, err = services.Submit(t.Context(), protocol.BackgroundWork{ID: "b", SessionID: "session", GroupID: "batch", ReviewPolicy: "batch", After: []string{"a"}, ReadOnly: true, Run: func(_ context.Context, h protocol.BackgroundHost) (protocol.BackgroundResult, error) {
		close(started)
		review := cleanReviewFixture()
		return protocol.BackgroundResult{Review: &review}, nil
	}})
	rt.background.host.Gate.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, started)
	select {
	case text := <-notices:
		if len(decodeBatchNotice(t, text).Results) != 2 {
			t.Fatal("dependency batch split")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("dependency/review deadlock")
	}
}

// Hold the foreground writer until A(g1), B(g2), C(g1) are all ready.
// The first review must not claim B, which needs its own notification.
func TestInterleavedReviewGroupsClaimOnlySelectedTasks(t *testing.T) {
	release := make(chan struct{})
	notices := make(chan string, 3)
	rt := newTestRuntime(api.RunnerFunc(func(ctx context.Context, input string, _ api.RunHost) (string, error) {
		if protocol.CoordinationFromContext(ctx).Notification {
			notices <- input
		} else {
			select {
			case <-release:
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		return "done", nil
	}), testsupport.Services(t.TempDir()))
	defer testutil.Cleanup(t, rt.Close)
	run, err := rt.StartRun(t.Context(), core.Input{Text: "hold foreground"})
	if err != nil {
		t.Fatal(err)
	}
	for i, group := range []string{"g1", "g2", "g1"} {
		id := []string{"a", "b", "c"}[i]
		_, err := rt.background.Submit(t.Context(), protocol.BackgroundWork{
			ID: id, SessionID: "session", GroupID: group, ReviewPolicy: "batch", ReadOnly: true,
			Run: func(context.Context, protocol.BackgroundHost) (protocol.BackgroundResult, error) {
				report := cleanReviewFixture()
				return protocol.BackgroundResult{Review: &report}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		// A completed receipt can still be reserved while the worker publishes
		// its end event. Both groups must be eligible before foreground release.
		deadline := time.Now().Add(5 * time.Second)
		for {
			rt.background.mu.Lock()
			entry := rt.background.entries[id]
			ready := entry.Status == "completed" && entry.review().Ready("session")
			rt.background.mu.Unlock()
			if ready {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("task %s did not become ready for review", id)
			}
			time.Sleep(time.Millisecond)
		}
	}
	close(release)
	if err := rt.WaitRun(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ac", "b"} {
		select {
		case text := <-notices:
			var got string
			for _, r := range decodeBatchNotice(t, text).Results {
				got += r.ID
			}
			if got != want {
				t.Fatalf("reviewed %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("missing review for %q", want)
		}
	}
}

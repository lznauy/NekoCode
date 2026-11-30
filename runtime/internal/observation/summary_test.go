package observation

import (
	"nekocode/runtime/internal/core"
	"testing"
	"time"
)

func TestSummarizeRestoredRunRepairsInvertedTimeline(t *testing.T) {
	start := time.Date(2026, 10, 17, 22, 0, 0, 0, time.UTC)
	end := start.Add(-30 * time.Minute) // recorded terminal time, earlier

	run := core.RunSnapshot{
		ID: "run_old", Status: core.RunDone, StartedAt: start, FinishedAt: &end,
		UpdatedAt: end,
	}
	out := SummarizeObservedRun(run)
	if out.FinishedAt != nil {
		t.Fatalf("inconsistent end must be dropped, got %v", out.FinishedAt)
	}
	if out.DurationMS != 0 {
		t.Fatalf("duration = %d, want 0", out.DurationMS)
	}

	// When updated_at is consistent with the start it becomes the real end.
	later := start.Add(2 * time.Minute)
	run.UpdatedAt = later
	out = SummarizeObservedRun(run)
	if out.FinishedAt == nil || !out.FinishedAt.Equal(later) {
		t.Fatalf("finished_at = %v, want %v", out.FinishedAt, later)
	}
	if out.DurationMS != (2 * time.Minute).Milliseconds() {
		t.Fatalf("duration = %d", out.DurationMS)
	}
}

func TestSummarizeRunningRunUsesLiveDuration(t *testing.T) {
	start := time.Now().Add(-3 * time.Second)
	out := SummarizeObservedRun(core.RunSnapshot{ID: "run_live", Status: core.RunRunning, StartedAt: start})
	if out.State != ObservedRunning {
		t.Fatalf("state = %s", out.State)
	}
	if out.DurationMS < 2500 || out.DurationMS > 5000 {
		t.Fatalf("duration = %d", out.DurationMS)
	}
}

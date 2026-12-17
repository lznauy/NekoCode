package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/internal/fs"
	"nekocode/internal/testutil"
	"nekocode/runtime/internal/core"
)

func TestBackgroundInboxSerializedSizeCannotExceedRecoveryLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "background.json")
	state := Snapshot{}
	if err := state.Save(path); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(before, []byte(`"tasks":[]`)) {
		t.Fatal("empty task list must be an array")
	}
	input := core.Input{Text: strings.Repeat("\x00", DemandTextLimit)}
	for i := range 90 {
		id := core.RunID(fmt.Sprintf("queued_%d", i))
		state.Demands = append(state.Demands, Demand{ID: id, SessionID: "session", Input: input, Status: "pending"})
	}
	if err := state.Save(path); err == nil {
		t.Fatal("oversized serialized state accepted")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("oversized write changed the last valid state", err)
	}
}

func TestValidateAllReceiptsBeforeRecoveringDeletedTasks(t *testing.T) {
	task := Task{ResultVersion: 1, SessionID: "session", ID: "deleted", Usage: Usage{TotalTokens: 7}}
	for name, state := range map[string]Snapshot{
		"duplicate deleted task":     {Tasks: []Task{task, task}},
		"foreign task":               {Tasks: []Task{task, {SessionID: "other", ID: "foreign"}}},
		"unversioned result receipt": {Tasks: []Task{{ID: "old", SessionID: "session"}}},
		"missing update sequence":    {Tasks: []Task{{ID: "old", SessionID: "session", ResultVersion: 1, PendingUpdates: []string{"old update"}}}},
		"invalid demand":             {Tasks: []Task{task}, Demands: []Demand{{ID: "queued_invalid", SessionID: "session", Status: "unknown", Input: core.Input{Text: "hello"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "background.json")
			if err := state.Save(path); err != nil {
				t.Fatal(err)
			}
			_, err := Load(path, "session", Recovery{Deleted: func(string, string) bool {
				t.Fatal("recovery queried child history for an invalid snapshot")
				return true
			}})
			if err == nil {
				t.Fatal("invalid receipt accepted")
			}
		})
	}
}

func TestLoadRequiresSingleCompleteSnapshot(t *testing.T) {
	for _, tail := range []string{"{}", "broken", " \r\n\t"} {
		path := filepath.Join(t.TempDir(), "background.json")
		body := `{"version":2,"tasks":[{"id":"task","session_id":"owner","result_version":1}]}`
		if err := os.WriteFile(path, []byte(body+tail), 0600); err != nil {
			t.Fatal(err)
		}
		recovered := false
		_, err := Load(path, "owner", Recovery{Deleted: func(string, string) bool { recovered = true; return false }})
		valid := strings.TrimSpace(tail) == ""
		if (err == nil) != valid || recovered != valid {
			t.Errorf("suffix %q: recovered=%v, err=%v", tail, recovered, err)
		}
	}
}

func TestSnapshotRequiresRegularFile(t *testing.T) {
	path := t.TempDir()
	if _, err := Load(path, "session", Recovery{}); !errors.Is(err, fs.ErrNotRegular) {
		t.Errorf("load directory: %v", err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, file.Close)
	if _, err := ReadSnapshot(file, "session"); !errors.Is(err, fs.ErrNotRegular) {
		t.Errorf("read directory handle: %v", err)
	}
}

func TestCumulativeUsageKeepsProgressInEveryCounter(t *testing.T) {
	base := Usage{TotalTokens: 20, ToolUseCount: 1}
	first := Usage{TotalTokens: 100, CacheHitTokens: 40, CacheMissTokens: 60, ToolUseCount: 4, DurationMs: 300}
	other := Usage{TotalTokens: 90, CacheHitTokens: 42, CacheMissTokens: 48, ToolUseCount: 6, DurationMs: 250}
	want := Usage{TotalTokens: 100, CacheHitTokens: 42, CacheMissTokens: 60, ToolUseCount: 6, DurationMs: 300}
	task := Task{Usage: base}
	for _, checkpoint := range []Usage{first, other, first} {
		task.RecordUsage(checkpoint)
	}
	if task.Usage != base.Add(want) || task.AttemptUsage != want {
		t.Errorf("live usage = %+v, attempt = %+v", task.Usage, task.AttemptUsage)
	}
	for _, diskTokens := range []int{90, 100} {
		other.TotalTokens = diskTokens
		state := Snapshot{Tasks: []Task{{ID: "worker", Usage: first}}, RetiredByTask: map[string]Usage{"worker": base}}
		recovery := Recovery{Usage: func(string, string) (Usage, error) { return base.Add(other), nil }}
		if err := recovery.reconcile(&state, "session"); err != nil {
			t.Fatal(err)
		}
		if got := state.Tasks[0].Usage; got != want {
			t.Errorf("disk tokens %d: got %+v, want %+v", diskTokens, got, want)
		}
	}
}

func TestSettlementPrecedenceAndLegacyReceipts(t *testing.T) {
	failed := Task{Status: "partial", Delivery: "failed"}
	for _, tc := range []struct {
		tasks []Task
		want  string
	}{
		{nil, "settled"},
		{[]Task{{Status: "completed", Delivery: "delivered"}, {Status: "partial", Delivery: "stopped"}}, "settled"},
		{[]Task{failed}, "delivery_failed"},
		{[]Task{failed, {Status: "completed"}}, "pending"},
		{[]Task{{Status: "waiting_approval"}, failed}, "pending"},
		{[]Task{{Status: "completed", Delivery: "claimed"}}, "pending"},
	} {
		views := make([]core.BackgroundTask, len(tc.tasks))
		for i := range tc.tasks {
			views[i] = tc.tasks[i].View()
		}
		if got := core.Settlement(views); got != tc.want {
			t.Errorf("%v: %s", tc.tasks, got)
		}
	}
	failed.SetDelivery("delivered")
	if !failed.Activity().DeliverySettled() || failed.Activity().AwaitingNotification() {
		t.Fatal(failed)
	}
	failed.SetDelivery("")
	if failed.Activity().DeliverySettled() || !failed.Activity().AwaitingNotification() {
		t.Fatal(failed)
	}
}

func TestReadLegacyDeliveryFlags(t *testing.T) {
	path := filepath.Join(t.TempDir(), "background.json")
	state := Snapshot{}
	for _, delivery := range []string{"", "claimed", "failed", "stopped", "future"} {
		task := Task{ID: "task-" + delivery, SessionID: "s", ResultVersion: 1, Status: "completed",
			LegacyNotified: delivery != "stopped", Delivery: delivery, DeliveryAttempts: 1}
		state.Tasks = append(state.Tasks, task)
	}
	// Feed raw historical combinations, including stale claims. The current
	// writer derives the flag and cannot produce these inconsistencies.
	state.Version = currentVersion
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path, "s", Recovery{})
	if err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"read", "takeover"} {
		if stage == "takeover" {
			got.RecoverOrphans()
		}
		for i, want := range []string{"delivered", "delivered", "delivered", "stopped", "future"} {
			task := got.Tasks[i]
			if !task.Activity().DeliverySettled() || task.Delivery != want || task.DeliveryAttempts != 1 || task.Activity().InFlight() || task.Activity().Unsettled() {
				t.Errorf("%s %s: delivery=%q notified=%v", stage, task.ID, task.Delivery, task.Activity().DeliverySettled())
			}
		}
	}
}

func TestDeliveryTransitionsRetainOnlyCurrentDiagnostic(t *testing.T) {
	for _, state := range []string{"", "claimed", "delivered", "stopped"} {
		task := Task{Status: "completed", ResultRef: "ref", DeliveryAttempts: 1}
		task.FailDelivery("previous failure")
		wantAttempts := 1
		if state == "claimed" {
			wantAttempts++
			task.ClaimDelivery()
		} else {
			task.SetDelivery(state)
		}
		if task.DeliveryError != "" || task.ResultRef != "ref" || task.Delivery != state || task.DeliveryAttempts != wantAttempts {
			t.Errorf("transition to %q: %+v", state, task)
		}
	}
}

func TestTaskSettlementAndOrphanRecovery(t *testing.T) {
	for _, tc := range []struct {
		status, delivery      string
		inFlight, unsettled   bool
		settlement, recovered string
	}{
		{"waiting_dependencies", "", true, true, "pending", ""},
		{"running", "stopped", true, true, "pending", "stopped"},
		{"completed", "", false, true, "pending", ""},
		{"completed", "claimed", true, true, "pending", "failed"},
		{"completed", "failed", false, true, "delivery_failed", "failed"},
		{"completed", "delivered", false, false, "settled", "delivered"},
		{"interrupted", "stopped", false, false, "settled", "stopped"},
	} {
		t.Run(tc.status+"/"+tc.delivery, func(t *testing.T) {
			state := Snapshot{Tasks: []Task{{Status: tc.status}}}
			task := &state.Tasks[0]
			task.SetDelivery(tc.delivery)
			if tc.status == "waiting_dependencies" {
				task.QueueReason = tc.status
			}
			if task.Activity().InFlight() != tc.inFlight || task.Activity().Unsettled() != tc.unsettled || core.Settlement([]core.BackgroundTask{task.View()}) != tc.settlement {
				t.Fatal("inconsistent live receipt", task)
			}
			state.RecoverOrphans()
			if task.Activity().InFlight() || task.QueueReason != "" || task.Delivery != tc.recovered || task.Activity().AwaitingNotification() != (tc.recovered == "") {
				t.Fatal("unexpected recovery", task)
			}
		})
	}
}

func TestSnapshotProjectsLegacyAcknowledgementsOnlyAtWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "background.json")
	s := Snapshot{}
	for _, d := range []string{"", "claimed", "failed", "stopped", "delivered", "future"} {
		s.Tasks = append(s.Tasks, Task{ID: "task-" + d, SessionID: "s", ResultVersion: 1, Status: "completed", Delivery: d, LegacyNotified: d == "failed" || d == "future"})
	}
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var old struct {
		Tasks []struct {
			Notified *bool `json:"notified"`
		}
	}
	if err = json.Unmarshal(data, &old); err != nil || len(old.Tasks) != len(s.Tasks) {
		t.Fatal("legacy decode", err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, f.Close)
	restored, err := ReadSnapshot(f, "s")
	if err != nil {
		t.Fatal(err)
	}
	for i, t0 := range s.Tasks {
		ack := old.Tasks[i].Notified
		actual := restored.Tasks[i]
		if ack == nil || *ack != (i >= 3) || actual.Delivery != t0.Delivery || actual.Activity().DeliverySettled() != *ack || actual.LegacyNotified != (t0.Delivery == "future") {
			t.Fatalf("inconsistent %q receipt: %+v", t0.Delivery, actual)
		}
	}
}

func TestSnapshotKeepsFlatDeliveryFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	failed := Task{Delivery: "failed", DeliveryError: "timeout", DeliveryAttempts: 2}
	done := Task{Delivery: "delivered"}
	snapshot := Snapshot{Tasks: []Task{failed, done}}
	if err := snapshot.Save(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Tasks []map[string]any `json:"tasks"`
	}
	if err := json.Unmarshal(data, &saved); err != nil || len(saved.Tasks) != 2 {
		t.Fatalf("invalid snapshot %s: %v", data, err)
	}
	first := saved.Tasks[0]
	if first["DeliveryReceipt"] != nil || first["delivery"] != "failed" || first["delivery_error"] != "timeout" || first["delivery_attempts"] != float64(2) || first["notified"] != false || saved.Tasks[1]["notified"] != true {
		t.Fatalf("unexpected delivery fields %s", data)
	}
	if snapshot.Tasks[0].LegacyNotified || snapshot.Tasks[1].LegacyNotified {
		t.Fatal("saving changed live receipts")
	}
}

func TestDemandViewDetachesImageOwnership(t *testing.T) {
	d := Demand{ID: "queued_1", Input: core.Input{Images: []core.ImageAttachment{{Path: "input.png", Release: func() {}, DiscardOnReject: true}}}}
	view := d.View()
	img := &view.Input.Images[0]
	if img.Release != nil || img.DiscardOnReject {
		t.Fatal("view retained image cleanup")
	}
	img.Path = "other.png"
	source := d.Input.Images[0]
	if source.Path != "input.png" || source.Release == nil || !source.DiscardOnReject {
		t.Fatal("view modified receipt")
	}
}

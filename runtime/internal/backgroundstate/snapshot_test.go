package backgroundstate

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/runtime/internal/core"
	"nekocode/util/fs"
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
	defer file.Close()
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

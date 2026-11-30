package backgroundstate

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

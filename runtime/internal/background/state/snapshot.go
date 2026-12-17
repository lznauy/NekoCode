package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
	"nekocode/runtime/internal/core"
)

const HistoryLimit = 256
const DemandTextLimit = 64 << 10
const maxSnapshotBytes = 32 << 20
const currentVersion = 2

type Snapshot struct {
	RetiredByTask map[string]Usage `json:"retired_by_task,omitempty"`
	RetiredUsage  Usage            `json:"retired_usage"`
	Version       int              `json:"version"`
	Tasks         []Task           `json:"tasks"`
	Demands       []Demand         `json:"demands,omitempty"`
}

func Load(path, sessionID string, recovery Recovery) (Snapshot, error) {
	if path == "" {
		return Snapshot{}, nil
	}
	file, err := fs.OpenRegularFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Snapshot{}, nil
	}
	if err != nil {
		return Snapshot{}, err
	}
	defer cleanup.Close(file)
	return Decode(file, sessionID, recovery)
}

func Decode(file *os.File, sessionID string, recovery Recovery) (Snapshot, error) {
	state, err := ReadSnapshot(file, sessionID)
	if err != nil {
		return Snapshot{}, err
	}
	if err := recovery.reconcile(&state, sessionID); err != nil {
		return Snapshot{}, err
	}
	return state, nil
}

// ReadSnapshot validates a scheduler revision without loading worker history.
func ReadSnapshot(file *os.File, sessionID string) (Snapshot, error) {
	var state Snapshot
	info, err := file.Stat()
	if err != nil {
		return Snapshot{}, err
	}
	if !info.Mode().IsRegular() {
		return Snapshot{}, fmt.Errorf("%w: %s", fs.ErrNotRegular, file.Name())
	}
	if info.Size() > maxSnapshotBytes {
		return Snapshot{}, fmt.Errorf("background state exceeds size limit")
	}
	decoder := json.NewDecoder(file)
	if err := decoder.Decode(&state); err != nil {
		return Snapshot{}, fmt.Errorf("read background state: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return Snapshot{}, fmt.Errorf("unexpected trailing data in background state")
	}
	if err := state.validate(sessionID); err != nil {
		return Snapshot{}, err
	}
	// An acknowledgement is final even if a stale claim or failure survived.
	// Keep explicit stops and unknown delivery states intact.
	for i := range state.Tasks {
		t := &state.Tasks[i]
		switch t.Delivery {
		case "", "claimed", "failed":
			if t.LegacyNotified {
				t.SetDelivery("delivered")
			}
		case "stopped", "delivered":
			t.LegacyNotified = false
		}
	}
	return state, nil
}

func (state *Snapshot) validate(sessionID string) error {
	if state.Version != currentVersion {
		return fmt.Errorf("unsupported background state version %d; expected %d", state.Version, currentVersion)
	}
	if len(state.Tasks) > HistoryLimit || len(state.Demands) > HistoryLimit {
		return fmt.Errorf("unsupported background state")
	}
	seenTasks := make(map[string]bool, len(state.Tasks))
	for _, task := range state.Tasks {
		if task.ID == "" || task.SessionID != sessionID || seenTasks[task.ID] {
			return fmt.Errorf("invalid background task ownership")
		}
		if task.ResultVersion != 1 {
			return fmt.Errorf("unsupported result version %d for background task %q; expected 1", task.ResultVersion, task.ID)
		}
		if task.UpdateSequence < uint64(len(task.PendingUpdates)) {
			return fmt.Errorf("background task %q is missing update sequence", task.ID)
		}
		if task.Review != nil && task.Review.Outcome == "" {
			return fmt.Errorf("background task %q is missing review outcome", task.ID)
		}
		seenTasks[task.ID] = true
	}
	seenDemands := make(map[core.RunID]bool, len(state.Demands))
	for _, demand := range state.Demands {
		if !demand.valid(sessionID) || seenDemands[demand.ID] {
			return fmt.Errorf("invalid background demand receipt")
		}
		seenDemands[demand.ID] = true
	}
	return nil
}

func (state Snapshot) Save(path string) error {
	if path == "" {
		return nil
	}
	state.Version = currentVersion
	// Keep the v2 flag for older readers without a second writable state
	// in the scheduler. Project pointers so large task receipts are not copied.
	type storedTask struct {
		*Task
		Notified bool `json:"notified"`
	}
	tasks := make([]storedTask, len(state.Tasks))
	for i := range state.Tasks {
		t := &state.Tasks[i]
		tasks[i] = storedTask{Task: t, Notified: t.Activity().DeliverySettled()}
	}
	data, err := json.Marshal(struct {
		Snapshot
		Tasks []storedTask `json:"tasks"`
	}{state, tasks})
	if err != nil {
		return err
	}
	if len(data) > maxSnapshotBytes {
		return fmt.Errorf("background state exceeds size limit")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return fs.WritePrivateAtomic(path, data)
}

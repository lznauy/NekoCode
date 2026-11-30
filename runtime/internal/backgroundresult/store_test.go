package backgroundresult

import (
	"errors"
	"path/filepath"
	"testing"

	"nekocode/protocol"
)

func TestImmutableAttemptAndDeletion(t *testing.T) {
	for _, backend := range []string{"memory", "disk"} {
		t.Run(backend, func(t *testing.T) {
			var store Store
			var statePath string
			if backend == "disk" {
				statePath = filepath.Join(t.TempDir(), "background.json")
			}
			record := Record{SessionID: "session", TaskID: "task", AttemptID: "first", Status: "completed", Result: protocol.BackgroundResult{Text: "original"}}
			ref, err := store.Write(statePath, record)
			if err != nil {
				t.Fatal(err)
			}
			if retry, err := store.Write(statePath, record); err != nil || retry != ref {
				t.Fatalf("retry returned %q, %v", retry, err)
			}
			record.Result.Text = "changed"
			if _, err := store.Write(statePath, record); err == nil {
				t.Fatal("a second write replaced the original attempt")
			}
			got, actual, err := store.Read(statePath, record.SessionID, protocol.ResultQuery{Ref: ref})
			if err != nil || got.Text() != "original" || actual != ref {
				t.Fatalf("committed record changed: %q, %q, %v", got.Text(), actual, err)
			}
			record.AttemptID = "second"
			if _, err := store.Write(statePath, record); err != nil {
				t.Fatal(err)
			}
			if err := store.Delete(statePath, record.SessionID, record.TaskID); err != nil {
				t.Fatal(err)
			}
			for _, attempt := range []string{"first", "second"} {
				query := protocol.ResultQuery{ID: record.TaskID, AttemptID: attempt}
				if _, _, err := store.Read(statePath, record.SessionID, query); !errors.Is(err, protocol.ErrBackgroundResultNotFound) {
					t.Fatalf("deleted attempt %q returned %v", attempt, err)
				}
			}
		})
	}
}

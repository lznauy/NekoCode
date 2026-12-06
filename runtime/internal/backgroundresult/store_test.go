package backgroundresult

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"nekocode/protocol"
	"nekocode/util/fs"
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
			if _, _, err := store.Read(statePath, record.SessionID, protocol.ResultQuery{Ref: ref}); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("reading deleted result by reference: %v", err)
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

func TestWriteRejectsUnreadableResults(t *testing.T) {
	for _, backend := range []string{"memory", "disk"} {
		t.Run(backend, func(t *testing.T) {
			var store Store
			var path string
			if backend == "disk" {
				path = filepath.Join(t.TempDir(), "background.json")
			}
			valid := Record{TaskID: "task", AttemptID: "attempt", SessionID: "session", Status: "completed"}
			for _, mutate := range []func(*Record){
				func(r *Record) { r.Status = "running" },
				func(r *Record) { r.TaskID = "" },
				func(r *Record) { r.AttemptID = "" },
				func(r *Record) { r.TaskID = string([]byte{0xff}) },
				func(r *Record) { r.Result.Review = &protocol.TaskReview{} },
				func(r *Record) {
					r.Result.Review = &protocol.TaskReview{TaskReport: protocol.TaskReport{
						Outcome: "continue", NextAction: "retry", Unfinished: []string{"build"},
					}}
				},
			} {
				bad := valid
				mutate(&bad)
				if ref, err := store.Write(path, bad); ref != "" || err == nil {
					t.Errorf("accepted unreadable record %+v: ref=%q, err=%v", bad, ref, err)
				}
			}
			ref, err := store.Write(path, valid)
			if err != nil {
				t.Fatal(err)
			}
			if _, got, err := store.Read(path, valid.SessionID, protocol.ResultQuery{Ref: ref}); got != ref || err != nil {
				t.Fatalf("reading corrected record: ref=%q err=%v", got, err)
			}
		})
	}
}

func TestReadAttemptRejectsSpecialFiles(t *testing.T) {
	if _, err := readFile(os.DevNull); !errors.Is(err, fs.ErrNotRegular) {
		t.Fatalf("read attempt from device: %v", err)
	}
}

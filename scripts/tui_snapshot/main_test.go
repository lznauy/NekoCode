package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotsPreserveOtherFilesAndReportWriteFailures(t *testing.T) {
	dir := t.TempDir()
	notes := filepath.Join(dir, "review-notes.txt")
	if err := os.WriteFile(notes, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeSnapshots(dir); err != nil {
		t.Fatal(err)
	}
	if contents, err := os.ReadFile(notes); err != nil || string(contents) != "keep" {
		t.Fatalf("existing notes changed: %v", err)
	}
	path := filepath.Join(dir, "processing.txt")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeSnapshots(dir); err == nil {
		t.Fatal("reported success despite a conflicting output directory")
	}
}

package execution

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"
)

func TestReadEvidenceDeliveryAndIsolation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	var reads, other ReadEvidence
	data := []byte("original\r\n")
	id := reads.Record(path, data, "preview")
	if reads.Check(path, data) == nil {
		t.Fatal("pending read authorized mutation")
	}
	reads.Observe(map[string]string{id: "truncated"})
	if reads.Check(path, data) == nil {
		t.Fatal("truncated read authorized mutation")
	}
	reads.Observe(map[string]string{id: "preview"})
	if err := reads.Check(path, data); err != nil {
		t.Fatal(err)
	}
	if reads.Check(path, []byte("original\n")) == nil {
		t.Fatal("raw byte change was ignored")
	}
	other.Observe(map[string]string{id: "preview"})
	if other.Check(path, data) == nil {
		t.Fatal("other actor accepted receipt")
	}
	reads.Observe(nil)
	if reads.Check(path, data) == nil {
		t.Fatal("removed context retained authorization")
	}
	reads.Observe(map[string]string{id: "preview"})
	reads.Reset()
	reads.Observe(map[string]string{id: "preview"})
	if reads.Check(path, data) == nil {
		t.Fatal("reset resurrected receipt")
	}
}

func TestReadEvidenceBoundAndInvalidation(t *testing.T) {
	var reads ReadEvidence
	path := filepath.Join(t.TempDir(), "file")
	first := reads.Record(path, nil, "preview")
	for i := 0; i < maxReadEvidence; i++ {
		reads.Record(path, nil, "preview")
	}
	if len(reads.entries) != maxReadEvidence {
		t.Fatal("unbounded receipts")
	}
	reads.Observe(map[string]string{first: "preview"})
	if reads.Check(path, nil) == nil {
		t.Fatal("evicted receipt authorized mutation")
	}
	reads.Invalidate(path)
	if len(reads.entries) != 0 {
		t.Fatal("invalidation retained receipts")
	}
}

func TestRemovedFileStillRequiresRereadAfterReceiptLoss(t *testing.T) {
	for _, loss := range []string{"compacted", "evicted"} {
		t.Run(loss, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "edited")
			var reads ReadEvidence
			id := reads.Record(path, []byte("original"), "original")
			reads.Observe(map[string]string{id: "original"})
			if loss == "evicted" {
				for i := 0; i < maxReadEvidence; i++ {
					reads.Record(path+".other", nil, "unrelated")
				}
			} else {
				reads.Observe(nil)
			}
			if reads.CheckMissing(path) == nil {
				t.Fatal("discarding the read receipt allowed recreation of a deleted file")
			}
			missing := reads.RecordMissing(path, "missing")
			if missing == "" || reads.CheckMissing(path) == nil {
				t.Fatal("absence must be reported before recreating")
			}
			reads.Observe(map[string]string{missing: "missing"})
			if err := reads.CheckMissing(path); err != nil {
				t.Fatal(err)
			}
			if err := reads.CheckMissing(path + ".new"); err != nil {
				t.Fatalf("unrelated new file: %v", err)
			}
		})
	}
}

func TestDiscardingNewerReceiptCannotReactivateSupersededVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "draft")
	var reads ReadEvidence
	first := reads.Record(path, []byte("first"), "first")
	second := reads.Record(path, []byte("second"), "second")
	reads.Observe(map[string]string{first: "first", second: "second"})
	reads.Observe(map[string]string{first: "first"})
	if reads.Check(path, []byte("first")) == nil {
		t.Fatal("older read authorized overwrite after newer receipt left the model request")
	}
}

func TestFullObservedPathHistoryAllowsExplicitCreationAndResets(t *testing.T) {
	var reads ReadEvidence
	root := t.TempDir()
	path := filepath.Join(root, "new")
	reads.observed = make(map[string]struct{}, maxObservedPaths)
	for i := 0; i < maxObservedPaths; i++ {
		reads.observed[strconv.Itoa(i)] = struct{}{}
	}
	if reads.CheckMissing(path) == nil {
		t.Fatal("forgotten path treated as a first creation")
	}
	id := reads.RecordMissing(path, "missing")
	reads.Observe(map[string]string{id: "missing"})
	if err := reads.CheckMissing(path); err != nil {
		t.Fatal(err)
	}
	if len(reads.observed) > maxObservedPaths {
		t.Fatal("unbounded path history")
	}
	reads.Reset()
	if err := reads.CheckMissing(path); err != nil {
		t.Fatal(err)
	}
}

func TestFileLockCancellationAndReclamation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	unlock, err := LockFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		release, err := LockFile(ctx, path)
		if release != nil {
			release()
		}
		done <- err
	}()
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("wait error = %v", err)
	}
	unlock()
	unlock()
	fileLocks.Lock()
	defer fileLocks.Unlock()
	if _, ok := fileLocks.entries[normalizePath(path)]; ok {
		t.Fatal("lock entry leaked")
	}
}

func TestFileLockSerializesAliases(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "target")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(path, alias); err != nil {
		t.Fatal(err)
	}
	unlock, err := LockFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		release, err := LockFile(ctx, alias)
		if release != nil {
			release()
		}
		done <- err
	}()
	// Wait until the alias waiter has registered against the same target.
	deadline := time.After(time.Second)
	for {
		fileLocks.Lock()
		users := fileLocks.entries[normalizePath(path)].users
		fileLocks.Unlock()
		if users == 2 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("alias bypassed target lock: %v", err)
		case <-deadline:
			t.Fatal("alias waiter did not register")
		default:
			runtime.Gosched()
		}
	}
	releaseOther, err := LockFile(context.Background(), filepath.Join(root, "other"))
	if err != nil {
		t.Fatal(err)
	}
	releaseOther()
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestTextReadRetiresPreviousAbsenceBeforeDelivery(t *testing.T) {
	var reads ReadEvidence
	path := filepath.Join(t.TempDir(), "draft")
	reads.Record(path, []byte("first"), "first preview")
	missing := reads.RecordMissing(path, "missing")
	reads.Observe(map[string]string{missing: "missing"})
	if err := reads.CheckMissing(path); err != nil {
		t.Fatal(err)
	}
	reads.Record(path, []byte("second"), "deferred preview")
	reads.Observe(map[string]string{missing: "missing"})
	if reads.CheckMissing(path) == nil {
		t.Fatal("previous absence authorized creation after the file reappeared")
	}
}

func TestObservedFileUsesVolumesCaseRulesAfterRemoval(t *testing.T) {
	dir := t.TempDir()
	path, alias := filepath.Join(dir, "Readme.md"), filepath.Join(dir, "README.md")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(alias)
	same := err == nil
	if !same && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var reads ReadEvidence
	reads.Record(path, nil, "read")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if blocked := reads.CheckMissing(alias) != nil; blocked != same {
		t.Fatalf("same name on disk=%t, blocked creation=%t", same, blocked)
	}
}

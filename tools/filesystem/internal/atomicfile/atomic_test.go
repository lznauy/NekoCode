package atomicfile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"nekocode/internal/testutil"
)

func TestConcurrentCreationPublishesExactlyOneFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new")
	type outcome struct {
		text string
		err  error
	}
	const writers = 8
	ready := make(chan struct{})
	results := make(chan outcome, writers)
	for i := range writers {
		go func() {
			<-ready
			text := fmt.Sprintf("writer %d", i)
			results <- outcome{text, Write(path, []byte(text), Snapshot{})}
		}()
	}
	close(ready)
	winner := ""
	for range writers {
		r := <-results
		if errors.Is(r.err, os.ErrExist) {
			continue
		}
		if r.err != nil || winner != "" {
			t.Fatalf("multiple winners or unexpected failure: %q, %v", winner, r)
		}
		winner = r.text
	}
	got, err := os.ReadFile(path)
	if err != nil || winner == "" || string(got) != winner {
		t.Fatalf("winner %q, file %q, err %v", winner, got, err)
	}
}

func TestChangesDuringStagingArePreserved(t *testing.T) {
	for _, change := range []string{"replacement", "overwrite", "mode"} {
		t.Run(change, func(t *testing.T) {
			dir := t.TempDir()
			target, staged := filepath.Join(dir, "file"), filepath.Join(dir, "staged")
			if err := os.WriteFile(target, []byte("before"), 0640); err != nil {
				t.Fatal(err)
			}
			expected, err := Read(t.Context(), target)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(staged, []byte("tool write"), 0600); err != nil {
				t.Fatal(err)
			}
			want := "before"
			switch change {
			case "replacement":
				// A new inode with identical content and mode is still a different version.
				saved := filepath.Join(dir, "editor-save")
				if err := os.WriteFile(saved, expected.Data, 0640); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(saved, target); err != nil {
					t.Fatal(err)
				}
			case "overwrite":
				want = "editor"
				if err := os.WriteFile(target, []byte(want), 0640); err != nil {
					t.Fatal(err)
				}
			case "mode":
				if err := os.Chmod(target, 0440); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(target, 0640) })
			}
			for _, write := range []func() error{
				func() error { return expected.commitReplacement(target, staged, os.O_RDONLY) },
				func() error { return overwriteInPlace(target, []byte("tool write"), expected) },
			} {
				if err := write(); err == nil {
					t.Fatal("accepted a stale target")
				}
			}
			got, err := os.ReadFile(target)
			if err != nil || string(got) != want {
				t.Fatalf("editor version %q, %v; want %q", got, err, want)
			}
		})
	}
}

func TestDisappearanceAfterOpeningIsAConflict(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, f.Close)
	s, err := version(f)
	if err != nil {
		t.Fatal(err)
	}
	// The other name is absent; use the same open inode to exercise the
	// post-open check even on Windows, where removal denies open handles.
	err = s.checkIdentity(path+"-missing", f)
	if !errors.Is(err, errChanged) || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected conflict, got %v", err)
	}
}

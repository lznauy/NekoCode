//go:build unix

package session

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"nekocode/internal/fs"
	"nekocode/internal/testutil"
	"nekocode/provider/types"
)

func TestSessionReadsDoNotWaitForFIFOWriters(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, name := range []string{"list-meta.json", "session.json", "messages.0.json", transcriptFileName, "transcript.idx"} {
		t.Run(name, func(t *testing.T) {
			s := newSnapshot("/project")
			s.Transcript = []types.Message{{Role: "user", Content: "hello"}}
			if err := s.save(); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir(), s.ID, name)
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if err := unix.Mkfifo(path, 0600); err != nil {
				t.Fatal(err)
			}
			got := make(chan error, 1)
			go func() {
				switch name {
				case "transcript.idx":
					_, err := loadMode(s.ID, true)
					got <- err
				case "messages.0.json", transcriptFileName:
					_, err := load(s.ID)
					got <- err
				default:
					meta, err := loadMeta(s.ID)
					if name == "list-meta.json" && err == nil && meta.ID != s.ID {
						err = errors.New("cache fallback lost session")
					}
					got <- err
				}
			}()
			select {
			case err := <-got:
				if name == "list-meta.json" && err != nil {
					t.Fatal(err)
				}
				if name != "list-meta.json" && !errors.Is(err, fs.ErrNotRegular) {
					t.Fatalf("expected a regular-file error, got %v", err)
				}
			case <-time.After(time.Second):
				// Release the blocked reader before removing the temporary directory.
				fd, err := unix.Open(path, unix.O_WRONLY|unix.O_NONBLOCK, 0)
				if err == nil {
					testutil.Check(t, unix.Close(fd))
					t.Logf("worker returned after timeout: %v", <-got)
				}
				t.Fatal("session read waited on a FIFO")
			}
		})
	}
}

func TestSubagentObserverDoesNotWaitForPipe(t *testing.T) {
	for _, name := range []string{"observation.json", "session.json", "transcript.idx", transcriptFileName} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			child := seedObservedSubagent(t, []types.Message{{Role: "user", Content: "inspect"}})
			path := filepath.Join(child.root, "child", name)
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if err := unix.Mkfifo(path, 0600); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				page, err := SubagentHistory("parent", "child", 0, 1)
				if err == nil && (len(page.Messages) != 1 || page.Messages[0].Content != "inspect") {
					err = errors.New("optional cache fallback lost the message")
				}
				done <- err
			}()
			select {
			case err := <-done:
				if name == "session.json" || name == transcriptFileName {
					if !errors.Is(err, fs.ErrNotRegular) {
						t.Fatalf("unexpected source error: %v", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				fd, err := unix.Open(path, unix.O_WRONLY|unix.O_NONBLOCK, 0)
				if err == nil {
					testutil.Check(t, unix.Close(fd))
					t.Logf("worker returned after timeout: %v", <-done)
				}
				t.Fatal("observation waited for a pipe writer")
			}
		})
	}
}

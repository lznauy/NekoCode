package session

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestHistoryReviewBadIndexEntryDoesNotAlterTranscript(t *testing.T) {
	s := seedIndexedHistory(t, 3)
	if _, err := s.Count(3, true); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.dir, transcriptFileName)
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := os.OpenFile(filepath.Join(s.dir, "transcript.idx"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Damage only the first entry CRC; leave the source and cached stat intact.
	if _, err := idx.WriteAt([]byte{0, 0, 0, 0}, historyHeaderSize+24); err != nil {
		t.Fatal(err)
	}
	if err := idx.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Page(0, 100, HistoryPageBytes, 3); err == nil {
		t.Fatal("accepted damaged index entry")
	}
	if _, err := s.ReadRange(1, 3); err == nil {
		t.Fatal("accepted damaged index range")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("read changed source transcript")
	}
}

func TestHistoryReviewConfirmedCorruptionIsNotRepaired(t *testing.T) {
	s := seedIndexedHistory(t, 3)
	if _, err := s.Count(3, true); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.dir, transcriptFileName)
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want = append(want[:len(want)-6], []byte("bad\n")...)
	if err := os.WriteFile(path, want, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Count(3, true); err == nil {
		t.Fatal("accepted damaged confirmed record")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("repair truncated confirmed source")
	}
}

func TestIncompleteConfirmedHistoryLeavesSourceUntouched(t *testing.T) {
	for _, lazy := range []bool{false, true} {
		s := seedIndexedHistory(t, 2)
		path := filepath.Join(s.dir, transcriptFileName)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		data = bytes.TrimSuffix(data, []byte("\n"))
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if lazy {
			_, err = s.Count(3, true)
		} else {
			_, err = loadTranscript(s.dir, 3)
		}
		if err == nil {
			t.Errorf("lazy=%v: missing confirmed record accepted", lazy)
		}
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, data) {
			t.Errorf("lazy=%v: incomplete confirmed transcript modified, err=%v", lazy, err)
		}
	}
}

func TestHistoryPageFollowsRestoredTranscript(t *testing.T) {
	for _, restore := range []string{"replace", "overwrite", "replace and append"} {
		t.Run(restore, func(t *testing.T) {
			s := seedIndexedHistory(t, 2)
			if _, err := s.Count(2, false); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(s.dir, transcriptFileName)
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			data = bytes.Replace(data, []byte(`"content":"1"`), []byte(`"content":"X"`), 1)
			wantCount := 2
			if restore == "replace and append" {
				data = append(data, `{"seq":3,"message":{"role":"user","content":"3"}}`+"\n"...)
				wantCount++
			}
			dest := path
			if restore != "overwrite" {
				dest += ".restored"
			}
			if err := os.WriteFile(dest, data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(dest, info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
			if dest != path {
				if err := os.Rename(dest, path); err != nil {
					t.Fatal(err)
				}
			}
			page, err := newHistoryStore(s.dir).Page(0, 3, HistoryPageBytes, -1)
			if err != nil || len(page.Messages) != wantCount || page.Messages[0].Content != "X" {
				t.Fatalf("restored page=%+v, err=%v", page, err)
			}
		})
	}
}

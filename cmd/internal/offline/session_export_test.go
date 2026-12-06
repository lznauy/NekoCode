package offline

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/protocol"
)

func TestExportCommittedPublicDialogueWithoutOpeningSession(t *testing.T) {
	for _, version := range []int{3, 4} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			dir := filepath.Join(home, ".nekocode", "sessions", "old")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			manifest := fmt.Sprintf(`{"format_version":%d,"id":"old","transcript_seq":5,"system_prompt":"private"}`, version)
			input := protocol.InputWithImageAttachments("See [Image #1]", []protocol.ImageAttachment{{Label: "[Image #1]", Path: "/private/photo"}}, false)
			user, _ := json.Marshal(input)
			journal := strings.Join([]string{
				`{"seq":1,"message":{"role":"user","source":"user","content":` + string(user) + `}}`,
				`{"seq":2,"message":{"role":"assistant","content":"Choose A or B","tool_calls":[{"id":"id","function":{"name":"read","arguments":"private argument"}}],"reasoning_content":"private reasoning"}}`,
				`{"seq":3,"message":{"role":"tool","content":"private result"}}`,
				`{"seq":4,"message":{"role":"user","source":"skill-workflow","content":"private instructions"}}`,
				`{"seq":5,"message":{"role":"assistant","content":"Done"}}`,
				`{"seq":6,"message":{"role":"assistant","content":"unconfirmed"}}`,
				`{"seq":7,`,
			}, "\n")
			files := map[string]string{"session.json": manifest, "transcript.jsonl": journal}
			for name, data := range files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0400); err != nil {
					t.Fatal(err)
				}
			}
			var out bytes.Buffer
			handled, err := Run(t.Context(), []string{"session", "export", "old"}, &out)
			if !handled || err != nil {
				t.Fatalf("handled=%v err=%v", handled, err)
			}
			var got []struct {
				Sequence      int
				Role, Content string
			}
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if len(got) != 3 || got[0].Sequence != 1 || got[0].Content != "See [Image #1]" || got[1].Sequence != 2 || got[1].Role != "assistant" || got[1].Content != "Choose A or B" || got[2].Sequence != 5 || got[2].Content != "Done" || strings.Contains(out.String(), "private") {
				t.Fatalf("unexpected export %s", out.Bytes())
			}
			for name, data := range files {
				b, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil || string(b) != data {
					t.Fatalf("changed %s: %v", name, err)
				}
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != len(files) {
				t.Fatalf("unexpected session files %v %v", entries, err)
			}
		})
	}
}

func TestExportRejectsInvalidOrMissingConfirmedRecords(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".nekocode", "sessions", "old")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		version, count int
		record         string
		want           string
	}{
		{3, 2, `{"seq":1,"message":{"role":"assistant","content":"ok"}}`, "record 2"},
		{3, 1, `{"seq":4,"message":{"role":"user"}}`, "record 1"},
		{3, 1, `{"seq":`, "record 1"},
		{5, 1, "", "supports v3"},
		{3, 0, "", "messages reference"},
		{4, 0, "", ""},
	} {
		if err := os.WriteFile(filepath.Join(dir, "session.json"), []byte(fmt.Sprintf(`{"id":"old","format_version":%d,"transcript_seq":%d}`, tc.version, tc.count)), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "transcript.jsonl"), []byte(tc.record), 0600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		_, err := Run(t.Context(), []string{"session", "export", "old"}, &out)
		if tc.want == "" {
			if err != nil || out.String() != "[]\n" {
				t.Fatalf("empty export = %q, %v", out.String(), err)
			}
		} else if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("want %s, got %v", tc.want, err)
		}
	}
	for _, args := range [][]string{{"session", "export", "../old"}, {"session", "export"}, {"session", "export", "old", "extra"}} {
		if handled, err := Run(t.Context(), args, &bytes.Buffer{}); !handled || err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestExportV3CommittedSlotWithoutJournalWatermark(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".nekocode", "sessions", "old")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	slot := []byte(`[{"role":"user","source":"user","content":"question"},{"role":"tool","content":"private"},{"role":"assistant","content":"answer"}]`)
	manifest := fmt.Sprintf(`{"id":"old","format_version":3,"messages":{"slot":1,"count":3,"sha256":"%x"}}`, sha256.Sum256(slot))
	for k, v := range map[string]string{"session.json": manifest, "messages.1.json": string(slot), "transcript.jsonl": `{"seq":1,"message":{"role":"assistant","content":"uncommitted"}}`} {
		if err := os.WriteFile(filepath.Join(dir, k), []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	_, err := Run(t.Context(), []string{"session", "export", "old"}, &out)
	var got []struct {
		Sequence      int
		Role, Content string
	}
	if err != nil || json.Unmarshal(out.Bytes(), &got) != nil || len(got) != 2 || got[0].Sequence != 1 || got[0].Content != "question" || got[1].Sequence != 3 || got[1].Content != "answer" {
		t.Fatalf("slot export %s, %v", out.Bytes(), err)
	}
	if err := os.WriteFile(filepath.Join(dir, "messages.1.json"), []byte("[]"), 0600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if _, err := Run(t.Context(), []string{"session", "export", "old"}, &out); err == nil {
		t.Fatal("export accepted damaged committed slot")
	}
	for _, count := range []int{1, 0} {
		manifest := fmt.Sprintf(`{"id":"old","format_version":3,"messages":{"slot":1,"count":%d,"sha256":"%x"}}`, count, sha256.Sum256([]byte("[]")))
		if err := os.WriteFile(filepath.Join(dir, "session.json"), []byte(manifest), 0600); err != nil {
			t.Fatal(err)
		}
		out.Reset()
		_, err := Run(t.Context(), []string{"session", "export", "old"}, &out)
		if count == 1 && (err == nil || !strings.Contains(err.Error(), "count mismatch")) {
			t.Fatalf("expected message count mismatch, got %v", err)
		}
		if count == 0 && (err != nil || out.String() != "[]\n") {
			t.Fatalf("empty committed slot exported %q, %v", out.String(), err)
		}
	}
	slot = []byte(`[{"content":"missing role"}]`)
	manifest = fmt.Sprintf(`{"id":"old","format_version":3,"messages":{"slot":1,"count":1,"sha256":"%x"}}`, sha256.Sum256(slot))
	for name, data := range map[string]string{"session.json": manifest, "messages.1.json": string(slot)} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Run(t.Context(), []string{"session", "export", "old"}, &out); err == nil {
		t.Fatal("export silently omitted a malformed committed message")
	}
}

type shortExportWriter struct{ remaining int }

func (w *shortExportWriter) Write(p []byte) (int, error) {
	n := min(w.remaining, len(p))
	w.remaining -= n
	return n, nil
}

func TestSessionExportReportsTruncatedJSON(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".nekocode", "sessions", "old")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"session.json":     `{"format_version":4,"id":"old","transcript_seq":1}`,
		"transcript.jsonl": `{"seq":1,"message":{"role":"assistant","content":"answer"}}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"session", "export", "old"}
	var full bytes.Buffer
	if _, err := Run(t.Context(), args, &full); err != nil {
		t.Fatal(err)
	}
	for _, budget := range []int{0, 4, full.Len() - 1} {
		if _, err := Run(t.Context(), args, &shortExportWriter{budget}); !errors.Is(err, io.ErrShortWrite) {
			t.Errorf("byte budget %d: got %v, want a short-write error", budget, err)
		}
	}
}

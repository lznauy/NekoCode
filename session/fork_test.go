package session

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nekocode/internal/attachment"
	"nekocode/protocol"
	"nekocode/provider/types"
)

func TestForkCopiesCompactedHistoryAndOwnedAttachments(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	manager := New(t.TempDir())
	source := manager.Current()
	tools, _ := RoleOutputDir(source.ID, types.RoleIdentity{ID: "reader", Revision: "v1"})
	images, _ := attachment.ImageDir(source.ID)
	for _, dir := range []string{tools, images} {
		if e := os.MkdirAll(dir, 0700); e != nil {
			t.Fatal(e)
		}
	}
	artifact := filepath.Join(tools, "result.txt")
	image := filepath.Join(images, "paste.png")
	for path, data := range map[string]string{artifact: "long tool output", image: "image fixture"} {
		if e := os.WriteFile(path, []byte(data), 0600); e != nil {
			t.Fatal(e)
		}
	}
	source.Transcript = []types.Message{{Role: "user", Content: "old question", Images: []types.MessageImage{{Path: image, MIME: "image/png"}}}, {Role: "tool", Content: "output " + artifact, DeferredContent: artifact, ToolOutput: protocol.ToolOutputArtifact{Path: artifact}}, {Role: "assistant", Content: "answer"}}
	source.Messages = types.CloneMessages(source.Transcript[1:])
	source.Archive = "earlier compacted context: " + artifact
	source.Memory = "attached image " + image
	source.CompactCount = 1
	source.CheckpointTurns = []string{"old-turn"}
	source.CheckpointNext = 2
	source.CompletionTokens = 99
	source.TrackerPrompt = 3000
	source.TrackerNewTokens = 200
	source.CacheHitTokens = 50
	source.LoadedSkills = []string{"check"}
	if e := manager.Save(source); e != nil {
		t.Fatal(e)
	}
	before, e := os.ReadFile(filepath.Join(dir(), source.ID, "session.json"))
	if e != nil {
		t.Fatal(e)
	}
	fork, e := manager.Fork(t.Context(), source.ID)
	if e != nil {
		t.Fatal(e)
	}
	if manager.CurrentID() != source.ID {
		t.Fatal("fork activated before caller was ready")
	}
	if fork.ID == source.ID || fork.ForkedFrom != source.ID || fork.ForkedAtSeq != 3 || !strings.HasPrefix(fork.Archive, "earlier compacted context:") || len(fork.Messages) != 2 || len(fork.Transcript) != 3 {
		t.Fatalf("fork state: %+v", fork)
	}
	if fork.CompletionTokens != 0 || fork.CacheHitTokens != 0 || len(fork.CheckpointTurns) != 0 || fork.CheckpointNext != 0 {
		t.Fatal("inherited counters or file rollback authority")
	}
	if fork.TrackerPrompt != 3000 || fork.TrackerNewTokens != 200 {
		t.Fatalf("fork changed its working-context estimate: baseline=%d delta=%d", fork.TrackerPrompt, fork.TrackerNewTokens)
	}
	after, _ := os.ReadFile(filepath.Join(dir(), source.ID, "session.json"))
	if string(before) != string(after) {
		t.Fatal("source metadata changed")
	}
	if fork.Transcript[0].Images[0].Path == image || fork.Messages[0].ToolOutput.Path == artifact {
		t.Fatal("attachments still owned by source")
	}
	if !strings.Contains(fork.Archive, fork.Messages[0].ToolOutput.Path) || !strings.Contains(fork.Memory, fork.Transcript[0].Images[0].Path) {
		t.Fatal("compacted context retains source-owned paths")
	}
	if !strings.Contains(fork.Messages[0].Content, fork.Messages[0].ToolOutput.Path) || fork.Messages[0].DeferredContent != fork.Messages[0].ToolOutput.Path {
		t.Fatal("rendered reference not remapped")
	}
	if e = manager.Delete(source.ID); e != nil {
		t.Fatal(e)
	}
	if e = attachment.DeleteSession(source.ID); e != nil {
		t.Fatal(e)
	}
	restored, e := manager.Load(fork.ID)
	if e != nil {
		t.Fatal(e)
	}
	for _, path := range []string{restored.Transcript[0].Images[0].Path, restored.Messages[0].ToolOutput.Path} {
		if _, e = os.ReadFile(path); e != nil {
			t.Fatal("branch depends on deleted source", e)
		}
	}
	restored.Messages = append(restored.Messages, types.Message{Role: "user", Content: "branch continuation"})
	restored.Transcript = append(restored.Transcript, types.Message{Role: "user", Content: "branch continuation"})
	if e = manager.Save(restored); e != nil {
		t.Fatal(e)
	}
	loaded, e := manager.Load(restored.ID)
	if e != nil || len(loaded.Transcript) != 4 {
		t.Fatalf("continued branch: %+v %v", loaded, e)
	}
}
func TestForkRejectsEmptyAndCancelled(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := New(t.TempDir())
	s := m.Current()
	// Persist directly because Manager.Save deliberately removes empty sessions.
	if e := s.save(); e != nil {
		t.Fatal(e)
	}
	if _, e := m.Fork(t.Context(), s.ID); e == nil {
		t.Fatal("forked empty session")
	}
	s.Messages = []types.Message{{Role: "user", Content: "hello"}}
	s.Transcript = types.CloneMessages(s.Messages)
	if e := m.Save(s); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, e := m.Fork(ctx, s.ID); e != context.Canceled {
		t.Fatalf("cancel: %v", e)
	}
	if list := m.List(); len(list) != 1 {
		t.Fatalf("unexpected partial fork: %+v", list)
	}
}
func TestForkAttachmentFailureLeavesSourceAndCleansPartialCopy(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := New(t.TempDir())
	s := m.Current()
	images, _ := attachment.ImageDir(s.ID)
	if e := os.MkdirAll(images, 0700); e != nil {
		t.Fatal(e)
	}
	secret := filepath.Join(t.TempDir(), "secret")
	if e := os.WriteFile(secret, []byte("must not copy"), 0600); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(images, "escape.png")
	if e := os.Symlink(secret, path); e != nil {
		t.Skip(e)
	}
	s.Messages = []types.Message{{Role: "user", Content: "question", Images: []types.MessageImage{{Path: path}}}}
	s.Transcript = types.CloneMessages(s.Messages)
	if e := m.Save(s); e != nil {
		t.Fatal(e)
	}
	if _, e := m.Fork(t.Context(), s.ID); e == nil {
		t.Fatal("copied symlink outside owning image directory")
	}
	if m.CurrentID() != s.ID {
		t.Fatal("switched after failed copy")
	}
	entries, e := os.ReadDir(dir())
	if e != nil || len(entries) != 1 {
		t.Fatalf("partial session leaked: %v %v", entries, e)
	}
	entries, e = os.ReadDir(filepath.Dir(images))
	if e != nil || len(entries) != 1 {
		t.Fatalf("partial images leaked: %v %v", entries, e)
	}
	if _, e = m.Load(s.ID); e != nil {
		t.Fatal("source damaged", e)
	}
}

func TestForkFromLazyCompactedSessionPreservesFullHistory(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := New(t.TempDir())
	s := m.Current()
	for i := 0; i < 1000; i++ {
		s.Transcript = append(s.Transcript, types.Message{Role: "user", Content: strings.Repeat("history ", 10)})
	}
	s.Messages = types.CloneMessages(s.Transcript[990:])
	s.Archive = "compacted earlier 990 messages"
	if e := m.Save(s); e != nil {
		t.Fatal(e)
	}
	lazy, e := m.LoadLazy(s.ID)
	if e != nil {
		t.Fatal(e)
	}
	if e = m.Activate(lazy); e != nil {
		t.Fatal(e)
	}
	fork, e := m.Fork(t.Context(), s.ID)
	if e != nil {
		t.Fatal(e)
	}
	if len(fork.Transcript) != 1000 || len(fork.Messages) != 10 || fork.Archive != s.Archive {
		t.Fatal("fork copied only active context or expanded compacted context")
	}
	fork.Messages = append(fork.Messages, types.Message{Role: "user", Content: "new branch message"})
	fork.Transcript = append(fork.Transcript, types.Message{Role: "user", Content: "new branch message"})
	if e = m.Save(fork); e != nil {
		t.Fatal(e)
	}
	original, e := m.Load(s.ID)
	if e != nil || len(original.Transcript) != 1000 {
		t.Fatal("fork append changed source history", e)
	}
}

func TestForkStopsWaitingForLockedSource(t *testing.T) {
	isolateSaveTestHome(t)
	m := New(t.TempDir())
	source := m.Current()
	source.Messages = []types.Message{{Role: "user", Content: "history"}}
	source.Transcript = source.Messages
	if err := m.Save(source); err != nil {
		t.Fatal(err)
	}
	live := m.Current()
	live.TranscriptBase, live.Transcript = 1, nil
	for name, fork := range map[string]func(context.Context) (*Snapshot, error){
		"current": func(ctx context.Context) (*Snapshot, error) { return m.ForkCurrent(ctx, live) },
		"saved":   func(ctx context.Context) (*Snapshot, error) { return m.Fork(ctx, source.ID) },
	} {
		for lock, acquire := range map[string]func() func(){
			"manager": func() func() { m.persistMu.Lock(); return m.persistMu.Unlock },
			"session": func() func() {
				release, err := lockSession(source.ID)
				if err != nil {
					t.Fatal(err)
				}
				return release
			},
		} {
			t.Run(name+"/"+lock, func(t *testing.T) {
				release := acquire()
				defer release()
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
				defer cancel()
				done := make(chan error, 1)
				go func() { _, err := fork(ctx); done <- err }()
				select {
				case err := <-done:
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("fork: %v", err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("fork still waiting for cancelled read")
				}
			})
		}
	}
	if fork, err := m.ForkCurrent(t.Context(), live); err != nil || fork.ForkedFrom != source.ID {
		t.Fatalf("retry: %+v %v", fork, err)
	}
}

func TestForkCopiesEquivalentAttachmentPathsOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := New(t.TempDir())
	source := m.Current()
	images, err := attachment.ImageDir(source.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(images, 0700); err != nil {
		t.Fatal(err)
	}
	image := filepath.Join(images, "sample.png")
	alias := images + string(os.PathSeparator) + "." + string(os.PathSeparator) + "sample.png"
	if err := os.WriteFile(image, []byte("image"), 0600); err != nil {
		t.Fatal(err)
	}
	source.Transcript = []types.Message{{Role: "user", Content: alias, Images: []types.MessageImage{{Path: alias}}}, {Role: "user", Content: image, Images: []types.MessageImage{{Path: image}}}}
	source.Messages = types.CloneMessages(source.Transcript)
	if err := m.Save(source); err != nil {
		t.Fatal(err)
	}
	fork, err := m.Fork(t.Context(), source.ID)
	if err != nil {
		t.Fatal(err)
	}
	target, _ := attachment.ImageDir(fork.ID)
	for _, message := range fork.Transcript {
		if message.Images[0].Path != filepath.Join(target, "sample.png") || message.Content != message.Images[0].Path {
			t.Fatalf("incorrect fork reference: %+v", message)
		}
	}
}

func TestForkKeepsAttachmentTextInItsReplayBlock(t *testing.T) {
	isolateSaveTestHome(t)
	m := New(t.TempDir())
	s := m.Current()
	s.ID = "notes"
	dir, err := attachment.ImageDir(s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "图&.png")
	if err := os.WriteFile(path, []byte("image"), 0600); err != nil {
		t.Fatal(err)
	}
	first, last := "参考 "+path, "第二段"
	s.Transcript = []types.Message{
		{Role: "user", Images: []types.MessageImage{{Path: path}}},
		{Role: "assistant", Content: first + last,
			ReplayBlocks: []types.ReplayBlock{{Type: "text", TextBytes: len(first)}, {Type: "redacted_thinking", Data: "opaque"}, {Type: "text", TextBytes: len(last)}},
		},
	}
	// A path can also straddle a replay boundary. Keep it whole in its
	// original starting block without moving the following commentary.
	split := len(first) - len(filepath.Base(path))
	s.Transcript = append(s.Transcript, types.Message{Role: "assistant", Content: first + last,
		ReplayBlocks: []types.ReplayBlock{{Type: "text", TextBytes: split}, {Type: "redacted_thinking", Data: "opaque"}, {Type: "text", TextBytes: len(first) - split + len(last)}},
	})
	// Older transcripts can leave the final text outside the declared slots.
	s.Transcript = append(s.Transcript, types.Message{Role: "assistant", Content: first + last + path,
		ReplayBlocks: []types.ReplayBlock{{Type: "text", TextBytes: len(first) - len(".png")}, {Type: "text", TextBytes: 1}, {Type: "redacted_thinking", Data: "opaque"}},
	})
	// Quotation marks belong to the surrounding text, even in an image
	// envelope split across a thinking block and two content boundaries.
	encoded, _ := json.Marshal(path)
	s.Transcript = append(s.Transcript, types.Message{Role: "assistant", Content: string(encoded),
		ReplayBlocks: []types.ReplayBlock{{Type: "text", TextBytes: 1}, {Type: "thinking", Data: "opaque"}, {Type: "text", TextBytes: len(encoded) - 2}, {Type: "text", TextBytes: 1}},
	})
	s.Messages = types.CloneMessages(s.Transcript)
	if err := m.Save(s); err != nil {
		t.Fatal(err)
	}
	fork, err := m.Fork(t.Context(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	fork, err = m.Load(fork.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, messages := range [][]types.Message{fork.Messages, fork.Transcript} {
		want := "参考 " + messages[0].Images[0].Path
		for _, reply := range messages[1:3] {
			if reply.Content != want+last || reply.ReplayBlocks[0].TextBytes != len(want) || reply.ReplayBlocks[2].TextBytes != len(last) || reply.ReplayBlocks[1].Data != "opaque" {
				t.Fatalf("forked replay lost text boundary: slots=%+v, want %d bytes before thinking", reply.ReplayBlocks, len(want))
			}
		}
		quoted := messages[4]
		newPath, _ := json.Marshal(messages[0].Images[0].Path)
		b := quoted.ReplayBlocks
		if quoted.Content != string(newPath) || len(b) != 4 || b[0].TextBytes != 1 || b[1].Data != "opaque" || b[2].TextBytes != len(newPath)-2 || b[3].TextBytes != 1 {
			t.Fatalf("quoted image path moved across replay slots: %+v", b)
		}
		tail := messages[3]
		if tail.Content != want+last+messages[0].Images[0].Path || tail.ReplayBlocks[0].TextBytes != len(want) ||
			tail.ReplayBlocks[1].TextBytes != 0 || tail.ReplayBlocks[2].Data != "opaque" {
			t.Fatalf("forked replay lost trailing text or slot ownership: %+v", tail)
		}
	}
}

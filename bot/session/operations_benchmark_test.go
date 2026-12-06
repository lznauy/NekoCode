package session

import (
	"fmt"
	"strings"
	"testing"

	"nekocode/bot/provider/types"
	"nekocode/util/attachment"
)

func BenchmarkListSubagents(b *testing.B) {
	for _, count := range []int{100, 1000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			b.Setenv("HOME", b.TempDir())
			root, err := subagentRoot("parent")
			if err != nil {
				b.Fatal(err)
			}
			for i := 0; i < count; i++ {
				s := newSnapshot("/workspace")
				s.ID = fmt.Sprintf("task-%04d", i)
				s.Subagent = &SubagentMetadata{ParentSessionID: "parent", Profile: "explore", Status: "completed", Prompt: "inspect", Result: "done"}
				if err := s.saveAt(root); err != nil {
					b.Fatal(err)
				}
				task := SubagentSession{root: root, snapshot: s}
				task.writeProjection()
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				items, err := ListSubagents("parent")
				if err != nil || len(items) != count || items[0].Result != "done" {
					b.Fatalf("items=%d err=%v", len(items), err)
				}
			}
		})
	}
}

func BenchmarkForkHistory(b *testing.B) {
	for _, count := range []int{1000, 10000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			b.Setenv("HOME", b.TempDir())
			m := New(b.TempDir())
			s := m.Current()
			content := strings.Repeat("history content ", 64)
			for i := 0; i < count; i++ {
				s.Transcript = append(s.Transcript, types.Message{Role: "user", Content: content})
			}
			s.Messages = types.CloneMessages(s.Transcript[count-10:])
			if err := m.Save(s); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				fork, err := m.Fork(b.Context(), s.ID)
				if err != nil || len(fork.Transcript) != count {
					b.Fatalf("fork failed: %v", err)
				}
				b.StopTimer()
				if err := m.Delete(fork.ID); err != nil {
					b.Fatal(err)
				}
				if err := attachment.DeleteSession(fork.ID); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
			}
		})
	}
}

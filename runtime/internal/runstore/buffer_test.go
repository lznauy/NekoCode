package runstore

import (
	"fmt"
	"strings"
	"testing"

	"nekocode/runtime/internal/core"
)

func TestTextSnapshotsSurviveReplacementAndFurtherDeltas(t *testing.T) {
	s := NewRunStore(1)
	record := func(typ core.EventType, payload any) {
		s.Record(core.Event{RunID: "run_1", Type: typ, Payload: payload})
	}
	record(core.EventAssistantDelta, core.DeltaPayload{Delta: "preview"})
	record(core.EventReasoningDelta, core.DeltaPayload{Delta: "reason"})
	first, _ := s.Lookup("")
	record(core.EventSystemMessage, core.MessagePayload{Content: "notice"})
	record(core.EventAssistantDelta, core.DeltaPayload{Delta: "more preview"})
	record(core.EventAssistantMessage, core.MessagePayload{Content: "answer"})
	second, _ := s.Lookup("")
	if second.Output != "answer\nnotice" {
		t.Fatalf("canonical output = %q", second.Output)
	}
	record(core.EventAssistantDelta, core.DeltaPayload{Delta: "discard"})
	record(core.EventAssistantReset, nil)
	record(core.EventReasoningDelta, core.DeltaPayload{Delta: " more"})
	record(core.EventAssistantDelta, core.DeltaPayload{Delta: " tail"})
	third, _ := s.Lookup("")
	if third.Output != "answer\nnotice tail" || third.Reasoning != "reason more" {
		t.Fatalf("live snapshot = %+v", third)
	}
	record(core.EventRunDone, core.RunResult{Output: "final"})
	final, _ := s.Lookup("")
	if final.Output != "final" {
		t.Fatalf("final output = %q", final.Output)
	}
	if first.Output != "preview" || first.Reasoning != "reason" || second.Output != "answer\nnotice" || third.Output != "answer\nnotice tail" {
		t.Fatal("previous snapshots were mutated")
	}
}

func TestRestoredTextSurvivesLateDeltas(t *testing.T) {
	store := NewRunStore(1)
	store.CacheRestored(core.RunSnapshot{ID: "r", Status: core.RunDone, Output: "answer", Reasoning: "first"}, "v1")
	before, _ := store.Lookup("r")
	for _, kind := range []core.EventType{core.EventReasoningDelta, core.EventAssistantDelta} {
		store.Record(core.Event{RunID: "r", Type: kind, Payload: core.DeltaPayload{Delta: " more"}})
	}
	after, _ := store.Lookup("r")
	if after.Output != "answer more" || after.Reasoning != "first more" || before.Output != "answer" || before.Reasoning != "first" {
		t.Fatalf("restored text: before=%q/%q after=%q/%q", before.Output, before.Reasoning, after.Output, after.Reasoning)
	}
}

func BenchmarkStreamText(b *testing.B) {
	for _, n := range []int{1024, 4096, 16384} {
		b.Run(fmt.Sprintf("%d_chunks", n), func(b *testing.B) {
			ev := core.Event{RunID: "run_1", Type: core.EventAssistantDelta, Payload: core.DeltaPayload{Delta: strings.Repeat("x", 16)}}
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				s := NewRunStore(1)
				for j := 0; j < n; j++ {
					s.Record(ev)
				}
				snap, _ := s.Lookup("")
				if len(snap.Output) != 16*n {
					b.Fatal("incomplete output")
				}
			}
		})
	}
}

func TestCanonicalOutputSurvivesLaterAppendAndReset(t *testing.T) {
	store := NewRunStore(1)
	record := func(typ core.EventType, payload any) {
		store.Record(core.Event{RunID: "run_1", Type: typ, Payload: payload})
	}
	record(core.EventRunDone, core.RunResult{Output: "canonical"})
	before, _ := store.Lookup("")
	record(core.EventSystemMessage, core.MessagePayload{Content: "notice"})
	record(core.EventAssistantDelta, core.DeltaPayload{Delta: "discard"})
	record(core.EventAssistantReset, nil)
	after, _ := store.Lookup("")
	if before.Output != "canonical" || after.Output != "canonical\nnotice" {
		t.Fatalf("canonical output was overwritten: before=%q after=%q", before.Output, after.Output)
	}
	record(core.EventAssistantMessage, core.MessagePayload{Content: " more"})
	last, _ := store.Lookup("")
	if last.Output != "canonical\nnotice more" || after.Output != "canonical\nnotice" {
		t.Fatal("append mutated an earlier snapshot")
	}
}

func BenchmarkCanonicalOutput(b *testing.B) {
	ev := core.Event{RunID: "run_1", Type: core.EventRunDone, Payload: core.RunResult{Output: strings.Repeat("x", 64*1024)}}
	store := NewRunStore(1)
	b.ReportAllocs()
	b.ResetTimer()
	for j := 0; j < b.N; j++ {
		store.Record(ev)
	}
}

// A phase update does not change any of the previous tools' approvals.
func BenchmarkRunStoreTaskPhase(b *testing.B) {
	for _, count := range []int{0, 32, 128} {
		b.Run(fmt.Sprintf("approvals=%d", count), func(b *testing.B) {
			s := NewRunStore(1)
			const id = "task_worker"
			args := map[string]any{"path": "folder/main.go", "context": strings.Repeat("x", 256)}
			for i := range count {
				s.Record(core.Event{RunID: id, Type: core.EventApprovalResolved, Payload: core.ApprovalView{ID: fmt.Sprint(i), SubAgentID: "worker", AttemptID: "current", Status: core.ApprovalApproved, Args: args}})
			}
			worker := core.SubAgentPayload{ID: "worker", AttemptID: "current", AttemptSeq: 1, Status: "running"}
			s.Record(core.Event{RunID: id, Type: core.EventSubAgentStarted, Payload: worker})
			worker.Phase = "checking files"
			update := core.Event{RunID: id, Type: core.EventSubAgentUpdated, Payload: worker}
			b.ReportAllocs()
			for b.Loop() {
				s.Record(update)
			}
			view, ok := s.Lookup(id)
			if !ok || len(view.Approvals) != count || len(view.SubAgents) != 1 || view.SubAgents[0].Phase != worker.Phase {
				b.Fatal("lost task update")
			}
		})
	}
}

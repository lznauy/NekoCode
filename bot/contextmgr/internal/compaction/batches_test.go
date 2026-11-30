package compaction

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"nekocode/bot/provider/types"
)

func summaryTestHistory(old string) []types.Message {
	history := []types.Message{{Role: "user", Content: old}, {Role: "assistant", Content: "old reply"}}
	for i := 0; i < 3; i++ {
		history = append(history, types.Message{Role: "user", Content: fmt.Sprintf("recent %d", i)}, types.Message{Role: "assistant", Content: "recent reply"})
	}
	return history
}

func TestSummaryBatchesCoverFullSourceAndArchive(t *testing.T) {
	source := types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "call", Function: types.FunctionCall{Name: "shell", Arguments: strings.Repeat("参数\\\"\n", 6000) + "TAIL"}}}}
	archive := strings.Repeat("old archive ", 1500) + "ARCHIVE_TAIL"
	rc := New(nil, 80)
	rc.ModelWindow = 16000
	batches, err := rc.planSummaryBatches([]types.Message{source}, archive)
	if err != nil {
		t.Fatal(err)
	}
	if len(batches) < 2 || len(batches) > MaxSummaryCalls {
		t.Fatalf("batches = %d", len(batches))
	}
	var reconstructed []string
	current := ""
	lastID, part := "", 0
	for _, batch := range batches {
		if _, err := PrepareRequest(batch.messages, strings.Repeat("s", rc.summaryOutput()*4), rc.ModelWindow, nil); err != nil {
			t.Fatal("reserved carry does not fit", err)
		}
		for _, msg := range batch.messages {
			var fragment struct {
				Source string `json:"source_sha256"`
				Part   int    `json:"part"`
				Final  bool   `json:"final"`
				Data   string `json:"data"`
			}
			if json.Unmarshal([]byte(msg.Content), &fragment) == nil && fragment.Source != "" {
				if lastID != fragment.Source {
					if current != "" {
						t.Fatal("source changed before final fragment")
					}
					lastID, part = fragment.Source, 0
				}
				part++
				if fragment.Part != part {
					t.Fatal("fragment sequence gap")
				}
				current += fragment.Data
				if fragment.Final {
					reconstructed = append(reconstructed, current)
					current = ""
				}
			} else {
				reconstructed = append(reconstructed, formatSummaryMessages([]types.Message{msg}))
			}
		}
	}
	want := []string{formatSummaryMessages([]types.Message{{Role: "archive", Content: archive}}), formatSummaryMessages([]types.Message{source})}
	if current != "" || !reflect.DeepEqual(reconstructed, want) {
		t.Fatal("source fragments did not reconstruct exact ordered records")
	}
	calls := 0
	_, err = rc.summarizeBatches([]types.Message{source}, archive, func(messages []types.Message, prev string) (string, error) {
		if calls > 0 && prev != fmt.Sprintf("batch %d", calls) {
			t.Fatalf("previous batch missing: %q", prev)
		}
		calls++
		return fmt.Sprintf("<summary>batch %d</summary>", calls), nil
	})
	if err != nil || calls != len(batches) {
		t.Fatalf("batch execution = %d, %v", calls, err)
	}
}

func TestSummaryBatchLimitPreflightDoesNotCallModel(t *testing.T) {
	calls := 0
	rc := New(func([]types.Message, string) (string, error) { calls++; return "<summary>ok</summary>", nil }, 80)
	rc.ModelWindow = 16000
	_, _, _, err := rc.Summarize(summaryTestHistory(strings.Repeat("data ", 100000)), "", 64000, nil, nil)
	if err == nil || calls != 0 || !strings.Contains(err.Error(), "8") {
		t.Fatalf("preflight = calls %d, error %v", calls, err)
	}
}

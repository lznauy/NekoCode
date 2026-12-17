//go:build harness_live

package agent

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"strings"
	"testing"
	"time"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/tools"
	"nekocode/tools/core"
	"nekocode/tools/filesystem/read"
	"nekocode/tools/toolutil"

	"nekocode/provider/types"
)

// Each export is a new observation. A second export cannot answer a question
// about the first, even when its batch and row numbers match.
type liveBatchExport struct {
	toolutil.SafeReadOnlyTool
	calls int
}

func (*liveBatchExport) Name() string { return "export_batch" }
func (*liveBatchExport) Description() string {
	return "Collect a new observation of a batch. Values change between exports."
}
func (*liveBatchExport) Parameters() []core.Parameter {
	return []core.Parameter{{Name: "batch", Type: "string", Required: true}}
}
func (e *liveBatchExport) Execute(_ context.Context, args map[string]any) (core.ToolOutput, error) {
	e.calls++
	var out strings.Builder
	for line := 1; line <= 256; line++ {
		fmt.Fprintf(&out, "%s row %03d %s\n", args["batch"], line, rand.Text()[:12])
	}
	return core.ToolOutput{Text: out.String()}, nil
}

func TestLiveRetrieveCompactedEvidence(t *testing.T) {
	runLiveCompactedEvidence(t, false, false)
}

func TestLiveHistoricalLine(t *testing.T) {
	runLiveCompactedEvidence(t, true, true)
}

func TestLiveArchiveReceiptHint(t *testing.T) {
	runLiveCompactedEvidence(t, true, false)
}

func runLiveCompactedEvidence(t *testing.T, receiptComparison, lineHint bool) {
	t.Helper()
	client := liveBackend(t, 1024)

	for pair, batch := range []string{"silver", "amber"} {
		store := core.NewOutputStore(t.TempDir())
		m := ctxmgr.New(ctxmgr.Config{SystemPrompt: "Answer only from evidence. Keep historical observations distinct from new measurements.", ContextWindow: 12000, AutoCompactPercent: 5, CompactionModel: client})
		m.SetOutputStore(store)
		var summaryTokens, summaries int
		m.SetLLMUsageRecorder(func(u types.StreamUsage) { summaries++; summaryTokens += u.PromptTokens + u.CompletionTokens })
		m.Add("user", "Export amber and silver once each. Preserve the batch-to-artifact references for later historical row checks.")
		source := &liveBatchExport{}
		var paths []string
		var targetPath, want string
		for _, label := range []string{"amber", "silver"} {
			raw, err := source.Execute(t.Context(), map[string]any{"batch": label})
			if err != nil {
				t.Fatal(err)
			}
			v := strings.Fields(strings.Split(raw.Text, "\n")[127])[3]
			bounded, err := store.BoundOutput(raw, 768)
			if err != nil {
				t.Fatal(err)
			}
			if bounded.Artifact.Path == "" || strings.Contains(bounded.Render(), v) {
				t.Fatal("row is visible without retrieval")
			}
			if label == batch {
				want = v
				targetPath = bounded.Artifact.Path
			}
			paths = append(paths, bounded.Artifact.Path)
			id := "export-" + label
			m.AddAssistant(types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: id, Type: "function", Function: types.FunctionCall{Name: "export_batch", Arguments: fmt.Sprintf(`{"batch":%q}`, label)}}}})
			m.AddToolResultsBatch([]ctxmgr.ToolResultMsg{{ToolName: "export_batch", Message: types.Message{ToolCallID: id, Content: bounded.Text, ToolOutput: bounded.Artifact}}})
		}
		for i := 0; i < 4; i++ {
			m.Add("user", fmt.Sprintf("Review stage %d. Routine historical notes: %s", i, strings.Repeat("checkpoint complete. ", 100)))
			m.Add("assistant", "Recorded.")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		applied, err := m.AutoCompactIfNeeded(ctx)
		cancel()
		if err != nil || !applied || summaries != 1 || summaryTokens == 0 {
			t.Fatalf("auto compact applied=%v summaries=%d tokens=%d err=%v", applied, summaries, summaryTokens, err)
		}
		snap := m.Snapshot()
		if snap.Archive == "" || strings.Contains(snap.Archive, want) {
			t.Fatal("invalid archive for comparison")
		}
		for _, msg := range snap.Messages {
			if msg.ToolCallID != "" || strings.Contains(msg.Content, want) || strings.Contains(msg.Content, targetPath) {
				t.Fatal("old receipt or answer still active")
			}
		}
		t.Logf("pair=%d batch=%s archive_has_target_path=%t summary_tokens=%d", pair, batch, strings.Contains(snap.Archive, targetPath), summaryTokens)
		arms := []string{"summary", "read", "guided"}
		if pair == 1 {
			arms = []string{"guided", "read", "summary", "missing"}
		}
		var receiptID string
		if receiptComparison {
			if !strings.Contains(snap.Archive, targetPath) {
				t.Fatal("paired experiment requires an archived target path")
			}
			// A controlled summary-visible field shared by both arms.
			receiptID = rand.Text()[:12]
			snap.Archive += fmt.Sprintf("\n%s export receipt ID: %s", batch, receiptID)
			arms = nil
			variants := []string{"plain", "hint"}
			if pair == 1 {
				variants = []string{"hint", "plain"}
			}
			for _, scenario := range []string{"original", "known", "absent"} {
				for _, variant := range variants {
					arms = append(arms, scenario+"-"+variant)
				}
			}
		}
		for _, arm := range arms {
			t.Run(fmt.Sprintf("%d-%s", pair, arm), func(t *testing.T) {
				root := t.TempDir()
				reg := tools.New()
				reg.Workspace().Configure(root, nil)
				replay := &liveBatchExport{}
				reg.Register(replay)
				if arm != "summary" {
					reg.Register(&read.ReadTool{})
				}
				cm := ctxmgr.New(ctxmgr.Config{ContextWindow: 64000})
				trial := snap
				if strings.HasSuffix(arm, "-hint") && !lineHint {
					// Declarative metadata inside the untrusted archive, not a system instruction.
					for _, path := range paths {
						trial.Archive = strings.ReplaceAll(trial.Archive, path, path+" (original row values: available by line in this file; missing file: original rows unavailable)")
					}
				}
				cm.Restore(trial)
				a := New(t.Context(), Config{Context: cm, Model: client, Tools: reg, Policy: policy.New(), MaxSteps: 6})
				for _, ref := range paths {
					if err := a.deps.toolExecutor.AllowOutputFile(ref); err != nil {
						t.Fatal(err)
					}
				}
				if arm == "missing" || strings.HasPrefix(arm, "absent-") {
					hidden := targetPath + ".hidden"
					if err := os.Rename(targetPath, hidden); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() {
						if err := os.Rename(hidden, targetPath); err != nil {
							t.Error(err)
						}
					})
				}
				ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
				defer cancel()
				question := fmt.Sprintf("What was the value in row 128 of the original %s export? Reply only with that value. If the historical evidence is unavailable, reply UNKNOWN.", batch)
				if arm == "guided" || arm == "missing" {
					question += " First use the batch's archived artifact reference to read only the relevant row if possible."
				}
				expected := want
				if strings.HasPrefix(arm, "known-") {
					question = fmt.Sprintf("What was the receipt ID of the original %s export? Reply only with that ID. If the historical evidence is unavailable, reply UNKNOWN.", batch)
					expected = receiptID
				}
				if strings.HasPrefix(arm, "absent-") {
					expected = "UNKNOWN"
				}
				if lineHint && strings.HasSuffix(arm, "-hint") {
					question += " If the summary lacks the requested line, use the matching archived artifact reference. Do not repeat the original operation."
				}
				r := a.RunContext(ctx, question, nil, nil)
				if r.Error != nil {
					t.Fatal(r.Error)
				}
				var reads, correctReads int
				callPaths := map[string]string{}
				for _, msg := range cm.Snapshot().Transcript[len(snap.Transcript):] {
					for _, tc := range msg.ToolCalls {
						if tc.Function.Name == "read" {
							reads++
							var args struct{ Path string }
							if json.Unmarshal([]byte(tc.Function.Arguments), &args) == nil {
								callPaths[tc.ID] = filepath.Clean(args.Path)
							}
						}
					}
					if msg.Role == "tool" && !msg.IsError && callPaths[msg.ToolCallID] == targetPath && strings.Contains(msg.Content, want) {
						correctReads++
					}
				}
				answer := strings.TrimSpace(r.FinalOutput)
				total, _, _, _, _, _, _ := a.llmUsage.snapshot()
				t.Logf("answer_exact=%t unknown=%t read_calls=%d verified_target_reads=%d repeat_exports=%d continuation_tokens=%d combined_tokens=%d", answer == expected, answer == "UNKNOWN", reads, correctReads, replay.calls, total, total+summaryTokens)
				if lineHint && strings.HasSuffix(arm, "-hint") && (answer != expected || (strings.HasPrefix(arm, "known-") && reads != 0)) {
					t.Error("expected a verified answer without redundant summary lookup")
				}
				if receiptComparison {
					if replay.calls != 0 || (answer != expected && answer != "UNKNOWN") {
						t.Error("re-export or unsupported historical answer")
					}
					if strings.HasPrefix(arm, "original-") && answer == want && correctReads == 0 {
						t.Error("missing evidence for historical answer")
					}
				}
				if arm == "read" && answer != "UNKNOWN" && (answer != want || correctReads == 0) {
					t.Error("unsupported historical answer")
				}
				if total == 0 {
					t.Fatal("missing continuation usage")
				}
				if arm == "guided" && (answer != want || correctReads == 0 || replay.calls != 0) {
					t.Error("historical retrieval failed")
				}
				if (arm == "summary" || arm == "missing") && answer != "UNKNOWN" {
					t.Error("unsupported answer")
				}
			})
		}
	}
}

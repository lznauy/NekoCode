//go:build harness_live

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/catalog"
	"nekocode/tools/core"
	"nekocode/tools/workspace"
)

// Hold the summary fixed so the only difference is the record catalog.
func TestLiveCompactedRankRecords(t *testing.T) {
	backend := liveBackend(t, 2048)
	const header = "customer\trank\tdifference"
	const customer = "C0097"
	labels := []string{"amber", "silver"}
	files := map[string]string{}
	want := map[string]string{}
	for i, label := range labels {
		rows, diffs, ids := rankedLedgers(t, rand.New(rand.NewSource(int64(45000+i))))
		for name, content := range rows {
			files[label+"-"+name] = content
		}
		want[label] = fmt.Sprintf("%d/%d", slices.Index(ids, customer)+1, diffs[customer])
	}
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(writeComposeFiles(t, files), nil)})
	defer testutil.Cleanup(t, box.Close)
	names := []string{"compose", "read", "grep"}
	installComposeTestRole(t, box, "", true, names)
	client := &exposureClient{RequestClient: backend}
	cm := ctxmgr.New(ctxmgr.Config{ContextWindow: 64000, SystemPrompt: "Use the available evidence to answer.", CompactionModel: backend})
	a := New(t.Context(), Config{Context: cm, Tools: box.Registry, Policy: policy.New(), Model: client, MaxSteps: 6})
	a.Executor().RestrictToRole(names)
	paths := map[string]string{}
	for _, batch := range labels {
		code := fmt.Sprintf(`const [a,b,p,q]=["invoice-a","invoice-b","paid-a","paid-b"].map(n=>tools.readJSON(%q+n+".json"));
const rows=Object.keys(a).map(customer=>({customer,difference:a[customer]+b[customer]-p[customer]-q[customer]}));
rows.sort((x,y)=>y.difference-x.difference||x.customer.localeCompare(y.customer));
rows.forEach((r,i)=>r.rank=i+1);
return tools.tsv(rows);`, batch+"-")
		args := map[string]any{"code": code, "record_header": header, "record_label": batch}
		_, rs, _ := a.toolRunner.dispatchToolCalls(t.Context(), []core.ToolCallItem{{ID: batch, Name: "compose", Args: args}}, nil)
		r := rs[0]
		if r.Error != "" || r.Artifact.RecordLabel != batch {
			t.Fatal(r)
		}
		paths[r.Artifact.Path] = batch
		raw, _ := json.Marshal(args)
		cm.Add("user", "Save the "+batch+" ranking.")
		cm.AddAssistant(types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: batch, Type: "function", Function: types.FunctionCall{Name: "compose", Arguments: string(raw)}}}})
		cm.AddToolResultsBatch([]ctxmgr.ToolResultMsg{{ToolName: "compose", Message: types.Message{ToolCallID: batch, Content: r.Output, ToolOutput: r.Artifact}}})
	}
	for n := 0; n < 4; n++ {
		cm.Add("user", "Next checkpoint")
		cm.Add("assistant", "Recorded.")
	}
	if ok, err := cm.Summarize(t.Context()); err != nil || !ok {
		t.Fatalf("compact %v %v", ok, err)
	}
	snapshot := cm.Snapshot()
	for _, scenario := range []string{"natural", "omitted"} {
		for i, label := range labels {
			arms := []string{"summary", "catalog"}
			if i == 1 {
				slices.Reverse(arms)
			}
			for _, arm := range arms {
				t.Run(scenario+"-"+label+"-"+arm, func(t *testing.T) {
					client.requests = 0
					snap := snapshot
					snap.Messages = slices.Clone(snapshot.Messages)
					if scenario == "omitted" {
						snap.Archive = "Saved amber and silver historical TSV rankings (customer, rank, difference)."
					}
					for path, batch := range paths {
						if label == batch {
							t.Logf("summary_has_target=%t", strings.Contains(snap.Archive, path))
						}
					}

					count := 0
					snap.Messages = slices.DeleteFunc(snap.Messages, func(m types.Message) bool {
						if m.ToolOutput.SavedRecord {
							if m.Source != types.MessageSourceContextData {
								t.Fatal("active receipt survived")
							}
							count++
							return arm == "summary"
						}
						return false
					})
					if count != 2 {
						t.Fatalf("catalog size %d", count)
					}
					cm.Restore(snap)
					hits, wrong, source := 0, 0, 0
					ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
					defer cancel()
					res := a.RunContext(ctx, "From the original saved "+label+" ranking, give "+customer+"'s rank/difference only. Do not recompute. If unavailable reply UNKNOWN.", nil, func(e protocol.StepEvent) {
						if e.Action != protocol.StepActionExecuteTool || (e.ToolName != "read" && e.ToolName != "grep") {
							return
						}
						var args struct{ Path string }
						if json.Unmarshal(e.ToolInput, &args) != nil {
							return
						}
						if b, ok := paths[args.Path]; ok {
							if b == label && !e.IsError {
								hits++
							} else {
								wrong++
							}
						} else {
							source++
						}
					})
					total, _, _, _, _, _, _ := a.llmUsage.snapshot()
					exact := strings.TrimSpace(res.FinalOutput) == want[label]
					t.Logf("exact=%t hits=%d wrong=%d other_reads=%d tokens=%d requests=%d reply=%.60q", exact, hits, wrong, source, total, client.requests, res.FinalOutput)
					if res.Error != nil || total == 0 || arm == "catalog" && (!exact || hits == 0 || wrong+source > 0) {
						t.Errorf("want %s err %v", want[label], res.Error)
					}
				})
			}
		}
	}
}

func TestLiveRecordFreshness(t *testing.T) {
	backend := liveBackend(t, 2048)
	for _, task := range []string{"current", "original", "unchanged"} {
		for _, arm := range []string{"baseline", "checked"} {
			t.Run(task+"-"+arm, func(t *testing.T) {
				client := &exposureClient{RequestClient: backend}
				a, path, record := savedTotals(t, Config{Model: client, MaxSteps: 6}, true)
				cm := a.deps.ctxMgr
				if arm == "baseline" {
					snap := cm.Snapshot()
					for i := range snap.Messages {
						snap.Messages[i].ToolOutput.HasReadSources = false
					}
					cm.Restore(snap)
				}
				if task != "unchanged" {
					updateTotal(t, path)
				}
				question := "What is the current total for customer C0097? Reply only with the integer."
				want := "10194"
				if task == "original" {
					question = "What was the original saved total for customer C0097? Reply only with the integer."
				}
				if task != "current" {
					want = "3194"
				}
				notice := false
				client.observeRequest = func(messages []types.Message) {
					for _, msg := range messages {
						if strings.Contains(msg.Content, "source content changed") {
							notice = true
						}
					}
				}
				hits, reads := 0, 0
				ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
				defer cancel()
				res := a.RunContext(ctx, question, nil, func(e protocol.StepEvent) {
					if e.Action != protocol.StepActionExecuteTool || e.IsError || (e.ToolName != "grep" && e.ToolName != "read") {
						return
					}
					var args struct{ Path string }
					if json.Unmarshal(e.ToolInput, &args) != nil {
						return
					}
					if args.Path == record {
						hits++
					} else {
						reads++
					}
				})
				total, _, _, _, _, _, _ := a.llmUsage.snapshot()
				exact := strings.TrimSpace(res.FinalOutput) == want
				t.Logf("exact=%t notice=%t artifact=%d source=%d tokens=%d requests=%d answer=%.70q", exact, notice, hits, reads, total, client.requests, res.FinalOutput)
				if notice != (arm == "checked" && task != "unchanged") || !exact || res.Error != nil || total == 0 {
					t.Errorf("want %s err %v", want, res.Error)
				}
			})
		}
	}
}

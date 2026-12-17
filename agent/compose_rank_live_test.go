//go:build harness_live

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strconv"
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

// Replay a complete past calculation; only the follow-up is model-generated and metered.
func TestLiveComposeComputedRank(t *testing.T) {
	backend := liveBackend(t, 2048)
	const program = `const [i,j,p,q]=["invoice-a","invoice-b","paid-a","paid-b"].map(n=>tools.readJSON(n+".json"));
const rows=Object.keys(i).map(id=>({id,gap:i[id]+j[id]-p[id]-q[id]}));
rows.sort((a,b)=>b.gap-a.gap || a.id.localeCompare(b.id));
return rows.map((r,k)=>"customer="+r.id+" rank="+(k+1)+" difference="+r.gap).join("\n");`
	for seed := 0; seed < 4; seed++ {
		rng := rand.New(rand.NewSource(int64(31900 + seed)))
		files, diffs, ids := rankedLedgers(t, rng)
		rank := 55 + rng.Intn(50)
		id := ids[rank-1]
		want := fmt.Sprintf("%d/%d", rank, diffs[id])
		arms := []string{"preview", "saved", "guided"}
		arms = append(slices.Clone(arms[seed%3:]), arms[:seed%3]...)
		if seed%2 == 1 {
			slices.Reverse(arms)
		}
		for _, arm := range arms {
			t.Run(fmt.Sprintf("%d-%s", seed, arm), func(t *testing.T) {
				box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(writeComposeFiles(t, files), nil)})
				defer testutil.Cleanup(t, box.Close)
				client := &exposureClient{RequestClient: backend}
				cm := ctxmgr.New(ctxmgr.Config{ContextWindow: 64000, SystemPrompt: "Use the available evidence to answer."})
				a := New(t.Context(), Config{Context: cm, Tools: box.Registry, Policy: policy.New(), Model: client, MaxSteps: 8})
				a.Executor().RestrictToRole([]string{"read", "grep", "compose"})
				args := map[string]any{"code": program}
				if arm != "preview" {
					args["save_result"] = true
				}
				_, rs, _ := a.toolRunner.dispatchToolCalls(t.Context(), []core.ToolCallItem{{ID: "rank", Name: "compose", Args: args}}, nil)
				call := rs[0]
				client.artifactPath = call.Artifact.Path
				report := call.Output
				if arm == "saved" {
					// Replay the original read-only receipt for the baseline.
					report = strings.Replace(report, "For a follow-up by key, use grep with the key as pattern and the Full result file as path.", "Read the referenced result for omitted text.", 1)
				}
				if arm == "preview" {
					report = "Error: " + call.Error
				}
				if len(call.Evidence.Children) != 4 || (arm != "preview" && (call.Artifact.Path == "" || call.Error != "")) || (arm == "preview" && !strings.Contains(call.Error, "middle omitted")) || strings.Contains(report, "customer="+id+" ") {
					t.Fatalf("invalid replay: %.800s", report)
				}
				if arm != "preview" {
					data, err := os.ReadFile(call.Artifact.Path)
					if err != nil || !slices.Contains(strings.Split(string(data), "\n"), fmt.Sprintf("customer=%s rank=%d difference=%d", id, rank, diffs[id])) {
						t.Fatal("saved ranking disagrees with oracle", err)
					}
				}
				encoded, err := json.Marshal(args)
				if err != nil {
					t.Fatal(err)
				}
				cm.Add("user", "Create a customer ranking from the four ledgers. Difference is total invoiced minus total paid. Sort by descending difference, breaking ties by ascending customer ID.")
				cm.AddAssistant(types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "rank", Type: "function", Function: types.FunctionCall{Name: "compose", Arguments: string(encoded)}}}})
				cm.AddToolResultsBatch([]ctxmgr.ToolResultMsg{{ToolName: "compose", Message: types.Message{ToolCallID: "rank", Content: report, IsError: call.Error != "", ToolOutput: call.Artifact}}})
				prior := map[string]bool{}
				for _, c := range call.Evidence.Children {
					for _, r := range c.Executions {
						prior[r.ArgumentsHash] = true
					}
				}
				repeated, directArtifact, lookups := 0, 0, 0
				seen := map[string]bool{}
				count := func(rs []protocol.ExecutionReceipt) {
					for _, r := range rs {
						if !seen[r.ID] && (r.Tool == "read" || r.Tool == "grep") {
							seen[r.ID] = true
							lookups++
							if prior[r.ArgumentsHash] {
								repeated++
							}
						}
					}
				}
				ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
				defer cancel()
				res := a.RunContext(ctx, "For customer "+id+", what are the rank and signed difference in that ranking? Reply with rank/difference only (no plus sign for positive numbers).", nil, func(e protocol.StepEvent) {
					if e.Action != protocol.StepActionExecuteTool {
						return
					}
					count(e.Evidence.Executions)
					for _, child := range e.Evidence.Children {
						count(child.Executions)
					}
					if call.Artifact.Path != "" && (e.ToolName == "read" || e.ToolName == "grep") && !e.IsError {
						var arg struct{ Path string }
						if json.Unmarshal(e.ToolInput, &arg) == nil && arg.Path == call.Artifact.Path {
							directArtifact++
						}
					}
				})
				total, _, _, _, _, _, _ := a.llmUsage.snapshot()
				exact := strings.TrimSpace(res.FinalOutput) == want
				t.Logf("exact=%t numeric_match=%t tokens=%d requests=%d physical_lookups=%d repeated_source_reads=%d direct_artifact_accesses=%d path_visible=%t", exact, numericComposeAnswer(res.FinalOutput) == want, total, client.requests, lookups, repeated, directArtifact, client.firstRequestHasPath)
				if arm != "preview" && !client.firstRequestHasPath {
					t.Error("artifact path missing in provider request")
				}
				if !exact || total == 0 || res.Error != nil {
					t.Errorf("want %s got %.240q err %v", want, res.FinalOutput, res.Error)
				}
			})
		}
	}
}

func rankedLedgers(t *testing.T, rng *rand.Rand) (map[string]string, map[string]int, []string) {
	t.Helper()
	names := []string{"invoice-a", "invoice-b", "paid-a", "paid-b"}
	files := map[string]string{}
	diffs := make(map[string]int)
	for n, name := range names {
		amounts := make(map[string]int)
		for i := 0; i < 160; i++ {
			id := fmt.Sprintf("C%04d", i)
			v := rng.Intn(9000) + 100
			amounts[id] = v
			if n < 2 {
				diffs[id] += v
			} else {
				diffs[id] -= v
			}
		}
		data, err := json.MarshalIndent(amounts, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		files[name+".json"] = string(data)
	}
	ids := slices.Sorted(maps.Keys(diffs))
	slices.SortStableFunc(ids, func(a, b string) int { return diffs[b] - diffs[a] })
	return files, diffs, ids
}

// Each session starts empty. The model chooses the program, return shape and save flag.
func TestLiveComposeRankSession(t *testing.T) {
	runRankSessions(t, true, 4, []string{"strings", "current", "reuse", "table", "sample"})
}

func TestLiveComposeRankOneOff(t *testing.T) {
	runRankSessions(t, false, 2, []string{"strings", "current", "reuse", "table", "sample"})
}

func TestLiveSelectedRankReturn(t *testing.T) {
	runRankSessions(t, true, 2, []string{"select-string", "select-pair"})
}

func TestLiveRankRecordHeader(t *testing.T) {
	runRankSessions(t, true, 4, []string{"manual-tsv", "checked-tsv"})
}

func TestLiveRankFormatterSelection(t *testing.T) {
	runRankSessions(t, true, 2, []string{"join-tsv", "format-tsv"})
}

func TestLiveRankSampleEntry(t *testing.T) {
	runRankSessions(t, true, 4, []string{"delivery-tsv", "sample-entry-tsv"})
}

func TestLiveRankTableDelivery(t *testing.T) {
	runRankSessions(t, true, 4, []string{"delivery-tsv"})
}

func TestLiveRankTableOnly(t *testing.T) {
	runRankSessions(t, true, 2, []string{"standalone-tsv"})
}

func runRankSessions(t *testing.T, followUps bool, seeds int, variants []string) {
	t.Helper()
	backend := liveBackend(t, 2048)
	for seed := 0; seed < seeds; seed++ {
		files, diffs, ids := rankedLedgers(t, rand.New(rand.NewSource(int64(31900+seed))))
		offset := seed % len(variants)
		arms := append(slices.Clone(variants[offset:]), variants[:offset]...)
		if len(variants) > 2 && seed%2 == 1 {
			slices.Reverse(arms)
		}
		for _, arm := range arms {
			t.Run(fmt.Sprintf("%d-%s", seed, arm), func(t *testing.T) {
				box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(writeComposeFiles(t, files), nil)})
				defer testutil.Cleanup(t, box.Close)
				installComposeTestRole(t, box, "", arm == "current" || arm == "select-pair" || strings.HasSuffix(arm, "-tsv"), []string{"compose", "read", "grep"})

				client := &exposureClient{RequestClient: backend, arm: arm}
				cm := ctxmgr.New(ctxmgr.Config{ContextWindow: 64000, SystemPrompt: "Use the available evidence to answer."})
				a := New(t.Context(), Config{Context: cm, Tools: box.Registry, Policy: policy.New(), Model: client, MaxSteps: 8})
				a.Executor().RestrictToRole([]string{"read", "grep", "compose"})
				artifacts := map[string]bool{}
				ranks := []int{1}
				if followUps {
					ranks = append(ranks, 46+seed, 93-seed)
				}
				for turn, rank := range ranks {
					id := ids[rank-1]
					question := "For " + id + ", reply only with rank/difference (no plus sign for positive values)."
					if turn == 0 {
						if followUps {
							question = "I will ask about other customers afterwards. " + question
						}
						question = "Build a customer ranking from invoice-a.json, invoice-b.json, paid-a.json and paid-b.json. Difference is total invoiced minus total paid. Sort by descending difference, breaking ties by ascending customer ID. " + question
					}
					if turn == 0 {
						switch arm {
						case "standalone-tsv":
							question = "Use compose to save the complete customer ranking from invoice-a.json, invoice-b.json, paid-a.json and paid-b.json. Rank by total invoiced minus total paid descending, breaking ties by ascending customer ID. Set record_header to customer, rank, difference (tab-separated) and return the TSV directly. Once saved, reply with the data-row count only."
						case "manual-tsv", "checked-tsv", "join-tsv", "format-tsv":
							question += " Use compose with save_result:true. Return {answer, record} directly. The record must be TSV with the header customer, rank, difference (tab-separated) and one row per customer."
							if arm != "manual-tsv" {
								question += " Set the outer record_header argument to the required TSV header."
							}
							if arm == "format-tsv" {
								question += " Use tools.tsv(rows) to format the table from named row objects."
							}
							if arm == "join-tsv" {
								question += " Use JavaScript string joins to format the table from named row objects."
							}
						case "delivery-tsv", "sample-entry-tsv":
							question += " Use compose to save the complete TSV with record_header set to customer, rank, difference (tab-separated) and one row per customer. I need the saved table for later lookups."
						case "select-string":
							question += " Use compose to compute the ranking and return the requested pair as a string."
						case "select-pair":
							question += " Use compose with save_result:true and return {answer,record}. Put the requested pair in answer and the complete ranking in record as one 'customer rank/difference' row per line."
						}
					}
					saves, ledgerReads, accesses := 0, 0, 0
					inline, failed := 0, 0
					before, beforeReplay := client.requests, client.resultBytes
					historyBytes, readBytes := 0, 0
					client.observeRequest = func(messages []types.Message) {
						if turn > 0 && client.requests == before+1 {
							visible := false
							for _, msg := range messages {
								for path := range artifacts {
									if strings.Contains(msg.Content, path) {
										visible = true
									}
								}
							}
							t.Logf("followup_turn=%d known_artifact_visible=%t", turn, visible)
						}
						// Count bytes before this exact user question once per provider request.
						cutoff := slices.IndexFunc(messages, func(m types.Message) bool { return m.Role == "user" && m.Content == question })
						if cutoff < 0 {
							t.Error("current question missing from provider request")
							return
						}
						names := map[string]string{}
						for _, msg := range messages[:cutoff] {
							for _, call := range msg.ToolCalls {
								names[call.ID] = call.Function.Name
							}
							if msg.Role == "tool" {
								historyBytes += len(msg.Content)
								if names[msg.ToolCallID] == "read" {
									readBytes += len(msg.Content)
								}
							}
						}
					}
					ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
					res := a.RunContext(ctx, question, nil, func(e protocol.StepEvent) {
						if e.Action != protocol.StepActionExecuteTool {
							return
						}
						var args struct {
							Path   string
							Save   bool   `json:"save_result"`
							Header string `json:"record_header"`
							Code   string `json:"code"`
						}
						if err := json.Unmarshal(e.ToolInput, &args); err != nil {
							t.Fatal(err)
						}
						if e.ToolName == "compose" {
							output := e.Output
							storage := "inline"
							if e.IsError {
								storage = "error"
								if strings.HasSuffix(arm, "-tsv") {
									t.Logf("compose error: %.160s", e.Output)
								}
							} else {
								for _, receipt := range e.Evidence.Executions {
									if receipt.Artifact.Path == "" {
										continue
									}
									data, err := os.ReadFile(receipt.Artifact.Path)
									if err != nil {
										t.Error(err)
										return
									}
									storage, output = "record", string(data)
									if strings.Contains(e.Output, "Saved compose return (") {
										storage = "string-file"
									}
									if strings.HasSuffix(arm, "-tsv") && turn == 0 {
										wantRows := []string{"customer\trank\tdifference"}
										for i, key := range ids {
											wantRows = append(wantRows, fmt.Sprintf("%s\t%d\t%d", key, i+1, diffs[key]))
										}
										valid := storage == "record" && strings.TrimSuffix(strings.ReplaceAll(output, "\r\n", "\n"), "\n") == strings.Join(wantRows, "\n")
										if arm == "delivery-tsv" || arm == "standalone-tsv" || arm == "sample-entry-tsv" {
											t.Logf("header_implied_save=%t table_only_receipt=%t", args.Header != "" && !args.Save, strings.Contains(e.Output, "Saved TSV. Data rows:"))
										}
										t.Logf("complete_rank=%t used_formatter=%t checked_header=%t reordered=%t", valid, strings.Contains(args.Code, "tools.tsv("), args.Header == wantRows[0], strings.Contains(e.Output, "in record_header column order."))
										if !valid {
											gotRows := strings.Split(strings.TrimSuffix(strings.ReplaceAll(output, "\r\n", "\n"), "\n"), "\n")
											t.Logf("saved_rows_including_header=%d", len(gotRows))
											for i := range min(len(gotRows), len(wantRows)) {
												if gotRows[i] != wantRows[i] {
													t.Logf("first differing line %d: got %.100q, want %q", i+1, gotRows[i], wantRows[i])
													break
												}
											}
										}
										if (arm == "format-tsv" || arm == "join-tsv") && (strings.Contains(args.Code, "tools.tsv(") != (arm == "format-tsv")) {
											t.Error("requested formatter selection was not followed")
										}
										if !valid || (arm != "manual-tsv" && args.Header != wantRows[0]) {
											t.Error("saved table or requested header contract differs from oracle")
										}
									}
									if arm == "select-pair" && turn == 0 {
										if storage != "record" {
											t.Error("expected paired return, got saved string")
										}
										rows := strings.Split(strings.TrimSpace(output), "\n")
										if len(rows) != len(ids) {
											t.Errorf("saved %d rows, want %d", len(rows), len(ids))
										} else {
											for i, key := range ids {
												if strings.Join(strings.Fields(rows[i]), " ") != fmt.Sprintf("%s %d/%d", key, i+1, diffs[key]) {
													t.Errorf("wrong saved row %d: %.64q", i+1, rows[i])
													break
												}
											}
										}
									}
								}
							}
							nIDs := 0
							for _, customer := range ids {
								if strings.Contains(output, customer) {
									nIDs++
								}
							}
							t.Logf("compose_turn=%d save=%t storage=%s bytes=%d distinct_customer_ids=%d matches_current_pair=%t", turn, args.Save, storage, len(output), nIDs, numericComposeAnswer(output) == fmt.Sprintf("%d/%d", rank, diffs[id]))
						}
						if e.ToolName == "compose" && (args.Save || args.Header != "") {
							saves++
							fileReturned := false
							for _, r := range e.Evidence.Executions {
								if r.Artifact.Path != "" && !e.IsError {
									artifacts[r.Artifact.Path] = true
									fileReturned = true
								}
							}
							if e.IsError {
								failed++
							} else if !fileReturned {
								inline++
							}
						}
						if !e.IsError && (e.ToolName == "read" || e.ToolName == "grep") {
							if _, ok := files[filepath.Base(args.Path)]; ok {
								ledgerReads++
							}
							if artifacts[args.Path] {
								accesses++
							}
						}
					})
					cancel()
					tokens, input, cached, _, _, _, reported := a.llmUsage.snapshot()
					t.Logf("meter_turn=%d history_tool_bytes=%d history_read_bytes=%d input_tokens=%d cached_tokens=%d cache_reported=%t", turn, historyBytes, readBytes, input, cached, reported)
					want := fmt.Sprintf("%d/%d", rank, diffs[id])
					if arm == "standalone-tsv" && turn == 0 {
						want = strconv.Itoa(len(ids))
					}
					exact := strings.TrimSpace(res.FinalOutput) == want
					match := numericComposeAnswer(res.FinalOutput) == want
					t.Logf("turn=%d tokens=%d requests=%d replayed_tool_bytes=%d save_calls=%d inline_saves=%d failed_saves=%d artifacts_so_far=%d ledger_lookups=%d artifact_lookups=%d exact=%t numeric_match=%t", turn, tokens, client.requests-before, client.resultBytes-beforeReplay, saves, inline, failed, len(artifacts), ledgerReads, accesses, exact, match)
					if (arm == "select-pair" || strings.HasSuffix(arm, "-tsv")) && turn == 0 && len(artifacts) == 0 {
						t.Error("requested ranking was not saved")
					}
					if !exact || res.Error != nil || tokens == 0 {
						t.Errorf("want %s got %.200q error %v", want, res.FinalOutput, res.Error)
					}
				}
			})
		}
	}
}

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

// Isolate delivery: both arms start with the same verified table under the inline limit.
func TestLiveCompactRankDelivery(t *testing.T) {
	backend := liveBackend(t, 2048)
	const program = `const [i,j,p,q]=["invoice-a","invoice-b","paid-a","paid-b"].map(n=>tools.readJSON(n+".json"));
return Object.keys(i).map(id=>[id,i[id]+j[id]-p[id]-q[id]]).sort((a,b)=>b[1]-a[1]||a[0].localeCompare(b[0])).map(([id,d],i)=>id+" "+(i+1)+"/"+d).join("\n");`
	for seed := 0; seed < 2; seed++ {
		files, diffs, ids := rankedLedgers(t, rand.New(rand.NewSource(int64(31900+seed))))
		rows := make([]string, len(ids))
		for i, id := range ids {
			rows[i] = fmt.Sprintf("%s %d/%d", id, i+1, diffs[id])
		}
		arms := []string{"inline", "file"}
		if seed%2 == 1 {
			slices.Reverse(arms)
		}
		for _, arm := range arms {
			t.Run(fmt.Sprintf("%d-%s", seed, arm), func(t *testing.T) {
				box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(writeComposeFiles(t, files), nil)})
				defer testutil.Cleanup(t, box.Close)
				cm := ctxmgr.New(ctxmgr.Config{ContextWindow: 64000, SystemPrompt: "Use the available evidence to answer."})
				client := &exposureClient{RequestClient: backend}
				a := New(t.Context(), Config{Context: cm, Tools: box.Registry, Policy: policy.New(), Model: client, MaxSteps: 8})
				a.Executor().RestrictToRole([]string{"read", "grep", "compose"})
				args := map[string]any{"code": program, "save_result": true}
				_, rs, _ := a.toolRunner.dispatchToolCalls(t.Context(), []core.ToolCallItem{{ID: "rank", Name: "compose", Args: args}}, nil)
				out := rs[0].TextOutput()
				if rs[0].Error != "" || out.Text != strings.Join(rows, "\n") || out.Artifact.Path != "" {
					t.Fatal("initial inline result differs from full ranking")
				}
				if arm == "file" {
					var err error
					out, err = a.Executor().ExecutionState().OutputStore.BoundOutput(out, 640)
					if err != nil {
						t.Fatal(err)
					}
					if err := a.Executor().AllowOutputFile(out.Artifact.Path); err != nil {
						t.Fatal(err)
					}
					out.Text = "For a follow-up by key, use grep with the key as pattern and the Full result file as path.\n" + out.Text
				}
				enc, err := json.Marshal(args)
				if err != nil {
					t.Fatal(err)
				}
				cm.Add("user", "Build the ranking of customers by descending invoice total minus payment total, breaking ties by customer ID. Return rows as customer rank/difference.")
				cm.AddAssistant(types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "rank", Type: "function", Function: types.FunctionCall{Name: "compose", Arguments: string(enc)}}}})
				cm.AddToolResultsBatch([]ctxmgr.ToolResultMsg{{ToolName: "compose", Message: types.Message{ToolCallID: "rank", Content: out.Text, ToolOutput: out.Artifact}}})
				for turn, rank := range []int{43 + seed, 86 - seed, 110 + seed} {
					id := ids[rank-1]
					want := fmt.Sprintf("%d/%d", rank, diffs[id])
					before := client.requests
					access := 0
					ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
					res := a.RunContext(ctx, "For "+id+", reply with rank/difference only.", nil, func(e protocol.StepEvent) {
						if out.Artifact.Path != "" && e.Action == protocol.StepActionExecuteTool && !e.IsError && (e.ToolName == "grep" || e.ToolName == "read") {
							var arg struct{ Path string }
							if json.Unmarshal(e.ToolInput, &arg) == nil && arg.Path == out.Artifact.Path {
								access++
							}
						}
					})
					cancel()
					total, _, _, _, _, _, _ := a.llmUsage.snapshot()
					exact := strings.TrimSpace(res.FinalOutput) == want
					pair := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(res.FinalOutput), id+":"))
					t.Logf("turn=%d tokens=%d requests=%d artifact_lookups=%d exact=%t numeric_match=%t", turn, total, client.requests-before, access, exact, pair == want)
					if !exact || total == 0 || res.Error != nil {
						t.Errorf("want %s got %.160q err %v", want, res.FinalOutput, res.Error)
					}
				}
			})
		}
	}
}

// Replay one completed calculation with known column order drift, then meter real model recovery.
func TestLiveRankColumnOrder(t *testing.T) {
	backend := liveBackend(t, 2048)
	const header = "customer\trank\tdifference"
	const code = `const [i,j,p,q]=["invoice-a","invoice-b","paid-a","paid-b"].map(n=>tools.readJSON(n+".json"));
const rows=Object.keys(i).map(id=>({id,d:i[id]+j[id]-p[id]-q[id]})).sort((a,b)=>b.d-a.d||a.id.localeCompare(b.id));
return {answer:"1/"+rows[0].d, record:["difference\tcustomer\trank",...rows.map((r,k)=>[r.d,r.id,k+1].join("\t"))].join("\n")};`
	for seed := 0; seed < 4; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			files, diffs, ids := rankedLedgers(t, rand.New(rand.NewSource(int64(31900+seed))))
			oracle := []string{header}
			for i, id := range ids {
				oracle = append(oracle, fmt.Sprintf("%s\t%d\t%d", id, i+1, diffs[id]))
			}
			box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(writeComposeFiles(t, files), nil)})
			defer testutil.Cleanup(t, box.Close)
			installComposeTestRole(t, box, "", true, []string{"compose", "read", "grep"})
			client := &exposureClient{RequestClient: backend}
			cm := ctxmgr.New(ctxmgr.Config{ContextWindow: 64000, SystemPrompt: "Use the available evidence to answer."})
			a := New(t.Context(), Config{Context: cm, Tools: box.Registry, Policy: policy.New(), Model: client, MaxSteps: 8})
			a.Executor().RestrictToRole([]string{"compose", "read", "grep"})
			args := map[string]any{"code": code, "record_header": header, "save_result": true}
			_, rs, _ := a.toolRunner.dispatchToolCalls(t.Context(), []core.ToolCallItem{{ID: "rank", Name: "compose", Args: args}}, nil)
			r := rs[0]
			if len(r.Evidence.Children) != 4 {
				t.Fatalf("unexpected initial read count %d", len(r.Evidence.Children))
			}
			verified := map[string]bool{}
			check := func(path string) {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				verified[path] = strings.TrimSuffix(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") == strings.Join(oracle, "\n")
			}
			content := r.Output
			if r.Error != "" {
				if !strings.Contains(r.Error, "record line 1") {
					t.Fatal(r.Error)
				}
				content = "Error: " + r.Error
			} else {
				check(r.Artifact.Path)
				if !verified[r.Artifact.Path] {
					t.Fatal("initial artifact disagrees with oracle")
				}
			}
			enc, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			cm.Add("user", "Rank all customers by total invoiced minus total paid descending, breaking ties by ascending customer ID. Save the complete table with the TSV header customer, rank, difference in that order.")
			cm.AddAssistant(types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "rank", Type: "function", Function: types.FunctionCall{Name: "compose", Arguments: string(enc)}}}})
			cm.AddToolResultsBatch([]ctxmgr.ToolResultMsg{{ToolName: "compose", Message: types.Message{ToolCallID: "rank", Content: content, IsError: r.Error != "", ToolOutput: r.Artifact}}})
			k := 58 + seed
			lookups := 0
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			res := a.RunContext(ctx, "Ensure the complete ranking has been saved successfully. For "+ids[k]+", reply only with rank/difference.", nil, func(e protocol.StepEvent) {
				if e.Action != protocol.StepActionExecuteTool || e.IsError {
					return
				}
				if e.ToolName == "compose" {
					for _, rec := range e.Evidence.Executions {
						if rec.Artifact.Path != "" {
							check(rec.Artifact.Path)
						}
					}
				}
				if e.ToolName == "read" || e.ToolName == "grep" {
					var arg struct{ Path string }
					if json.Unmarshal(e.ToolInput, &arg) == nil {
						if _, ok := files[filepath.Base(arg.Path)]; ok {
							lookups++
						}
					}
				}
			})
			total, _, _, _, _, _, _ := a.llmUsage.snapshot()
			want := fmt.Sprintf("%d/%d", k+1, diffs[ids[k]])
			exact := strings.TrimSpace(res.FinalOutput) == want
			tableOK := slices.Contains(slices.Collect(maps.Values(verified)), true)
			t.Logf("initial_saved=%t correct_table=%t exact=%t tokens=%d requests=%d rereads=%d", r.Error == "", tableOK, exact, total, client.requests, lookups)
			if !exact || !tableOK || res.Error != nil || total == 0 {
				t.Errorf("want %s, got %.200q err %v", want, res.FinalOutput, res.Error)
			}
		})
	}
}

func TestLiveRankScript(t *testing.T) {
	const scripts = `compose_scripts:
  rank:
    description: "Save customer rank by invoice-a/b minus paid-a/b JSON totals descending, ties by ascending ID only. Pass customer ID as input and set record_header. Returns rank/difference."
    code: |
      const [a,b,p,q]=["invoice-a","invoice-b","paid-a","paid-b"].map(n=>tools.readJSON(n+".json"));
      const rows=Object.keys(a).map(customer=>({customer,difference:a[customer]+b[customer]-p[customer]-q[customer]}));
      rows.sort((x,y)=>y.difference-x.difference||x.customer.localeCompare(y.customer));
      rows.forEach((r,i)=>r.rank=i+1);
      const row=rows.find(r=>r.customer===input);
      return {answer:row.rank+"/"+row.difference,record:tools.tsv(rows)};
`
	for seed := 0; seed < 4; seed++ {
		files, diffs, ids := rankedLedgers(t, rand.New(rand.NewSource(int64(43000+seed))))
		// Give the two leaders identical transactions so the rule always matters.
		id, other := ids[0], ids[1]
		for name, content := range files {
			var data map[string]int
			if err := json.Unmarshal([]byte(content), &data); err != nil {
				t.Fatal(err)
			}
			data[other] = data[id]
			raw, _ := json.MarshalIndent(data, "", " ")
			files[name] = string(raw)
		}
		diffs[other] = diffs[id]
		order := "ascending"
		if seed == 3 {
			order = "descending"
		}
		slices.SortFunc(ids, func(a, b string) int {
			if diffs[a] != diffs[b] {
				return diffs[b] - diffs[a]
			}
			if seed == 3 {
				return strings.Compare(b, a)
			}
			return strings.Compare(a, b)
		})
		want := []string{"customer\trank\tdifference"}
		for i, key := range ids {
			want = append(want, fmt.Sprintf("%s\t%d\t%d", key, i+1, diffs[key]))
		}
		t.Run(fmt.Sprintf("%d-check", seed), func(t *testing.T) {
			box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(writeComposeFiles(t, files), nil)})
			defer testutil.Cleanup(t, box.Close)
			names := []string{"compose", "read", "grep"}
			installComposeTestRole(t, box, "", true, names, scripts)
			a := New(t.Context(), Config{Tools: box.Registry, Policy: policy.New()})
			a.Executor().RestrictToRole(names)
			args := map[string]any{"script": "rank", "input": id, "record_header": want[0]}
			_, rs, _ := a.toolRunner.dispatchToolCalls(t.Context(), []core.ToolCallItem{{ID: "check", Name: "compose", Args: args}}, nil)
			r := rs[0]
			if r.Error != "" || len(r.Evidence.Children) != 4 {
				t.Fatal(r)
			}
			data, err := os.ReadFile(r.Artifact.Path)
			matches := strings.TrimSuffix(string(data), "\n") == strings.Join(want, "\n")
			if err != nil || matches != (seed != 3) {
				t.Fatalf("script match=%t order=%s err=%v", matches, order, err)
			}
		})
		arms := []string{"inline", "available", "script-first", "guarded"}
		if seed == 3 {
			arms = append(arms, "recovery")
		}
		if seed%2 == 1 {
			slices.Reverse(arms)
		}
		for _, arm := range arms {
			t.Run(fmt.Sprintf("%d-%s", seed, arm), func(t *testing.T) {
				box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(writeComposeFiles(t, files), nil)})
				defer testutil.Cleanup(t, box.Close)
				names := []string{"compose", "read", "grep"}
				role := ""
				if arm != "inline" {
					role = scripts
					if arm == "guarded" || arm == "recovery" {
						role = strings.Replace(scripts, "  rank:\n", "  rank:\n    requires_text: breaking ties by ascending customer ID\n    input_pattern: 'C[0-9]{4}'\n", 1)
					}
				}
				installComposeTestRole(t, box, "", true, names, role)
				client := &exposureClient{RequestClient: liveBackend(t, 2048), arm: arm}
				cm := ctxmgr.New(ctxmgr.Config{ContextWindow: 64000, SystemPrompt: "Use the available evidence to answer."})
				a := New(t.Context(), Config{Context: cm, Tools: box.Registry, Policy: policy.New(), Model: client, MaxSteps: 8})
				a.Executor().RestrictToRole(names)
				question := "Use compose to save a complete TSV ranking from invoice-a.json, invoice-b.json, paid-a.json and paid-b.json. Sort by total invoiced minus total paid descending, breaking ties by " + order + " customer ID. Use unique consecutive ranks starting at 1. Set record_header to customer, rank, difference (tab-separated). For " + id + ", reply only with rank/difference."
				if arm == "recovery" {
					question += " First try the rank script with that customer ID. If rejected, use inline code to follow my requested order."
				}
				ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
				defer cancel()
				calls, saves, blocked, scriptSaves := 0, 0, 0, 0
				correct := false
				res := a.RunContext(ctx, question, nil, func(e protocol.StepEvent) {
					if e.Action != protocol.StepActionExecuteTool || e.ToolName != "compose" {
						return
					}
					var args struct{ Script string }
					if err := json.Unmarshal(e.ToolInput, &args); err != nil {
						t.Error(err)
					}
					if args.Script != "" {
						calls++
						if e.IsError && strings.Contains(e.Output, "script does not match the latest request") {
							blocked++
						}
					}
					if e.IsError {
						t.Logf("error %.140s", e.Output)
						return
					}
					for _, r := range e.Evidence.Executions {
						if !r.Artifact.SavedRecord {
							continue
						}
						data, err := os.ReadFile(r.Artifact.Path)
						if err != nil {
							t.Error(err)
							continue
						}
						saves++
						if args.Script != "" {
							scriptSaves++
						}
						correct = strings.TrimSuffix(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") == strings.Join(want, "\n")
					}
				})
				total, _, _, _, output, _, _ := a.llmUsage.snapshot()
				pair := fmt.Sprintf("%d/%d", slices.Index(ids, id)+1, diffs[id])
				exact := strings.TrimSpace(res.FinalOutput) == pair
				t.Logf("blocked=%d script_saves=%d script_calls=%d saves=%d correct=%t exact=%t tokens=%d output=%d requests=%d", blocked, scriptSaves, calls, saves, correct, exact, total, output, client.requests)
				if arm == "recovery" && blocked == 0 {
					t.Error("recovery path not exercised")
				}
				if res.Error != nil || !correct || !exact || total == 0 || seed == 3 && calls > blocked {
					t.Errorf("want %s got %.100q err %v", pair, res.FinalOutput, res.Error)
				}
			})
		}
	}
}

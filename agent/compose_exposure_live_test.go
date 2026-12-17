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
	"nekocode/internal/config"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider"
	"nekocode/provider/types"
	"nekocode/tools/catalog"
	"nekocode/tools/core"
	"nekocode/tools/workspace"
)

// Keep the baseline fixed as the shipped description evolves.
const previousComposeDescription = "Compose read-only lookups in JavaScript. Call tools directly without await. tools.read/grep/glob return text, not objects. read output starts with [path#tag] then numbered lines. Example: const text = tools.read({path:'file.txt',startLine:8,endLine:8}); return text; When available, tools.capability takes native list, inspect or read-only call arguments. tools.batch([{tool,args},...]) runs independent lookups under native scheduling and returns ordered {output} or {error} records. Up to 12 calls total. Return a short string."

const numberedReadDescription = "Use one JavaScript program for a chain of dependent lookups: read, extract the next argument, loop until done, return only the requested value. tools.read(path) returns text with a header then numbered lines, e.g. 1:content. tools.read/grep/glob also take native argument objects. Calls are synchronous: no await. tools.batch([{tool,args}]) returns ordered {output} or {error} rows. Role-bound tools.capability supports discovery and read-only calls. 12 calls per program."

const upfrontBudgetDescription = "For a single known file use read directly. For dependent lookups write a synchronous JavaScript function body. Start from the known path and follow references inside the same program. tools.readJSON(path) returns the parsed JSON value. Filter, join, deduplicate and aggregate locally; return only the final answer as a string. tools.read(path) gives a header and numbered lines (1:content). read/grep/glob accept native args. No await. tools.batch([{tool,args}]) returns ordered {output} or {error} rows. Role-bound tools.capability supports discovery and read-only calls. Within 12 calls, reuse visited paths and stop at first match when requested. For larger jobs use e.g. while (i < pairs.length && tools.remainingCalls() >= 2) for two reads per pair. Return JSON.stringify({i,total}) and resume in another compose call with 12 fresh calls."

// Alter only the provider-visible catalog. Registrations, execution and role ceilings stay identical.
type exposureClient struct {
	provider.RequestClient
	arm                   string
	requests, resultBytes int
	artifactPath          string
	firstRequestHasPath   bool
	observeRequest        func([]types.Message)
}

func (c *exposureClient) ChatStreamWithOptions(ctx context.Context, m []types.Message, defs []types.ToolDef, o types.RequestOptions) (<-chan types.StreamToken, <-chan error) {
	c.requests++
	if c.observeRequest != nil {
		c.observeRequest(m)
	}
	for _, msg := range m {
		if msg.Role == "tool" {
			c.resultBytes += len(msg.Content)
			if c.requests == 1 && c.artifactPath != "" && strings.Contains(msg.Content, c.artifactPath) {
				c.firstRequestHasPath = true
			}
		}
	}
	shown := make([]types.ToolDef, 0, len(defs))
	for _, d := range defs {
		name := d.Function.Name
		if name == "compose" {
			if c.arm == "script-first" || c.arm == "guarded" || c.arm == "recovery" {
				d.Function.Description = "Check the script parameter first. Use a matching named script with input, omitting code. If its rules differ, write code. " + d.Function.Description
			}
			if c.arm == "sample-entry-tsv" {
				props := maps.Clone(d.Function.Parameters.Properties)
				code := props["code"]
				code.Description = "For multi-file JSON, inspect and join with tools.readJSON(path) inside this function. If exploring the schema, return only a sample entry. Return a string or {answer, record} when saving."
				props["code"] = code
				d.Function.Parameters.Properties = props
			}
			if c.arm == "manual-tsv" {
				props := maps.Clone(d.Function.Parameters.Properties)
				delete(props, "record_header")
				d.Function.Parameters.Properties = props
			}
			if c.arm == "native" {
				continue
			}
			if c.arm == "reuse" {
				props := maps.Clone(d.Function.Parameters.Properties)
				save := props["save_result"]
				save.Description = "For later questions about a computed table, return one keyed row per line and set true. Over 4 KiB, save the full text (up to 256 KiB) and return a searchable file reference and preview."
				props["save_result"] = save
				d.Function.Parameters.Properties = props
			}
			if c.arm == "upfront" {
				props := maps.Clone(d.Function.Parameters.Properties)
				code := props["code"]
				code.Description = "JavaScript function body returning a string. If the input may exceed 12 calls, guard the loop in your FIRST invocation with tools.remainingCalls() >= callsPerItem and return the next index plus partial totals."
				props["code"] = code
				d.Function.Parameters.Properties = props
			}
			switch c.arm {
			case "sample":
				d.Function.Description += " For unfamiliar JSON, inspect its keys or a sample row inside compose before joining files; return only that sample if you need to inspect the shape."
			case "table":
				d.Function.Description = strings.Replace(d.Function.Description, "Filter, join, deduplicate and aggregate locally; return only the final answer as a string.", "Inspect JSON shape and compute inside compose. For a one-off return the answer; for repeated questions about a computed table, return keyed rows with save_result:true.", 1)
			case "verified":
				d.Function.Description = strings.Replace(d.Function.Description, "return only the final answer as a string.", "verify the requested fields during that pass and return the answer in the exact format requested. Reuse a verified result; reread only missing or inconsistent evidence.", 1)
			case "upfront":
				d.Function.Description = upfrontBudgetDescription
			case "numbered":
				d.Function.Description = numberedReadDescription
			case "previous":
				d.Function.Description = previousComposeDescription
			}
		}
		if c.arm == "nested" && (name == "read" || name == "grep" || name == "glob") {
			continue
		}
		shown = append(shown, d)
	}
	return c.RequestClient.ChatStreamWithOptions(ctx, m, shown, o)
}

func liveBackend(t *testing.T, maxTokens int) provider.RequestClient {
	t.Helper()
	alias := os.Getenv("NEKO_EVAL_MODEL")
	if alias == "" {
		t.Skip("set NEKO_EVAL_MODEL")
	}
	cfg, err := config.LoadForRole(false)
	if err != nil {
		t.Fatal(err)
	}
	model, ok := cfg.LookupModelConfig(alias)
	if !ok {
		t.Fatal("unknown model")
	}
	return provider.New(provider.Config{Model: model.Model, Protocol: model.Protocol, BaseURL: model.BaseURL, APIKey: model.APIKey, MaxTokens: maxTokens}).(provider.RequestClient)
}

func TestLiveComposeExposure(t *testing.T) {
	backend := liveBackend(t, 2048)
	var err error
	firstSeed := int64(19829)
	if raw := os.Getenv("NEKO_EVAL_SEED"); raw != "" {
		firstSeed, err = strconv.ParseInt(raw, 10, 32)
		if err != nil || firstSeed < 0 {
			t.Fatal("NEKO_EVAL_SEED must be a non-negative 32-bit integer")
		}
	}
	t.Logf("first fixture seed %d", firstSeed)
	for round := 0; round < 2; round++ {
		rng := rand.New(rand.NewSource(firstSeed + int64(round)))
		fixtures := map[string]string{}
		want := fmt.Sprintf("result-%08x", rng.Uint32())
		next := want
		for depth := 4; depth >= 0; depth-- {
			name := fmt.Sprintf("part-%08x.txt", rng.Uint32())
			if depth == 0 {
				name = "start.txt"
			}
			var text strings.Builder
			ix := rng.Intn(125)
			for i := 0; i < 125; i++ {
				if i == ix {
					fmt.Fprintf(&text, "active=%s\n", next)
				} else {
					fmt.Fprintf(&text, "entry%d=%08x\n", i, rng.Uint32())
				}
			}
			fixtures[name] = text.String()
			next = name
		}
		fixtures["short.txt"] = "ref-19"
		for _, task := range []string{"chain", "short", "join", "fallback", "reconcile", "graph"} {
			arms := []string{"native", "previous", "guided", "nested", "upfront"}
			inputs, question, expected := fixtures, "Starting at start.txt, follow each active= entry to the named file until its value does not end in .txt. Return only that final value.", want
			var graphVisit map[string]bool
			switch task {
			case "short":
				question, expected = "Return only the value in short.txt.", "ref-19"
			case "join", "fallback", "reconcile", "graph":
				arms = []string{"native", "numbered", "guided", "upfront"}
				if task == "reconcile" || task == "graph" {
					arms = []string{"native", "upfront", "guided", "verified"}
				}
				c := complexComposeCase(t, task, firstSeed+int64(round))
				inputs, question, expected = c.files, c.question, c.want
				graphVisit = c.graphVisit
			}
			if round == 1 {
				slices.Reverse(arms)
			}
			for _, arm := range arms {
				t.Run(fmt.Sprintf("%d-%s-%s", round, task, arm), func(t *testing.T) {
					root := writeComposeFiles(t, inputs)
					box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(root, nil)})
					defer testutil.Cleanup(t, box.Close)
					client := &exposureClient{RequestClient: backend, arm: arm}
					cm := ctxmgr.New(ctxmgr.Config{ContextWindow: 64000, SystemPrompt: "Use the available tools to verify the answer."})
					a := New(t.Context(), Config{Context: cm, Tools: box.Registry, Policy: policy.New(), Model: client, MaxSteps: 12})
					role := []string{"read", "grep", "glob", "shell"}
					if arm != "native" {
						role = append(role, "compose")
					}
					if limit := os.Getenv("NEKO_EVAL_COMPOSE_MAX_CALLS"); limit != "" {
						role = installComposeTestRole(t, box, limit, false, role).Tools
					}
					a.Executor().RestrictToRole(role)
					ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
					defer cancel()
					var programs, children, errors, repeatReads int
					visited := map[string]bool{}
					readArgs := map[string]bool{}
					seenReceipts := map[string]bool{}
					recordReads := func(receipts []protocol.ExecutionReceipt) {
						for _, receipt := range receipts {
							if receipt.Tool != "read" || receipt.ArgumentsHash == "" || seenReceipts[receipt.ID] {
								continue
							}
							seenReceipts[receipt.ID] = true
							if readArgs[receipt.ArgumentsHash] {
								repeatReads++
							}
							readArgs[receipt.ArgumentsHash] = true
						}
					}
					r := a.RunContext(ctx, question, nil, func(e protocol.StepEvent) {
						if e.Action == protocol.StepActionExecuteTool {
							if graphVisit != nil && e.ToolName == "read" && !e.IsError && len(e.Evidence.Executions) > 0 {
								var args struct{ Path string }
								if err := json.Unmarshal(e.ToolInput, &args); err != nil {
									t.Errorf("read arguments: %v", err)
								}
								visited[filepath.Base(args.Path)] = true
							}
							recordReads(e.Evidence.Executions)
							for _, child := range e.Evidence.Children {
								recordReads(child.Executions)
							}
							if e.ToolName == "compose" {
								programs++
								t.Logf("compose program %d: %.1800s", programs, e.ToolInput)
								children += len(e.Evidence.Children)
							}
							if e.IsError {
								if errors == 0 {
									t.Logf("first error from %s: %.250q", e.ToolName, e.Output)
								}
								errors++
							}
						}
					})
					total, input, _, _, output, _, _ := a.llmUsage.snapshot()
					exact := strings.TrimSpace(r.FinalOutput) == expected
					if graphVisit != nil {
						missing, gated := 0, 0
						for path, required := range graphVisit {
							if required && !visited[path] {
								missing++
							}
							if !required && visited[path] {
								gated++
							}
						}
						t.Logf("missing_required_read_files=%d gated_files_read=%d", missing, gated)
					}
					if task == "reconcile" || task == "graph" {
						value := numericComposeAnswer(r.FinalOutput)
						t.Logf("parsed_pair=%q numeric_match=%t expected_pair=%q", value, value == expected, expected)
					}
					t.Logf("exact=%t tokens=%d requests=%d program_calls=%d children=%d tool_errors=%d replayed_tool_text_bytes=%d input=%d output=%d repeated_read_args=%d contains_expected=%t", exact, total, client.requests, programs, children, errors, client.resultBytes, input, output, repeatReads, strings.Contains(r.FinalOutput, expected))
					if !exact || r.Error != nil || total == 0 {
						t.Errorf("expected %q, got %.200q, run error %v", expected, r.FinalOutput, r.Error)
					}
				})
			}
		}
	}
}

// Replay the same completed oversized tool call before asking the real model to recover.
// The old arm removes only the preview. Count only requests and reads after the replay.
func TestLiveComposeOversizedRecovery(t *testing.T) {
	backend := liveBackend(t, 2048)
	const src = `return ["a","b","c","d"].map(p=>tools.read(p+".txt")).join("\n");`
	for round := 0; round < 2; round++ {
		rng := rand.New(rand.NewSource(int64(813 + round)))
		want := fmt.Sprintf("r-%08x", rng.Uint32())
		for _, location := range []string{"tail", "middle"} {
			arms := []string{"old", "preview", "saved"}
			if location == "middle" {
				arms = append(arms, "preview-search", "saved-search")
			}
			if round == 1 {
				slices.Reverse(arms)
			}
			files := map[string]string{}
			for _, file := range []string{"a", "b", "c", "d"} {
				files[file+".txt"] = strings.Repeat("status=checked\n", 100)
			}
			path := "d.txt"
			if location == "middle" {
				path = "b.txt"
			}
			files[path] += "release=" + want + "\n"
			for _, arm := range arms {
				t.Run(fmt.Sprintf("%d-%s-%s", round, location, arm), func(t *testing.T) {
					box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(writeComposeFiles(t, files), nil)})
					defer testutil.Cleanup(t, box.Close)
					client := &exposureClient{RequestClient: backend}
					cm := ctxmgr.New(ctxmgr.Config{ContextWindow: 64000, SystemPrompt: "Use the available evidence to answer."})
					a := New(t.Context(), Config{Context: cm, Tools: box.Registry, Policy: policy.New(), Model: client, MaxSteps: 8})
					variant, withSearch := strings.CutSuffix(arm, "-search")
					role := []string{"read", "compose"}
					if withSearch {
						role = append(role, "grep")
					}
					a.Executor().RestrictToRole(role)
					arguments := map[string]any{"code": src}
					if variant == "saved" {
						arguments["save_result"] = true
					}
					_, results, _ := a.toolRunner.dispatchToolCalls(t.Context(), []core.ToolCallItem{{ID: "outer", Name: "compose", Args: arguments}}, nil)
					call := results[0]
					if len(call.Evidence.Children) != 4 {
						t.Fatal("unexpected initial reads", len(call.Evidence.Children))
					}
					report := "Error: " + call.Error
					switch variant {
					case "saved":
						if call.Error != "" || call.Artifact.Path == "" {
							t.Fatalf("artifact missing: %+v", call)
						}
						report = call.Output
					case "old", "preview":
						if !strings.Contains(call.Error, "middle omitted") || strings.Contains(call.Error, want) != (location == "tail") {
							t.Fatal("unexpected preview", call.Error)
						}
						if variant == "old" {
							report = "Error: text exceeds 4096 bytes"
						}
					}
					args, err := json.Marshal(arguments)
					if err != nil {
						t.Fatal(err)
					}
					cm.Add("user", "Inspect a.txt, b.txt, c.txt and d.txt in this workspace for the single release= entry.")
					cm.AddAssistant(types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "outer", Type: "function", Function: types.FunctionCall{Name: "compose", Arguments: string(args)}}}})
					cm.AddToolResultsBatch([]ctxmgr.ToolResultMsg{{ToolName: "compose", Message: types.Message{ToolCallID: "outer", Content: report, IsError: call.Error != "", ToolOutput: call.Artifact}}})
					reads, searches, artifactAccesses := 0, 0, 0
					ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
					defer cancel()
					res := a.RunContext(ctx, "Return only the value of the single release= entry in a.txt, b.txt, c.txt and d.txt.", nil, func(e protocol.StepEvent) {
						if e.Action == protocol.StepActionExecuteTool && (e.ToolName == "read" || e.ToolName == "grep") {
							if e.ToolName == "read" {
								reads++
							} else {
								searches++
							}
							var args struct{ Path string }
							if err := json.Unmarshal(e.ToolInput, &args); err != nil {
								t.Error(err)
							}
							if call.Artifact.Path != "" && args.Path == call.Artifact.Path {
								artifactAccesses++
							}
						}
					})
					total, _, _, _, _, _, _ := a.llmUsage.snapshot()
					exact := strings.TrimSpace(res.FinalOutput) == want
					t.Logf("recovery_exact=%t tokens=%d requests=%d additional_reads=%d searches=%d artifact_accesses=%d contains_expected=%t", exact, total, client.requests, reads, searches, artifactAccesses, strings.Contains(res.FinalOutput, want))
					if !exact || total == 0 || res.Error != nil {
						t.Errorf("expected %q, got %.200q err %v", want, res.FinalOutput, res.Error)
					}
				})
			}
		}
	}
}

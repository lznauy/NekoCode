//go:build harness_live

package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/catalog"
	"nekocode/tools/workspace"
)

func TestLiveSideQuestion(t *testing.T) {
	backend := liveBackend(t, 2048)
	for _, tc := range []struct{ name, question, want string }{
		{"manifest", "From the manifest already read, what is the production release? Reply with just the ID.", "NX-7239"},
		{"shards", "Using only the two existing shard reports, sum failures for the production release, ignoring staging. Reply with the integer only.", "23"},
	} {
		for _, arm := range []string{"main", "btw"} {
			t.Run(tc.name+"/"+arm, func(t *testing.T) {
				var u types.StreamUsage
				box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(t.TempDir(), nil)})
				cm := contextmgr.New(contextmgr.Config{ContextWindow: 64000, SystemPrompt: "Answer briefly from available evidence."})
				a := New(t.Context(), Config{Context: cm, Tools: box.Registry, Policy: policy.New(), Model: backend, MaxSteps: 3})
				cm.AddUser("Read the release manifest.", nil)
				cm.AddAssistant(types.Message{ToolCalls: []types.ToolCall{{ID: "read1", Type: "function", Function: types.FunctionCall{Name: "read", Arguments: `{"path":"manifest"}`}}}})
				cm.AddToolResultsBatch([]contextmgr.ToolResultMsg{{ToolName: "read", Message: types.Message{ToolCallID: "read1", Content: "staging=NX-0041\nproduction=NX-7239"}}})
				cm.AddAssistant(types.Message{Content: "Manifest read."})
				if tc.name == "shards" {
					cm.AddUser("Check the two test reports.", nil)
					var calls []types.ToolCall
					var results []contextmgr.ToolResultMsg
					for id, body := range []string{"NX-0041 failures=81, NX-7239 failures=14", "NX-7239 failures=9, NX-0041 failures=42"} {
						name := []string{"east", "west"}[id]
						calls = append(calls, types.ToolCall{ID: name, Type: "function", Function: types.FunctionCall{Name: "read", Arguments: `{"path":"` + name + `"}`}})
						results = append(results, contextmgr.ToolResultMsg{ToolName: "read", Message: types.Message{ToolCallID: name, Content: body}})
					}
					cm.AddAssistant(types.Message{ToolCalls: calls})
					cm.AddToolResultsBatch(results)
					cm.AddAssistant(types.Message{Content: "Both reports read."})
				}
				before := len(cm.Snapshot().Messages)
				ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
				defer cancel()
				question := tc.question
				var answer string
				if arm == "main" {
					r := a.RunContext(ctx, question, nil, func(protocol.StepEvent) {})
					if r.Error != nil {
						t.Fatal(r.Error)
					}
					answer = r.FinalOutput
					total, input, _, _, output, _, _ := a.llmUsage.snapshot()
					t.Logf("tokens=%d input=%d output=%d", total, input, output)
				} else {
					ask, err := a.prepareSideQuestion(question, types.RoleIdentity{}, func(v types.StreamUsage) { u = v })
					if err != nil {
						t.Fatal(err)
					}
					answer, err = ask(ctx)
					if err != nil {
						t.Fatal(err)
					}

					t.Logf("tokens=%d input=%d output=%d", u.TotalTokens, u.PromptTokens, u.CompletionTokens)
				}
				delta := len(cm.Snapshot().Messages) - before
				t.Logf("answer=%q history_delta=%d", answer, delta)
				if strings.TrimSpace(answer) != tc.want || (arm == "btw" && delta != 0) {
					t.Fail()
				}
			})
		}
	}
}

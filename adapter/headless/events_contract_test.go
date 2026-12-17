package headless

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"nekocode/internal/testutil"
	"nekocode/internal/testutil/eventcontract"
	rt "nekocode/runtime"
)

func TestSharedLifecycleContract(t *testing.T) {
	for _, scenario := range eventcontract.Scenarios() {
		t.Run(scenario.Name, func(t *testing.T) {
			backend := rt.New(rt.RunnerFunc(func(context.Context, string, rt.RunHost) (string, error) { return "", nil }), rt.ServiceGroups{})
			defer testutil.Cleanup(t, backend.Close)
			conn := &transport{ctx: t.Context(), writes: make(chan writeItem, 128)}
			s := &server{backend: backend, conn: conn, active: &turn{runID: "contract-run", cancel: func() {}, tools: make(map[toolKey]*toolState), wireIDs: map[string]bool{}}}
			for _, event := range scenario.Events {
				if err := s.event(t.Context(), event); err != nil {
					t.Fatal(err)
				}
			}
			order := []string{}
			messages := map[string]string{}
			terminalCount := 0
			for len(conn.writes) > 0 {
				var frame map[string]any
				if err := json.Unmarshal((<-conn.writes).data, &frame); err != nil {
					t.Fatal(err)
				}
				if frame["type"] == "result" {
					terminalCount++
					if frame["result"] != scenario.Output {
						t.Fatalf("result=%v", frame)
					}
				}
				if frame["type"] != "assistant" {
					continue
				}
				message := frame["message"].(map[string]any)
				id := message["id"].(string)
				for _, raw := range message["content"].([]any) {
					block := raw.(map[string]any)
					if block["type"] != "text" {
						continue
					}
					if _, exists := messages[id]; !exists {
						order = append(order, id)
					}
					messages[id] = block["text"].(string)
				}
			}
			var text strings.Builder
			for _, id := range order {
				text.WriteString(messages[id])
			}
			if text.String() != scenario.Display || terminalCount != 1 {
				t.Fatalf("display=%q want=%q terminalCount=%d", text.String(), scenario.Display, terminalCount)
			}
		})
	}
}

func TestToolInputObjectProjection(t *testing.T) {
	for _, tc := range []struct{ input, summary, want string }{
		{"", "path=main.go", "{}"},
		{"", `{"legacy":true}`, `{"legacy":true}`},
		{" \t{\"n\":9007199254740993}\n", "summary", `{"n":9007199254740993}`},
		{"null", `{"other":1}`, "{}"},
		{"[]", "", "{}"},
		{"{broken", "", "{}"},
	} {
		raw := json.RawMessage(tc.input)
		value := toolInput(rt.ToolPayload{Input: raw, Args: tc.summary})
		clear(raw)
		got, err := json.Marshal(value)
		if err != nil || string(got) != tc.want {
			t.Errorf("input %q summary %q: %s %v", tc.input, tc.summary, got, err)
		}
	}
}

func BenchmarkToolInputProjection(b *testing.B) {
	p := rt.ToolPayload{Input: json.RawMessage(`{"path":"main.go","offset":9007199254740993,"content":"` + strings.Repeat("x", 8192) + `"}`)}
	b.ReportAllocs()
	for b.Loop() {
		toolInput(p)
	}
}

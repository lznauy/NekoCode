package core

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"nekocode/bot/config"
	"nekocode/bot/extension/tool/runtime/taskbridge"
	"nekocode/bot/session"
)

func TestSubagentModelsConcurrentAndResume(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("HOME", filepath.Join(root, "home"))
	profile := func(name, model string) string {
		return "schema_version: 2\nid: " + name + "\ntools: []\nmodel: " + model + "\ninstructions: Finish the requested inspection."
	}
	for name, model := range map[string]string{"fast": "fast", "deep": "deep", "bad": "missing"} {
		writeRoleFixture(t, filepath.Join(root, ".nekocode", "roles", name, "role.yaml"), profile(name, "openai/"+model))
	}
	var mu sync.Mutex
	counts := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model           string `json:"model"`
			MaxTokens       int    `json:"max_tokens"`
			ReasoningEffort string `json:"reasoning_effort"`
			Tools           []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			http.Error(w, "bad", 400)
			return
		}
		mu.Lock()
		counts[req.Model]++
		mu.Unlock()
		if req.Model == "flash" {
			t.Error("work request used compaction model")
		}
		if req.MaxTokens <= 0 {
			t.Error("missing output limit")
		}
		if req.Model != "main" && (len(req.Tools) != 1 || req.Tools[0].Function.Name != "nekocode_submit_result") {
			t.Errorf("tool ceiling changed: %+v", req.Tools)
		}
		if req.Model == "gpt-5" && req.ReasoningEffort != "high" {
			t.Errorf("selected model reasoning lost: %q", req.ReasoningEffort)
		}
		args, _ := json.Marshal(map[string]any{"outcome": "complete", "summary": "done with " + req.Model, "evidence": []string{"local model fixture"}, "files": []string{}, "verification": "fixture", "unfinished": []string{}, "risks": []string{}})
		delta := map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "finish", "type": "function", "function": map[string]any{"name": "nekocode_submit_result", "arguments": string(args)}}}}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, choice := range []any{map[string]any{"index": 0, "delta": delta}, map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}} {
			data, _ := json.Marshal(map[string]any{"choices": []any{choice}})
			fmt.Fprintf(w, "data: %s\n\n", data)
		}
		// Valid usage without cache fields must still count toward task usage.
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":10,\"total_tokens\":110}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	cfg := config.Config{Active: "openai/main", CompactionModel: "openai/flash", Providers: []config.ProviderConfig{{Name: "openai", APIKey: "fixture", BaseURL: server.URL + "/v1", Protocol: "openai"}}}
	for name, window := range map[string]int{"main": 128000, "fast": 64000, "deep": 96000, "flash": 32000} {
		m := config.ModelConfig{Name: name, Provider: "openai", Model: name, Protocol: "openai", APIKey: "fixture", BaseURL: server.URL + "/v1", ContextWindow: window}
		if name == "deep" {
			m.Model = "gpt-5"
			m.ReasoningEffort = "high"
		}
		cfg.Providers[0].Models = append(cfg.Providers[0].Models, config.ModelDefinition{Name: m.Name, Model: m.Model, ContextWindow: m.ContextWindow, ReasoningEffort: m.ReasoningEffort})
	}
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	b, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	task, err := b.toolbox.Registry.Get("task")
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := b.toolbox.Registry.Get("agent_profiles")
	if err != nil {
		t.Fatal(err)
	}
	catalogOut, err := catalog.Execute(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var listed struct {
		Profiles []struct {
			ID    string `json:"id"`
			Model string `json:"model"`
		} `json:"profiles"`
	}
	if err := json.Unmarshal([]byte(catalogOut.Render()), &listed); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range listed.Profiles {
		if p.ID == "project/fast" && p.Model == "openai/fast" {
			found = true
		}
	}
	if !found {
		t.Fatal("catalog lost model override")
	}
	if _, err := task.Execute(t.Context(), map[string]any{"profile": "builtin/explore", "prompt": "run git diff", "required_tools": []any{"shell"}}); err == nil || !strings.Contains(err.Error(), "required tool") {
		t.Fatalf("expected an admission error for missing shell, got %v", err)
	}
	run := func(id, name string, resume bool) {
		t.Helper()
		args := map[string]any{"prompt": "Inspect the supplied evidence and finish."}
		if resume {
			args["resume_id"] = id
		} else {
			args["profile"] = name
			if name == "explore" {
				args["skills"] = []string{"check", "check"}
			}
		}
		out, err := task.Execute(taskbridge.WithTaskID(t.Context(), id), args)
		if err != nil || !strings.Contains(out.Text, "done with") {
			t.Errorf("task %s: %s %v", id, out.Text, err)
		}
	}
	var wg sync.WaitGroup
	for _, name := range []string{"fast", "deep", "explore"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := name
			if name != "explore" {
				p = "project/" + name
			}
			run(name, p, false)
		}()
	}
	wg.Wait()
	run("explore", "", true)
	meta, err := session.ReadSubagentMetadata(b.sess.CurrentID(), "explore")
	if err != nil || meta.Profile != "builtin/explore" || len(meta.Skills) != 1 || meta.Skills[0] != "check" || meta.RunCount != 2 {
		t.Fatalf("resumed exploration: %+v, %v", meta, err)
	}
	run("fast", "", true)
	// A changed role package has a new execution scope; resume must reject it.
	writeRoleFixture(t, filepath.Join(root, ".nekocode", "roles", "fast", "role.yaml"), profile("fast", "openai/deep"))
	b.ext.Reload()
	if _, err := task.Execute(taskbridge.WithTaskID(t.Context(), "fast"), map[string]any{"resume_id": "fast", "prompt": "continue"}); err == nil || !strings.Contains(err.Error(), "scope changed") {
		t.Fatalf("resume after role change: %v", err)
	}
	usage := b.ctxMgr.Report()
	if usage.SubCount != 5 || usage.SubTokens != 550 || usage.SubCacheHit != 0 || usage.SubCacheMiss != 0 {
		t.Fatalf("subagent usage without cache details: count=%d tokens=%d hit=%d miss=%d", usage.SubCount, usage.SubTokens, usage.SubCacheHit, usage.SubCacheMiss)
	}
	child, err := session.OpenSubagent(b.sess.CurrentID(), "fast", root, true)
	if err != nil {
		t.Fatal(err)
	}
	snap := child.Snapshot()
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	if snap.ContextWindow != 64000 || snap.Subagent.CurrentAttempt().ContextWindow != 64000 {
		t.Fatalf("resume changed role window: %+v", snap.Subagent.CurrentAttempt())
	}
	_, err = task.Execute(taskbridge.WithTaskID(t.Context(), "bad"), map[string]any{"profile": "project/bad", "prompt": "inspect"})
	if err == nil || !strings.Contains(err.Error(), "unknown subagent model") {
		t.Fatalf("unknown model: %v", err)
	}
	if _, err := session.ReadSubagentMetadata(b.sess.CurrentID(), "bad"); !os.IsNotExist(err) {
		t.Fatalf("unknown model created execution history: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if counts["main"] != 2 || counts["fast"] != 2 || counts["gpt-5"] != 1 || counts["flash"] != 0 {
		t.Fatalf("wrong model routing: %v", counts)
	}
}

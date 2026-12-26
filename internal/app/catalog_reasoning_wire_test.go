package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"nekocode/internal/config"
	"nekocode/provider"
	modelcatalog "nekocode/provider/catalog"
	"nekocode/provider/reasoning"
	"nekocode/provider/types"
)

func TestPublicEffortIsSentThroughExistingProtocolAdapters(t *testing.T) {
	for _, protocol := range []string{"openai", "anthropic"} {
		t.Run(protocol, func(t *testing.T) {
			var body map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				w.Header().Set("Content-Type", "application/json")
				if protocol == "anthropic" {
					_, _ = w.Write([]byte(`{"id":"test","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
				} else {
					_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
				}
			}))
			defer server.Close()
			raw := `{"p":{"api":"` + server.URL + `/v1","models":{"brand-new":{"id":"brand-new","modalities":{"output":["text"]},"reasoning":true,"reasoning_options":[{"type":"effort","values":["low","high"]}],"limit":{"context":96000,"output":16000}}}}}`
			catalog, err := modelcatalog.Decode([]byte(raw))
			if err != nil {
				t.Fatal(err)
			}
			cfg := config.Config{Catalog: catalog, Providers: []config.ProviderConfig{{Name: "p", Protocol: protocol, BaseURL: server.URL + "/v1", Models: []config.ModelDefinition{{Model: "brand-new", ReasoningEffort: "high"}}}}}
			model := cfg.ActiveModelConfig()
			settings, ok := config.ResolveReasoning(model)
			if !ok {
				t.Fatal("public effort could not resolve")
			}
			client := provider.New(provider.Config{Model: model.Model, Protocol: model.Protocol, BaseURL: model.BaseURL, Reasoning: settings, MaxTokens: 32})
			if _, err := client.Chat(t.Context(), []types.Message{{Role: "user", Content: "hello"}}, nil); err != nil {
				t.Fatal(err)
			}
			if protocol == "openai" {
				if body["reasoning_effort"] != "high" {
					t.Fatalf("wire effort=%v", body)
				}
			} else {
				output, ok := body["output_config"].(map[string]any)
				if !ok || output["effort"] != "high" {
					t.Fatalf("wire effort=%v", body)
				}
			}
			if _, exists := body["thinking"]; exists {
				t.Fatal("remote capability invented thinking wire mode")
			}
		})
	}
}

func TestModelEndpointPreservesReplayOnUnsupportedEffort(t *testing.T) {
	cfg := modelEndpoint(config.ModelConfig{
		Model:           "deepseek-v4-flash",
		Protocol:        "openai",
		ReasoningEffort: "medium", // unsupported by deepseek-v4-flash
	}, 4096)
	if cfg.Reasoning.Effort != "" || cfg.Reasoning.Disabled {
		t.Fatalf("unsupported effort should fall back to auto: %+v", cfg.Reasoning)
	}
	if cfg.Reasoning.Replay != reasoning.ReplayToolCalls || cfg.Reasoning.ThinkingMode != "enabled" {
		t.Fatalf("fallback zeroed model replay/thinking contract: %+v", cfg.Reasoning)
	}
}

func TestSessionModelsTreatsAutoAndEmptyEffortAsEquivalent(t *testing.T) {
	cfg := config.Config{
		Active: "p/m",
		Providers: []config.ProviderConfig{{
			Name:   "p",
			Models: []config.ModelDefinition{{Name: "m", Model: "deepseek-v4-flash", ReasoningEffort: "auto"}},
		}},
	}
	var s sessionModels
	selected := cfg.ActiveModelConfig()
	selected.ReasoningEffort = "" // parsed form of "auto"
	s.install(&cfg, "", selected)
	if len(s.efforts) != 0 {
		t.Fatalf("auto vs empty created spurious session override: %+v", s.efforts)
	}
}

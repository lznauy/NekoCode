package config

import (
	"reflect"
	"testing"

	"nekocode/provider/reasoning"
)

func TestReasoningCapabilityForModel(t *testing.T) {
	tests := []struct {
		model string
		want  []string
	}{
		{"deepseek/deepseek-v4-flash", []string{"auto", "none", "low", "high", "max"}},
		{"gpt-5.5", []string{"auto", "none", "low", "medium", "high", "xhigh"}},
		{"gpt-5.4", []string{"auto", "none", "low", "medium", "high", "xhigh"}},
		{"claude-opus-4-5", []string{"auto", "low", "medium", "high"}},
		{"gpt-5-pro", []string{"auto", "high"}},
		{"gpt-5", []string{"auto", "minimal", "low", "medium", "high"}},
		{"unknown-model", []string{"auto"}},
	}
	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			got := ReasoningCapabilityFor(ModelConfig{Model: tt.model}).Values()
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("values = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestLegacyClaudeDoesNotUseAdaptiveThinking(t *testing.T) {
	model := ModelConfig{Model: "claude-opus-4-5", Protocol: "anthropic"}
	if got := ReasoningCapabilityFor(model).ThinkingMode; got != "" {
		t.Fatalf("Opus 4.5 thinking mode = %q, want no adaptive mode", got)
	}
}

func TestReasoningCapabilityDefinesReplayContract(t *testing.T) {
	if got := ReasoningCapabilityFor(ModelConfig{Model: "deepseek-v4-flash"}).Replay; got != reasoning.ReplayToolCalls {
		t.Fatalf("DeepSeek replay policy = %v, want tool calls", got)
	}
	if got := ReasoningCapabilityFor(ModelConfig{Model: "claude-sonnet-4-6"}).Replay; got != reasoning.ReplaySigned {
		t.Fatalf("Anthropic replay policy = %v, want signed", got)
	}
	if got := ReasoningCapabilityFor(ModelConfig{Model: "gpt-5.6"}).Replay; got != reasoning.ReplayNone {
		t.Fatalf("default OpenAI replay policy = %v, want none", got)
	}
}

func TestReasoningThinkingModeFollowsWireProtocol(t *testing.T) {
	claude := ModelConfig{Model: "claude-sonnet-4-6", Protocol: "anthropic"}
	if got := ReasoningCapabilityFor(claude).ThinkingMode; got != "adaptive" {
		t.Fatalf("Anthropic Claude thinking mode = %q, want adaptive", got)
	}
	claude.Protocol = "openai"
	if got := ReasoningCapabilityFor(claude).ThinkingMode; got != "" {
		t.Fatalf("OpenAI-compatible Claude emitted Anthropic thinking mode %q", got)
	}
	deepseek := ModelConfig{Model: "deepseek-v4-flash", Protocol: "anthropic"}
	if got := ReasoningCapabilityFor(deepseek).ThinkingMode; got != "enabled" {
		t.Fatalf("Anthropic-compatible DeepSeek thinking mode = %q, want enabled", got)
	}
}

func TestResolveReasoningRejectsUnsupportedValue(t *testing.T) {
	model := ModelConfig{Model: "unknown-model", ReasoningEffort: "high"}
	if _, ok := ResolveReasoning(model); ok {
		t.Fatal("unknown model must not inherit protocol-wide effort values")
	}
	model.Model = "deepseek-v4-flash"
	if got, ok := ResolveReasoning(model); !ok || got.Effort != "high" || got.Disabled {
		t.Fatalf("resolved = %+v, ok=%v", got, ok)
	}
}

func TestClaudeDotVersionMatchesCanonicalProfile(t *testing.T) {
	for _, id := range []string{"anthropic/claude-sonnet-4.6", "claude-opus-4.6", "claude-opus-4.7"} {
		model := ModelConfig{Model: id, Protocol: "anthropic"}
		cap := ReasoningCapabilityFor(model)
		if cap.ThinkingMode != "adaptive" || cap.Replay != reasoning.ReplaySigned || len(cap.Efforts) < 4 {
			t.Fatalf("%s did not match canonical Claude profile: %+v", id, cap)
		}
		if win, ok := KnownContextWindow(id); !ok || win != 1048576 {
			t.Fatalf("%s context window = %d (%v), want 1048576", id, win, ok)
		}
	}
}

func TestToggleAndReasoningProfilesForGLMKimiDeepSeek(t *testing.T) {
	glmCustom := ModelConfig{Model: "glm-5-custom", Protocol: "anthropic"}
	glmCap := ReasoningCapabilityFor(glmCustom)
	if !reflect.DeepEqual(glmCap.Values(), []string{"auto", "none"}) || glmCap.ThinkingMode != "enabled" {
		t.Fatalf("glm custom anthropic capability = %+v", glmCap)
	}

	kimiCap := ReasoningCapabilityFor(ModelConfig{Model: "kimi-k2.6-custom", Protocol: "openai"})
	if !reflect.DeepEqual(kimiCap.Values(), []string{"auto", "none"}) || kimiCap.ThinkingMode != "enabled" || kimiCap.Replay != reasoning.ReplayToolCalls {
		t.Fatalf("kimi-k2.6 capability = %+v", kimiCap)
	}

	r1Cap := ReasoningCapabilityFor(ModelConfig{Model: "deepseek-r1", Protocol: "openai"})
	if r1Cap.Replay != reasoning.ReplayToolCalls {
		t.Fatalf("deepseek-r1 replay = %v, want ReplayToolCalls", r1Cap.Replay)
	}

	hy4Cap := ReasoningCapabilityFor(ModelConfig{Model: "hy4.1-flash", Protocol: "openai"})
	if !reflect.DeepEqual(hy4Cap.Values(), []string{"auto", "none", "high"}) || hy4Cap.DisableEffort != "none" {
		t.Fatalf("hy4.1-flash capability = %+v", hy4Cap)
	}
	if win, ok := KnownContextWindow("hy4.1-flash"); !ok || win != 1048576 {
		t.Fatalf("hy4.1-flash context window = %d (%v), want 1048576", win, ok)
	}

	qwenCap := ReasoningCapabilityFor(ModelConfig{Model: "qwen3-coder", Protocol: "openai"})
	if !reflect.DeepEqual(qwenCap.Values(), []string{"auto", "none"}) || qwenCap.ThinkingMode != "enable_thinking" {
		t.Fatalf("qwen3 capability = %+v", qwenCap)
	}
}

func TestPrefixNormalizationForBedrockAndNoHyphenGLM(t *testing.T) {
	bedrock := ModelConfig{Model: "us.anthropic.claude-sonnet-4-6-v1:0", Protocol: "anthropic"}
	if cap := ReasoningCapabilityFor(bedrock); cap.ThinkingMode != "adaptive" || cap.Replay != reasoning.ReplaySigned {
		t.Fatalf("bedrock claude capability = %+v", cap)
	}
	if win, ok := KnownContextWindow("glm5.3"); !ok || win != 1048576 {
		t.Fatalf("glm5.3 context window = %d (%v), want 1048576", win, ok)
	}
	if mode := ReasoningCapabilityFor(ModelConfig{Model: "glm5.3", Protocol: "openai"}).ThinkingMode; mode != "enabled" {
		t.Fatalf("glm5.3 thinking mode = %q, want enabled", mode)
	}
}

func TestBaseModelInheritsCapabilitiesAndRoundTrips(t *testing.T) {
	cfg := Config{
		Providers: []ProviderConfig{{
			Name:    "corp",
			BaseURL: "https://corp.example/v1",
			Models: []ModelDefinition{{
				Name:            "glm",
				Model:           "tencent-glm5.3",
				BaseModel:       "glm-5.3",
				ReasoningEffort: "high",
			}},
		}},
	}
	if err := Validate(&cfg); err != nil {
		t.Fatalf("Validate with base_model failed: %v", err)
	}
	model := cfg.ActiveModelConfig()
	if model.Model != "tencent-glm5.3" || model.BaseModel != "glm-5.3" {
		t.Fatalf("unexpected model/base_model: %+v", model)
	}
	if model.EffectiveContextWindow() != 1048576 {
		t.Fatalf("context window = %d, want 1048576 via base_model", model.EffectiveContextWindow())
	}
	if !model.EffectiveVision() {
		t.Fatal("expected Vision=true inherited via base_model glm-5.3")
	}
	cap := ReasoningCapabilityFor(model)
	if !reflect.DeepEqual(cap.Values(), []string{"auto", "low", "high", "max"}) || cap.ThinkingMode != "enabled" {
		t.Fatalf("base_model reasoning capability = %+v", cap)
	}

	// Reject whitespace in base_model.
	bad := Config{
		Providers: []ProviderConfig{{
			Name:   "corp",
			Models: []ModelDefinition{{Model: "custom", BaseModel: "glm 5"}},
		}},
	}
	if err := Validate(&bad); err == nil {
		t.Fatal("expected validation error for base_model with whitespace")
	}
}

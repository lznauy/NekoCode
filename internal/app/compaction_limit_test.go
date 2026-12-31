package app

import (
	"testing"

	"nekocode/internal/config"
	"nekocode/provider/reasoning"
)

func TestCompactionOutputLimitAdaptsToReasoningAndWindow(t *testing.T) {
	// Large window with explicit thinking disable switch gets 8192.
	disableable := config.ModelConfig{Model: "deepseek-v4-pro", ContextWindow: 1048576}
	if got := compactionOutputLimit(disableable, reasoning.Settings{DisableEffort: "none", ThinkingMode: "enabled"}); got != 8192 {
		t.Fatalf("disableable 1M model limit = %d, want 8192", got)
	}

	// Large window without an explicit thinking disable switch reserves 16384 for reasoning + summary.
	alwaysThink := config.ModelConfig{Model: "deepseek-r1", ContextWindow: 1048576}
	if got := compactionOutputLimit(alwaysThink, reasoning.Settings{}); got != 16384 {
		t.Fatalf("non-disableable 1M model limit = %d, want 16384", got)
	}

	// Smaller windows scale down proportionally so batch input room is preserved.
	small := config.ModelConfig{Model: "custom-small", ContextWindow: 16384}
	if got := compactionOutputLimit(small, reasoning.Settings{}); got != 2048 {
		t.Fatalf("16K window limit = %d, want 2048", got)
	}
	medium := config.ModelConfig{Model: "custom-medium", ContextWindow: 32000}
	if got := compactionOutputLimit(medium, reasoning.Settings{}); got != 4000 {
		t.Fatalf("32K window limit = %d, want 4000", got)
	}
}

func TestMainOutputLimitAndCeiling(t *testing.T) {
	large := config.ModelConfig{Model: "deepseek-v4.1-flash", ContextWindow: 1048576}
	if got := mainOutputLimit(large, reasoning.Settings{Effort: "max"}); got != 65536 {
		t.Fatalf("1M max-effort main limit = %d, want 65536", got)
	}
	if got := mainOutputLimit(large, reasoning.Settings{Effort: "low"}); got != 32768 {
		t.Fatalf("1M low-effort main limit = %d, want 32768", got)
	}
	if got := large.MaxOutputCeiling(); got != 131072 {
		t.Fatalf("1M output ceiling = %d, want 131072", got)
	}

	medium := config.ModelConfig{Model: "custom-128k", ContextWindow: 131072}
	if got := mainOutputLimit(medium, reasoning.Settings{Effort: "max"}); got != 32768 {
		t.Fatalf("128KiB max-effort should keep 32768, got %d", got)
	}

	override := config.ModelConfig{Model: "deepseek-v4.1-flash", ContextWindow: 1048576, MaxTokens: 48000}
	if got := mainOutputLimit(override, reasoning.Settings{Effort: "max"}); got != 48000 {
		t.Fatalf("explicit MaxTokens override = %d, want 48000", got)
	}
	if got := override.MaxOutputCeiling(); got != 48000 {
		t.Fatalf("explicit MaxTokens ceiling = %d, want 48000", got)
	}
}

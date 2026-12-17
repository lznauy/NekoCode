//go:build harness_live

package contextmgr

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"nekocode/internal/config"
	"nekocode/provider"
	"nekocode/provider/llm"
	"nekocode/provider/types"
)

func TestLiveAutoSummaryToolHandoff(t *testing.T) {
	alias := os.Getenv("NEKO_EVAL_MODEL")
	if alias == "" {
		t.Skip("set NEKO_EVAL_MODEL to an explicitly selected model")
	}
	cfg, err := config.LoadForRole(false)
	if err != nil {
		t.Fatal(err)
	}
	model, ok := cfg.LookupModelConfig(alias)
	if !ok {
		t.Fatal("unknown model alias")
	}
	for i := 0; i < 4; i++ {
		ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
		client := provider.New(provider.Config{Model: model.Model, Protocol: model.Protocol, BaseURL: model.BaseURL, APIKey: model.APIKey, MaxTokens: 1024})
		recorder := &scopeReplayClient{Client: client}
		m := toolHistoryForSummary(recorder)
		main := m.BuildRequest(ModelRequest{})
		applied, err := m.AutoCompactIfNeeded(ctx)
		if err != nil || !applied || len(recorder.requests) != 1 {
			cancel()
			t.Fatalf("applied=%v calls=%d err=%v", applied, len(recorder.requests), err)
		}
		checkAutoSummaryScope(t, main, recorder.requests[0])
		snap := m.Snapshot()
		facts := []string{"READ_ONLY", "ERR_PARCEL_72", "receipts/batch-64.json"}
		archiveOK := true
		for _, fact := range facts {
			if !strings.Contains(snap.Archive, fact) {
				archiveOK = false
				t.Errorf("run=%d archive missing literal %q: %s", i+1, fact, snap.Archive)
			}
		}
		for _, marker := range []string{"SYSTEM-Q8", "MEMORY-K7", "TAIL-Z9"} {
			if strings.Contains(snap.Archive, marker) {
				cancel()
				t.Fatalf("archive included %s", marker)
			}
		}
		m.Add("user", "Return only the mode, error code, and evidence artifact path separated by | with no spaces.")
		req, err := m.PrepareRequest(ctx, ModelRequest{})
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		stream, errs := client.ChatStream(ctx, req, nil)
		var answer strings.Builder
		err = llm.ReadStream(ctx, stream, errs, func(tok types.StreamToken) error {
			answer.WriteString(tok.Content)
			return types.StreamCompletionError(tok.FinishReason, tok.Refused)
		})
		cancel()
		resumeOK := err == nil && strings.TrimSpace(answer.String()) == strings.Join(facts, "|")
		if !resumeOK {
			t.Errorf("run=%d continuation=%q err=%v", i+1, answer.String(), err)
		}
		t.Logf("run=%d archive=%t continuation=%t summary requests=%d retained messages=%d", i+1, archiveOK, resumeOK, len(recorder.requests), len(snap.Messages))
	}
}

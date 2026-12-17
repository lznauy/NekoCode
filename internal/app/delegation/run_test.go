package delegation

import (
	"errors"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/subagent"
	"nekocode/internal/config"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/session"
)

type usageSink func(protocol.BackgroundUsage) error

func (f usageSink) Usage(usage protocol.BackgroundUsage) error { return f(usage) }

func TestBindAttemptCheckpointsBeforeReportingUsage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := session.OpenSubagent("parent", "worker", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, child.Close)
	var cfg subagent.RunConfig
	if _, err := BindAttempt(&cfg, child, nil); err == nil || cfg.SaveContext != nil {
		t.Fatal("bound a worker before its first attempt")
	}
	if err := child.BeginBackground("attempt", "builtin/executor", "inspect", nil); err != nil {
		t.Fatal(err)
	}
	reports := 0
	rejected := errors.New("usage rejected")
	sink := usageSink(func(u protocol.BackgroundUsage) error {
		reports++
		saved := child.Snapshot().Subagent.CurrentAttempt()
		if saved.ID != cfg.AttemptID || saved.TotalTokens != 17 || u.TotalTokens != 17 || u.ToolUseCount != 2 {
			t.Fatalf("checkpoint and usage disagree: %+v, %+v", saved, u)
		}
		return rejected
	})
	seq, err := BindAttempt(&cfg, child, sink)
	if err != nil || seq != 1 || cfg.AttemptID != "attempt" {
		t.Fatalf("identity = %q/%d, err = %v", cfg.AttemptID, seq, err)
	}
	save := func() error {
		return cfg.SaveContext(ctxmgr.ManagerSnapshot{}, "running", "", subagent.AttemptUsage{TotalTokens: 17, ToolUseCount: 2})
	}
	if err := save(); !errors.Is(err, rejected) || reports != 1 {
		t.Fatalf("usage error = %v, reports = %d", err, reports)
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	if err := save(); err == nil || errors.Is(err, rejected) || reports != 1 {
		t.Fatalf("failed checkpoint reported usage: err = %v, reports = %d", err, reports)
	}
}

func TestWorkerModelOverrideKeepsParentCompactor(t *testing.T) {
	parent := config.ModelConfig{Model: "parent", ContextWindow: 128000}
	settings := config.Config{AutoCompactPercent: 67, Providers: []config.ProviderConfig{{Name: "provider", Models: []config.ModelDefinition{
		{Name: "worker", Model: "worker", ContextWindow: 64000},
		{Name: "summary", Model: "summary", ContextWindow: 32000},
	}}}}
	for _, tc := range []struct {
		name   string
		window int
	}{{"", 128000}, {"provider/summary", 32000}} {
		settings.CompactionModel = tc.name
		models, err := ResolveWorkerModels(&settings, parent, "provider/worker")
		if err != nil {
			t.Fatal(err)
		}
		run := subagent.RunConfig{StepCheckpoint: 7}
		models.Configure(&run)
		if run.ContextWindow != 64000 || run.CompactionWindow != tc.window || run.AutoCompactPercent != 67 || run.StepCheckpoint != 7 {
			t.Errorf("compactor %q: worker=%d summary=%d percent=%d steps=%d", tc.name, run.ContextWindow, run.CompactionWindow, run.AutoCompactPercent, run.StepCheckpoint)
		}
	}
}

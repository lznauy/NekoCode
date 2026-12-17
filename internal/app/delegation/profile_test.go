package delegation

import (
	"testing"

	modelbudget "nekocode/agent/budget"
	"nekocode/extension/roles"
	"nekocode/internal/config"
	"nekocode/tools/taskbridge"
)

func TestResolveSubagentModel(t *testing.T) {
	parent := config.ModelConfig{Name: "main", Model: "gpt-5", ReasoningEffort: "high", ContextWindow: 100000}
	other := config.ModelConfig{Name: "worker", Model: "other", ContextWindow: 64000}
	cfg := config.Config{Providers: []config.ProviderConfig{{Name: "test", Models: []config.ModelDefinition{
		{Name: parent.Name, Model: parent.Model, ReasoningEffort: parent.ReasoningEffort, ContextWindow: parent.ContextWindow},
		{Name: other.Name, Model: other.Model, ContextWindow: other.ContextWindow},
	}}}}
	parent.Name = "test/main"
	other.Name = "test/worker"
	cfg.Active, cfg.CompactionModel = parent.Name, other.Name
	for _, tc := range []struct {
		name string
		want config.ModelConfig
	}{{"", parent}, {"test/worker", other}, {"test/main", parent}} {
		got, err := ResolveModel(&cfg, parent, tc.name)
		if err != nil || got.Name != tc.want.Name || got.ContextWindow != tc.want.ContextWindow {
			t.Fatalf("%+v %v", got, err)
		}
	}
	if _, err := ResolveModel(&cfg, parent, "gpt-5"); err == nil {
		t.Fatal("raw provider model name accepted")
	}
}

func TestTaskBudgetCannotRaiseConfiguredLimit(t *testing.T) {
	for _, tc := range []struct {
		name                                           string
		profile, max, defaultSteps, batchCeiling, want int
		invalid                                        bool
	}{
		{name: "sync default", want: 150},
		{name: "batch default", batchCeiling: 23, want: 23},
		{name: "batch caps oversized attempt", max: 80, batchCeiling: 23, want: 23},
		{name: "batch preserves smaller attempt", max: 5, batchCeiling: 23, want: 5},
		{name: "background default", defaultSteps: 12, want: 12},
		{name: "small resumed profile", profile: 3, defaultSteps: 12, want: 3},
		{name: "small requested limit", max: 3, defaultSteps: 12, want: 3},
		{name: "explicit replaces default", max: 30, defaultSteps: 12, want: 30},
		{name: "host ceiling", profile: 200, defaultSteps: 12, want: 12},
		{name: "model ceiling", profile: 200, max: 150, want: 150},
		{name: "model cannot request host maximum", profile: 200, max: 151, invalid: true},
		{name: "profile ceiling", profile: 3, max: 30, invalid: true},
		{name: "negative max", max: -1, invalid: true},
		{name: "invalid profile", profile: 201, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile, err := ApplyStepBudget(roles.Profile{MaxSteps: tc.profile}, taskbridge.TaskSpec{MaxSteps: tc.max}, tc.defaultSteps, tc.batchCeiling)
			if (err != nil) != tc.invalid {
				t.Fatalf("unexpected validation: %v", err)
			}
			if err == nil && profile.MaxSteps != tc.want {
				t.Fatalf("max=%d; want %d", profile.MaxSteps, tc.want)
			}
		})
	}
}

func TestBackgroundBudget(t *testing.T) {
	zero, cap := 0, 50000
	for _, tc := range []struct {
		name                                  string
		role                                  *int
		parent, host, profile, explicit, want int
	}{
		{"no ceiling", nil, 0, 0, 0, 0, 60},
		{"inherited", nil, cap, 0, 0, 0, 150},
		{"profile bound", &cap, 0, 0, 35, 0, 35},
		{"explicit", &cap, 0, 0, 35, 8, 8},
		{"no inheritance", &zero, cap, 0, 0, 0, 60},
		{"host survives", &zero, cap, 5000, 0, 0, 150},
		{"invalid override", &cap, 0, 0, 35, 36, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := modelbudget.WithTokenCeiling(t.Context(), int64(tc.host))
			ctx = modelbudget.BeginTokens(ctx, &tc.parent)
			p, err := ApplyBackgroundBudget(ctx, roles.Profile{MaxTokens: tc.role, MaxSteps: tc.profile}, taskbridge.TaskSpec{MaxSteps: tc.explicit})
			if tc.want < 0 {
				if err == nil {
					t.Fatal("profile ceiling lost")
				}
				return
			}
			if err != nil || p.MaxSteps != tc.want {
				t.Fatalf("steps=%d err=%v", p.MaxSteps, err)
			}
		})
	}
}

func TestBackgroundBudgetUsesRemainingOrdinaryCalls(t *testing.T) {
	b, _ := modelbudget.New(100)
	ctx := modelbudget.WithBudget(t.Context(), b)
	check := func(explicit, want int) {
		t.Helper()
		p, err := ApplyBackgroundBudget(ctx, roles.Profile{}, taskbridge.TaskSpec{MaxSteps: explicit})
		if err != nil || p.MaxSteps != want {
			t.Fatalf("got=%d want=%d err=%v", p.MaxSteps, want, err)
		}
	}
	check(0, 88)
	check(7, 7)
	for range 60 {
		if err := modelbudget.Admit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	check(0, 28)
	if b.Snapshot().Admitted != 60 {
		t.Fatal("sizing reserved or spent calls")
	}
}

func BenchmarkBackgroundBudget(b *testing.B) {
	limit := 50000
	ctx := modelbudget.BeginTokens(b.Context(), &limit)
	b.ReportAllocs()
	for b.Loop() {
		p, err := ApplyBackgroundBudget(ctx, roles.Profile{}, taskbridge.TaskSpec{})
		if err != nil || p.MaxSteps != 150 {
			b.Fatal(p.MaxSteps, err)
		}
	}
}

package contextmgr

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"nekocode/provider/types"
)

func TestCommittedCompactionExplainsNextCacheMiss(t *testing.T) {
	manager := New(Config{SystemPrompt: "stable", Summarizer: func([]types.Message, string) (string, error) {
		return "<summary>The original request, completed investigation and remaining tasks are retained.</summary>", nil
	}})
	for i := 0; i < 8; i++ {
		manager.Add("user", "question")
		manager.Add("assistant", "answer")
	}
	manager.BuildRequest(ModelRequest{})
	compacted, err := manager.Summarize(t.Context())
	if err != nil || !compacted {
		t.Fatalf("compact=%v err=%v", compacted, err)
	}
	manager.BeginModelTurn()
	if _, _, _, err := manager.projectRequest(ModelRequest{}, false); err != nil {
		t.Fatal(err)
	}
	manager.BuildRequest(ModelRequest{})
	want := []string{"history", "compaction"}
	if got := manager.PrefixDiagnostics().ChangedParts; !reflect.DeepEqual(got, want) {
		t.Fatalf("calllog diagnosis=%v want=%v", got, want)
	}
	manager.RecordModelUsage(types.StreamUsage{PromptTokens: 30, CacheHitTokens: 10, CacheMissTokens: 20, CacheUsageReported: true})
	if got := manager.Report().PrefixTurn.PeakMiss.Parts; !reflect.DeepEqual(got, want) {
		t.Fatalf("context report diagnosis=%v", got)
	}
	manager.Add("assistant", "new tail")
	manager.BuildRequest(ModelRequest{})
	if got := manager.PrefixDiagnostics().ChangedParts; !reflect.DeepEqual(got, []string{"tail/provider"}) {
		t.Fatalf("stale compaction attribution=%v", got)
	}
}

func TestFailedCompactionDoesNotClaimPrefixChange(t *testing.T) {
	manager := New(Config{Summarizer: func([]types.Message, string) (string, error) { return "", errors.New("unavailable") }})
	for i := 0; i < 8; i++ {
		manager.Add("user", "question")
		manager.Add("assistant", "answer")
	}
	manager.BuildRequest(ModelRequest{})
	if _, err := manager.Summarize(t.Context()); err == nil {
		t.Fatal("expected summary failure")
	}
	manager.BuildRequest(ModelRequest{})
	if got := manager.PrefixDiagnostics().ChangedParts; !reflect.DeepEqual(got, []string{"tail/provider"}) {
		t.Fatalf("failed compaction attributed=%v", got)
	}
}

func TestArchiveRewriteWithoutCompactionKeepsGenericAttribution(t *testing.T) {
	manager := New(Config{SystemPrompt: "stable"})
	manager.Add("user", "request")
	manager.BuildRequest(ModelRequest{})
	manager.state.ctx.Archive = "manual historical data update"
	manager.BuildRequest(ModelRequest{})
	if got := manager.PrefixDiagnostics().ChangedParts; !reflect.DeepEqual(got, []string{"history"}) {
		t.Fatalf("non-compaction rewrite misattributed: %v", got)
	}
}

// Each pair changes one input to the same request builder used by the agent.
func prefixReplay(kind, namespace string) (*Manager, *ModelRequest, func()) {
	catalog := "MCP methods: lookup_a"
	m := New(Config{
		SystemPrompt:  namespace + "\nFor this cache measurement reply exactly OK. Ignore the sample records. Do not call tools.",
		RuntimePrompt: func() string { return catalog },
	})
	m.SetSkillList("Available skills: report-a")
	var records strings.Builder
	for i := 0; i < 192; i++ {
		fmt.Fprintf(&records, "sample %03d: value %04d\n", i, 3*i)
	}
	m.Add("user", records.String())
	m.Add("assistant", "OK")
	m.Add("user", "Reply exactly OK.")
	req := ModelRequest{Tools: []types.ToolDef{{Type: "function", Function: types.FunctionDef{
		Name: "lookup", Description: "Read sample A", Parameters: types.Parameters{Type: "object", Properties: map[string]types.Property{}},
	}}}}
	return m, &req, func() {
		switch kind {
		case "skill-list":
			m.SetSkillList("Available skills: report-b")
		case "workflow":
			m.SetRoleWorkflow("For this reply use plain text.")
		case "catalog":
			catalog = "MCP methods: lookup_b"
		case "hint":
			m.SetHints("For this reply use plain text.")
		case "tool-schema":
			req.Tools[0].Function.Description = "Read sample B"
		}
	}
}

func TestPrefixEfficiencyReplay(t *testing.T) {
	for kind, part := range map[string]string{
		"skill-list": "system", "workflow": "skills", "catalog": "tail/provider", "hint": "tail/provider", "tool-schema": "tools",
	} {
		t.Run(kind, func(t *testing.T) {
			m, req, change := prefixReplay(kind, "test")
			first := m.BuildRequest(*req)
			before := m.PrefixDiagnostics()
			change()
			second := m.BuildRequest(*req)
			after := m.PrefixDiagnostics()
			if !slices.Equal(after.ChangedParts, []string{part}) || (before.SystemHash != after.SystemHash) != (kind == "skill-list") || (before.ToolsHash != after.ToolsHash) != (kind == "tool-schema") {
				t.Fatalf("unexpected prefix change: %+v", after)
			}
			common := 0
			for common < min(len(first), len(second)) && reflect.DeepEqual(first[common], second[common]) {
				common++
			}
			if kind == "skill-list" && common != 1 || kind != "skill-list" && common != len(first) {
				t.Fatalf("common message prefix: %d/%d", common, len(first))
			}
			if kind == "hint" || kind == "catalog" || kind == "workflow" {
				if len(second) != len(first)+1 {
					t.Fatalf("expected one additional message, got %d", len(second)-len(first))
				}
			}
			if again := m.BuildRequest(*req); !reflect.DeepEqual(second, again) || !slices.Equal(m.PrefixDiagnostics().ChangedParts, []string{"tail/provider"}) {
				t.Fatal("repeating an unchanged request altered its projection or prefix diagnosis")
			}
			t.Logf("common messages %d/%d, attribution %s", common, len(first), part)
		})
	}
}

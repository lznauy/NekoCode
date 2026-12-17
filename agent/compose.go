package agent

import (
	"context"
	"fmt"
	"strings"

	"nekocode/tools/core"
	"nekocode/tools/execution"
)

// Freeze role visibility and request text for the batch. Each invocation binds
// its own dispatch callback so child evidence stays with the correct call.
func (r *toolRunner) composeBridge() *core.ComposeBridge {
	userText := r.agent.run.latestUserText
	methods := map[string]core.ComposeMethod{}
	for _, candidate := range r.agent.deps.toolRegistry.List() {
		if method, ok := candidate.(core.Composable); ok {
			methods[candidate.Name()] = core.ComposeMethod{Positional: method.ComposePositional(), Parameters: candidate.Parameters()}
		}
	}
	_, hasGrep := methods["grep"]
	return &core.ComposeBridge{
		RequestContains:  func(text string) bool { return strings.Contains(userText, text) },
		Methods:          methods,
		CanSearchResults: hasGrep && r.agent.deps.toolExecutor.CheckToolPolicy("grep") == nil,
	}
}

// Evaluate historical records once per run. Keep the original result available for historical questions.
func (a *Agent) recordSourceNotice(ctx context.Context) string {
	if a.deps.toolRegistry == nil || a.deps.ctxMgr == nil {
		return ""
	}
	records := a.deps.ctxMgr.RecordsForRecheck()
	if len(records) == 0 {
		return ""
	}
	executor := a.Executor()
	state := executor.ExecutionState()
	var out strings.Builder
	check := execution.RecordCheck{Remaining: 4 << 20, CanRead: executor.CanReadWithoutApproval}
	for _, record := range records {
		status := state.RecordStatus(ctx, a.deps.toolRegistry.Workspace(), record.Path, &check)
		if status == "" {
			continue
		}
		if out.Len() == 0 {
			out.WriteString("Saved records and observed source status at the start of this run:")
		}
		fmt.Fprintf(&out, "\n%q: %s", record.Path, status)
	}
	return out.String()
}

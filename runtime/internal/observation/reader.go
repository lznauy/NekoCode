// Package observation projects read-only run snapshots for dashboards and metrics.
package observation

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/history"
)

// Source provides the snapshots and capabilities needed for observation.
type Source interface {
	Status() core.RuntimeStatus
	Metrics() protocol.Metrics
	ContextSnapshot() protocol.ContextSnapshot
	CurrentModel() api.ModelSelection
	ModelOptions() ([]api.ModelOption, string)
	ToolNames() []string
}

type Reader struct {
	source  Source
	archive *history.Archive
}

func New(source Source, archive *history.Archive) Reader {
	return Reader{source: source, archive: archive}
}

// Observation is a transport-neutral, read-only projection of the runtime.
// Both the HTTP API (/observe/*) and the headless control surface
// (observe.*) serve these values, so every integration sees the same numbers.
//
// Caveat: run snapshots live in the runtime's bounded in-memory store, so the
// history window is the runtime's retention, not an unbounded log.
const (
	// ObserveWindow describes the bounded retained history, not a time span.
	ObserveWindow = "retained"
	// ObserveRunLimit caps run listings from external observers.
	ObserveRunLimit = 1000
)

// ObservedRunState is the coarse lifecycle bucket used by observers.
type ObservedRunState string

const (
	ObservedIdle      ObservedRunState = "idle"
	ObservedRunning   ObservedRunState = "running"
	ObservedWaiting   ObservedRunState = "waiting"
	ObservedDone      ObservedRunState = "done"
	ObservedFailed    ObservedRunState = "failed"
	ObservedCancelled ObservedRunState = "cancelled"
)

// ObservedRunSummary is the per-run projection used by dashboards.
type ObservedRunSummary struct {
	Delivery   protocol.DeliverySummary `json:"delivery,omitzero"`
	ID         core.RunID               `json:"id"`
	Status     core.RunStatus           `json:"status"`
	State      ObservedRunState         `json:"state"`
	Source     core.SourceRef           `json:"source"`
	Phase      string                   `json:"phase,omitempty"`
	StartedAt  time.Time                `json:"started_at"`
	FinishedAt *time.Time               `json:"finished_at,omitempty"`
	DurationMS int64                    `json:"duration_ms"`
	Tools      int                      `json:"tools"`
	ToolErrors int                      `json:"tool_errors"`
	SubAgents  int                      `json:"subagents"`
	Approvals  int                      `json:"approvals"`
	EventCount int                      `json:"event_count"`
}

// RunStats aggregates the in-memory run window.
type RunStats struct {
	Total      int `json:"total"`
	Active     int `json:"active"`
	Done       int `json:"done"`
	Failed     int `json:"failed"`
	Cancelled  int `json:"cancelled"`
	Tools      int `json:"tools"`
	ToolErrors int `json:"tool_errors"`
}

// ObserveOverview is the landing payload shared by every integration.
//
// Metrics carries one MetricsSnapshot: Turn* fields describe the most recent
// turn, not a historical run.
type ObserveOverview struct {
	GeneratedAt  time.Time                `json:"generated_at"`
	Window       string                   `json:"window"`
	Runtime      core.RuntimeStatus       `json:"runtime"`
	Metrics      protocol.Metrics         `json:"metrics"`
	Context      protocol.ContextSnapshot `json:"context"`
	Model        api.ModelSelection       `json:"model"`
	ModelCatalog []api.ModelOption        `json:"model_catalog,omitempty"`
	Capabilities core.CapabilityManifest  `json:"capabilities"`
	Runs         RunStats                 `json:"runs"`
	Sources      map[string]int           `json:"sources"`
}

// ToolActivity is one tool invocation without arguments or output.
type ToolActivity struct {
	CallID     string          `json:"call_id,omitempty"`
	Name       string          `json:"name"`
	Status     core.ToolStatus `json:"status"`
	IsError    bool            `json:"is_error,omitempty"`
	SubAgentID string          `json:"subagent_id,omitempty"`
	StartedAt  time.Time       `json:"started_at"`
	FinishedAt *time.Time      `json:"finished_at,omitempty"`
	DurationMS int64           `json:"duration_ms"`
}

// ObservedRunDetail is one run with privacy-safe activity.
type ObservedRunDetail struct {
	Run       ObservedRunSummary  `json:"run"`
	Tools     []ToolActivity      `json:"tools"`
	Todos     int                 `json:"todos"`
	SubAgents []core.SubAgentView `json:"subagents,omitempty"`
}

// ObservedRunFilter narrows RunSummaries for observers.
type ObservedRunFilter struct {
	Limit  int
	State  ObservedRunState
	Source string
}

// RunStateOf maps a run status onto its observer bucket.
func RunStateOf(status core.RunStatus) ObservedRunState {
	switch status {
	case core.RunDone:
		return ObservedDone
	case core.RunFailed:
		return ObservedFailed
	case core.RunCancelled:
		return ObservedCancelled
	case core.RunWaitingApproval, core.RunWaitingQuestion:
		return ObservedWaiting
	case core.RunRunning:
		return ObservedRunning
	default:
		return ObservedIdle
	}
}

// SummarizeObservedRun projects one run without retaining pointers into it.
func SummarizeObservedRun(run core.RunSnapshot) ObservedRunSummary {
	out := ObservedRunSummary{
		Delivery: run.Delivery,
		ID:       run.ID, Status: run.Status, State: RunStateOf(run.Status),
		Source: run.Source, Phase: run.Phase, StartedAt: run.StartedAt,
		SubAgents: len(run.SubAgents),
		Approvals: len(run.Approvals), EventCount: run.EventCount,
	}
	out.Tools = len(run.Tools)
	for _, tool := range run.Tools {
		if tool.IsError || tool.Status == core.ToolBlocked {
			out.ToolErrors++
		}
	}
	if run.FinishedAt != nil {
		finish := *run.FinishedAt
		// Old recordings may have supplied the start time after the terminal
		// event. Fall back to the newest event only if it is consistent.
		if finish.Before(run.StartedAt) {
			finish = run.UpdatedAt
		}
		if !finish.Before(run.StartedAt) {
			out.FinishedAt = &finish
		}
	}
	out.DurationMS = observedDuration(out)
	return out
}

func observedDuration(out ObservedRunSummary) int64 {
	if out.StartedAt.IsZero() {
		return 0
	}
	if out.FinishedAt != nil {
		return max(out.FinishedAt.Sub(out.StartedAt).Milliseconds(), 0)
	}
	if out.State == ObservedRunning || out.State == ObservedWaiting {
		return max(time.Since(out.StartedAt).Milliseconds(), 0)
	}
	return 0
}

// ObservedRuns returns compact run projections, newest first. Filtering
// happens before limiting: a caller asking for failures must not miss older
// failures just because the newest runs happened to succeed.
func (r Reader) ObservedRuns(filter ObservedRunFilter) []ObservedRunSummary {
	limit := filter.Limit
	if limit <= 0 {
		limit = 200
	}
	rows := history.Scan(r.archive, ObserveRunLimit, SummarizeObservedRun)
	out := make([]ObservedRunSummary, 0, min(rows.Capacity(), limit))
	for summary := range rows.All {
		if filter.State != "" && summary.State != filter.State {
			continue
		}
		if filter.Source != "" && summary.Source.Kind != filter.Source {
			continue
		}
		out = append(out, summary)
		if len(out) >= limit {
			break
		}
	}
	return out
}

// ObservedRun returns one run with privacy-safe activity.
func (r Reader) ObservedRun(runID core.RunID) (ObservedRunDetail, bool) {
	return history.Project(r.archive, runID, observedDetail)
}

func observedDetail(run core.RunSnapshot) ObservedRunDetail {
	tools := make([]ToolActivity, 0, len(run.Tools))
	for _, tool := range run.Tools {
		item := ToolActivity{
			CallID: tool.CallID, Name: tool.Name, Status: tool.Status,
			IsError: tool.IsError, SubAgentID: tool.SubAgentID,
			StartedAt: tool.StartedAt, FinishedAt: core.CloneTime(tool.FinishedAt),
		}
		if !tool.StartedAt.IsZero() && tool.FinishedAt != nil {
			item.DurationMS = max(tool.FinishedAt.Sub(tool.StartedAt).Milliseconds(), 0)
		}
		tools = append(tools, item)
	}
	// Select metadata explicitly: the full task view also contains prompt text.
	subagents := make([]core.SubAgentView, 0, len(run.SubAgents))
	for _, agent := range run.SubAgents {
		subagents = append(subagents, core.SubAgentView{
			ID: agent.ID, SessionID: agent.SessionID, Profile: agent.Profile,
			AttemptID: agent.AttemptID, AttemptSeq: agent.AttemptSeq,
			Skills: append([]string(nil), agent.Skills...), Color: agent.Color, Phase: agent.Phase,
			Status: agent.Status, Active: agent.Active, Summary: agent.Summary,
			StartedAt: agent.StartedAt, UpdatedAt: agent.UpdatedAt, FinishedAt: core.CloneTime(agent.FinishedAt),
		})
	}
	return ObservedRunDetail{
		Run: SummarizeObservedRun(run), Tools: tools,
		Todos: len(run.Todos), SubAgents: subagents,
	}
}

// Both overview and Prometheus fold the same bounded history directly.
func (r Reader) runStats() (RunStats, map[string]int) {
	stats := RunStats{}
	sources := map[string]int{}
	rows := history.Scan(r.archive, ObserveRunLimit, SummarizeObservedRun)
	for run := range rows.All {
		switch run.State {
		case ObservedRunning, ObservedWaiting:
			stats.Active++
		case ObservedDone:
			stats.Done++
		case ObservedFailed:
			stats.Failed++
		case ObservedCancelled:
			stats.Cancelled++
		}
		stats.Total++
		stats.Tools += run.Tools
		stats.ToolErrors += run.ToolErrors
		if run.Source.Kind != "" {
			sources[run.Source.Kind]++
		}
	}
	return stats, sources
}

// ObservedOverview aggregates the in-memory run window with the current
// runtime state. It is the single source behind /observe/overview and
// headless observe.overview.
func (r Reader) ObservedOverview() ObserveOverview {
	status := r.source.Status()
	caps := status.Capabilities
	overview := ObserveOverview{
		GeneratedAt: time.Now(), Window: ObserveWindow,
		Runtime: status, Capabilities: caps,
	}
	if caps.Metrics {
		overview.Metrics = r.source.Metrics()
	}
	if caps.Context {
		overview.Context = r.source.ContextSnapshot()
	}
	if caps.Models {
		overview.Model = r.source.CurrentModel()
	}
	if caps.ModelCatalog {
		overview.ModelCatalog, _ = r.source.ModelOptions()
	}
	// Runs and Sources describe the same retained window: a source histogram
	// over a different span than the totals would make them incomparable.
	overview.Runs, overview.Sources = r.runStats()
	return overview
}

// ObservedSourceKinds returns the distinct source kinds in the run window,
// ordered alphabetically. External UIs use it to build filter menus.
func (r Reader) ObservedSourceKinds() []string {
	seen := make(map[string]bool)
	rows := history.Scan(r.archive, ObserveRunLimit, func(run core.RunSnapshot) string { return run.Source.Kind })
	for kind := range rows.All {
		if kind != "" {
			seen[kind] = true
		}
	}
	names := slices.AppendSeq(make([]string, 0, len(seen)), maps.Keys(seen))
	slices.Sort(names)
	return names
}

// ObservedToolCatalog returns the configured tool names, sorted.
func (r Reader) ObservedToolCatalog() []string {
	names := slices.Clone(r.source.ToolNames())
	slices.Sort(names)
	return names
}

// Prometheus renders the observation state in the text exposition format.
// Gauges describe the current/recent turn; run counters are named *_window
// because they follow the in-memory retention.
func (r Reader) Prometheus() string {
	var b strings.Builder
	status := r.source.Status()
	// Same fold as the JSON overview, so a scrape and an API read always agree.
	stats, _ := r.runStats()
	metric := func(name, help, typ string, value int64) {
		b.WriteString("# HELP ")
		b.WriteString(name)
		b.WriteByte(' ')
		b.WriteString(help)
		b.WriteByte('\n')

		b.WriteString("# TYPE ")
		b.WriteString(name)
		b.WriteByte(' ')
		b.WriteString(typ)
		b.WriteByte('\n')

		b.WriteString(name)
		b.WriteByte(' ')
		b.WriteString(strconv.FormatInt(value, 10))
		b.WriteByte('\n')
	}
	state := 0
	switch status.State {
	case core.RuntimeBusy:
		state = 1
	case core.RuntimeClosed:
		state = 2
	}
	metric("nekocode_runtime_state", "0=ready 1=busy 2=closed", "gauge", int64(state))
	metric("nekocode_runs_active", "Runs currently executing or waiting", "gauge", int64(stats.Active))
	metric("nekocode_runs_done_window", "Completed runs in the in-memory window", "gauge", int64(stats.Done))
	metric("nekocode_runs_failed_window", "Failed runs in the in-memory window", "gauge", int64(stats.Failed))
	metric("nekocode_runs_cancelled_window", "Cancelled runs in the in-memory window", "gauge", int64(stats.Cancelled))
	metric("nekocode_tools_window", "Tool invocations across retained runs", "gauge", int64(stats.Tools))
	metric("nekocode_tool_errors_window", "Tool invocations that failed or were blocked", "gauge", int64(stats.ToolErrors))
	if status.Capabilities.Metrics {
		m := r.source.Metrics()
		metric("nekocode_turn_input_tokens", "Input tokens of the most recent turn", "gauge", int64(m.TurnInput))
		metric("nekocode_turn_cached_tokens", "Cached input tokens of the most recent turn", "gauge", int64(m.TurnCached))
		metric("nekocode_turn_new_tokens", "Uncached input tokens of the most recent turn", "gauge", int64(m.TurnNew))
		metric("nekocode_turn_output_tokens", "Output tokens of the most recent turn", "gauge", int64(m.TurnOutput))
		metric("nekocode_turn_reasoning_tokens", "Reasoning tokens of the most recent turn", "gauge", int64(m.TurnReasoning))
		metric("nekocode_context_tokens", "Tokens currently occupied in the context window", "gauge", int64(m.ContextTokens))
		metric("nekocode_context_budget", "Context window budget", "gauge", int64(m.ContextBudget))
		// Compactions are per session and drop when a session switch restores a
		// smaller count, so this must not be a counter.
		metric("nekocode_compactions_session", "Compactions performed in this session", "gauge", int64(m.CompactCount))
	}
	return b.String()
}

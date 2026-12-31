package agent

import (
	"sync/atomic"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/contextmgr"
	"nekocode/agent/internal/toolpolicy"
	"nekocode/agent/policy"
	"nekocode/protocol"
	"nekocode/provider/types"
)

const steeringChBuffer = 4

const defaultMaxRetries = 2
const maxToolBatchRepairs = 2
const maxOutputLimitRetries = 1

// runState holds the mutable state of a single Run.
type runState struct {
	recordNotice        string
	latestUserText      string // Current run only, replaced by steering.
	preserved           []protocol.PreservedFile
	preservationChecked bool
	guidance            toolpolicy.Guidance
	writeDrafts         toolpolicy.WriteDrafts
	identity            protocol.ExecutionIdentity
	// Keep only the first persistence failure until this run returns.
	evidenceErr error
	// Request projection only; reset each run and invalidated after task tools.
	taskReferences *contextmgr.TaskReferences
	hookStopped    bool
	// Progress and termination.
	step            int               // current iteration, capped by maxAgentSteps
	stopReason      policy.StopReason // why the run stopped; finishRun branches on it
	err             error             // unrecoverable preparation failure
	hasToolResults  bool
	delivery        protocol.DeliverySummary
	recovery        deliveryRecovery
	reserve         modelbudget.DeliveryReserve
	deliveryOnly    bool // current request has no room for another tool round
	partialCloseout bool // the run ended with a partial report

	lastText  string // Latest display text, including non-recordable responses.
	finalText string // Set only by recordAnswer after appending to history.

	// Consecutive Stop hints without intervening tool calls.
	consecutiveHints   int
	toolBatchRepairs   int
	outputLimitRetries int
	lowBudgetWarned    bool

	// Hints staged across phases (UserSubmit/PostToolBatch), merged into the next
	// turn's transient hints.
	pendingHints []policy.Hint
	// Actual tool batches since the last todo update or progress reminder.
	todoBatches      int
	todoTouched      bool
	todoUpdateError  string
	todoUpdateChecks int
	plans            map[string]*planProgress
}

type planProgress struct {
	dispatched        map[string]bool // Task IDs from successful admissions in this run.
	checks, completed int
}

// Dispatches belong to the accepting plan even if the active checklist changes.
func (s *runState) dispatches(id string) map[string]bool {
	if id == "" || s.plans[id] == nil {
		return nil
	}
	return s.plans[id].dispatched
}

// Switching away from a plan must not replenish its correction budget.
func (s *runState) plan(id string) *planProgress {
	if s.plans == nil {
		s.plans = make(map[string]*planProgress)
	}
	if s.plans[id] == nil {
		s.plans[id] = new(planProgress)
	}
	return s.plans[id]
}

func (s *runState) reset() {
	*s = runState{stopReason: policy.StopCompleted}
}

func (a *Agent) recordAnswer(msg types.Message) {
	a.deps.ctxMgr.AddAssistant(msg)
	a.run.finalText = msg.Content
}

// clearFinalState drops the recorded final/last answer, e.g. when the run
// ends without a valid final text (step limit, hook stop, repeated errors).
func (a *Agent) clearFinalState() {
	a.run.lastText = ""
	a.run.finalText = ""
}

func (s *Output) emitPhase(phase string) {
	if s.Phase != nil {
		s.Phase(phase)
	}
}

func (s *Output) emitText(delta string) {
	if s.Text != nil {
		s.Text(delta)
	}
}

// discardText clears the host's streamed answer text for the current turn.
func (s *Output) discardText() {
	if s.ResetText != nil {
		s.ResetText()
	}
}

// tokenMeter accumulates token usage for an agent. Prompt tokens are not
// tracked here — the caller passes the live context occupancy from ctxMgr;
// only completion tokens are accumulated, from LLM stream callbacks (hence
// the atomics: streaming callbacks and the loop run concurrently).
type tokenMeter struct {
	completion atomic.Int64
	promptSnap atomic.Int64
	complSnap  atomic.Int64
}

// llmUsageMeter aggregates provider-reported usage for the current run.
// Unlike tokenMeter, these values describe actual LLM requests and preserve
// whether every input reported a cache split.
type llmUsageMeter struct {
	input        atomic.Int64
	cached       atomic.Int64
	newTokens    atomic.Int64
	output       atomic.Int64
	reasoning    atomic.Int64
	reported     atomic.Int64
	unknownCache atomic.Int64
}

func (m *llmUsageMeter) reset() {
	m.input.Store(0)
	m.cached.Store(0)
	m.newTokens.Store(0)
	m.output.Store(0)
	m.reasoning.Store(0)
	m.reported.Store(0)
	m.unknownCache.Store(0)
}

func (m *llmUsageMeter) record(usage types.StreamUsage) {
	if usage.PromptTokens <= 0 && usage.CompletionTokens <= 0 {
		return
	}
	m.input.Add(int64(max(0, usage.PromptTokens)))
	m.output.Add(int64(max(0, usage.CompletionTokens)))
	m.reasoning.Add(int64(max(0, min(usage.ReasoningTokens, usage.CompletionTokens))))
	if usage.CacheUsageReported {
		m.cached.Add(int64(max(0, usage.CacheHitTokens)))
		m.newTokens.Add(int64(max(0, usage.CacheMissTokens)))
		m.reported.Add(1)
	} else if usage.PromptTokens > 0 {
		m.unknownCache.Add(1)
	}
}

func (m *llmUsageMeter) snapshot() (total, input, cached, fresh, output, reasoning int, cacheReported bool) {
	input = int(m.input.Load())
	cached = int(m.cached.Load())
	fresh = int(m.newTokens.Load())
	output = int(m.output.Load())
	total = input + output
	reasoning = min(int(m.reasoning.Load()), output)
	cacheReported = m.reported.Load() > 0 && m.unknownCache.Load() == 0
	return
}

func (m *tokenMeter) addCompletion(completion int) {
	m.completion.Add(int64(completion))
}

// total reports cumulative usage: live context occupancy plus all
// completion tokens seen so far.
func (m *tokenMeter) total(contextTokens int) (prompt, completion int) {
	return contextTokens, int(m.completion.Load())
}

// turn reports usage since the last snapshot (i.e. the current run).
func (m *tokenMeter) turn(contextTokens int) (prompt, completion int) {
	return contextTokens - int(m.promptSnap.Load()), int(m.completion.Load() - m.complSnap.Load())
}

// snapshot records the baseline for turn() at the start of a run.
func (m *tokenMeter) snapshot(contextTokens int) {
	m.promptSnap.Store(int64(contextTokens))
	m.complSnap.Store(m.completion.Load())
}

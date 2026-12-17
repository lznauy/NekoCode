// Package agent implements the Reason-Execute-Feedback loop independently of
// product extensions and interaction transports. New accepts all mandatory and
// optional capabilities through Config; runtime/agentrunner is the standard
// bridge to the transport-neutral runtime.
package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/internal/kernel"
	"nekocode/agent/internal/toolpolicy"
	aggov "nekocode/agent/policy"
	"nekocode/internal/calllog"
	"nekocode/internal/duration"
	logger "nekocode/internal/logging"
	"nekocode/protocol"
	"nekocode/provider/llm"
	"nekocode/provider/types"
	"nekocode/session/checkpoint"
	"nekocode/tools"
	"nekocode/tools/execution"
	runner "nekocode/tools/executor"
	"nekocode/tools/permission"
)

// Config contains the dependencies and optional behavior of an Agent.
type Config struct {
	// BeforeToolDispatch persists the model's call intent before side effects.
	BeforeToolDispatch     func() error
	MaxTokens              *int
	MaxSteps               int
	MaxConcurrentSubagents int
	// PersistTodos saves the current snapshot while plan updates are serialized.
	// The callback must not mutate todo state.
	PersistTodos func() error
	Context      *ctxmgr.Manager
	Model        llm.Client
	Tools        *tools.Registry
	Policy       *aggov.Policy
	Output       Output
	Interaction  Interaction
	Checkpoints  *checkpoint.Manager
	SessionID    func() string
	// TaskReferences supplies request-only values scoped to the current parent session.
	TaskReferences func(context.Context, string) ctxmgr.TaskReferences
}

// Output contains optional streaming callbacks.
type Output struct {
	Text   func(string)
	Reason func(string)
	Phase  protocol.PhaseFunc
	// ResetText tells the host that text already delivered through Text for
	// the current turn was not an answer and must be discarded.
	ResetText func()
}

// Interaction contains optional application callbacks used by agent tools.
type Interaction struct {
	Confirm protocol.ConfirmFunc
	// ConfirmSource overrides Confirm and may return nil when no handler exists.
	ConfirmSource func() protocol.ConfirmFunc
	Ask           protocol.QuestionFunc
	Todos         protocol.TodoFunc
}

type agentDeps struct {
	beforeToolDispatch func() error
	persistTodos       func() error
	ctxMgr             *ctxmgr.Manager
	llmClient          llm.Client
	toolRegistry       *tools.Registry
	toolExecutor       *runner.Executor
	checkpoints        *checkpoint.Manager
	sessionID          func() string
	taskReferences     func(context.Context, string) ctxmgr.TaskReferences
	gov                *aggov.Policy
}

type Agent struct {
	maxTokens   *int
	maxSteps    int
	runMu       sync.Mutex
	steerMu     sync.Mutex
	steeringRun string
	// Lifecycle.
	life *kernel.Lifecycle

	// Dependencies.
	deps agentDeps

	// Streaming callbacks and model reasoning.
	stream Output

	interactionMu sync.RWMutex
	interaction   Interaction

	// Token accounting.
	tokens   tokenMeter
	llmUsage llmUsageMeter

	// Current run state.
	run runState

	// Policy-block retry gate, persists across runs (reset per run in Reset).
	gate *kernel.Gate

	loopRunner  *loopRunner
	modelRunner *modelRunner
	turnRunner  *turnRunner
	toolRunner  *toolRunner
}

func New(ctx context.Context, cfg Config) *Agent {
	if cfg.MaxSteps <= 0 {
		cfg.MaxSteps = maxAgentSteps
	}
	a := &Agent{
		maxSteps: cfg.MaxSteps,
		life:     kernel.NewLifecycle(ctx, steeringChBuffer),
		deps: agentDeps{
			ctxMgr:             cfg.Context,
			persistTodos:       cfg.PersistTodos,
			beforeToolDispatch: cfg.BeforeToolDispatch,
			llmClient:          cfg.Model,
			toolRegistry:       cfg.Tools,
			toolExecutor:       runner.NewExecutor(cfg.Tools),
			checkpoints:        cfg.Checkpoints,
			sessionID:          cfg.SessionID,
			taskReferences:     cfg.TaskReferences,
		},
		gate: kernel.NewGate(defaultMaxRetries),
	}
	if cfg.MaxTokens != nil {
		limit := *cfg.MaxTokens
		a.maxTokens = &limit
	}
	a.deps.gov = cfg.Policy
	toolpolicy.ObserveExecutor(a.deps.toolExecutor, cfg.Policy, "main")
	a.deps.toolExecutor.SetMaxConcurrentTasks(cfg.MaxConcurrentSubagents)
	a.deps.toolExecutor.ExecutionState().Checkpoints = cfg.Checkpoints
	a.setOutput(cfg.Output)
	a.interaction = cfg.Interaction
	a.deps.toolExecutor.SetConfirmSource(a.confirmHandler)
	a.loopRunner = newLoopRunner(a)
	a.modelRunner = newModelRunner(a)
	a.turnRunner = newTurnRunner(a)
	a.toolRunner = newToolRunner(a)
	if a.deps.ctxMgr != nil {
		a.deps.ctxMgr.SetOutputStore(a.deps.toolExecutor.ExecutionState().OutputStore)
		a.deps.ctxMgr.SetLLMUsageRecorder(func(usage types.StreamUsage) {
			a.AddCompletionTokens(usage.CompletionTokens)
			a.RecordLLMUsage(usage)
		})
	}
	return a
}

func (a *Agent) sessionID() string {
	if a.deps.sessionID == nil {
		return ""
	}
	return a.deps.sessionID()
}

func (a *Agent) Run(input string, images []types.MessageImage, callback RunCallback) *RunResult {
	return a.RunContext(context.Background(), input, images, callback)
}

// RunContext binds caller cancellation and deadlines for the entire owned run.
func (a *Agent) RunContext(ctx context.Context, input string, images []types.MessageImage, callback RunCallback) *RunResult {
	return a.RunWithOptions(ctx, input, images, callback, RunOptions{})
}

// RunWithOptions acquires exclusive ownership before binding any callbacks.
// The previous host bindings are restored on every exit, including cancellation.
func (a *Agent) RunWithOptions(ctx context.Context, input string, images []types.MessageImage, callback RunCallback, opts RunOptions) *RunResult {
	if !a.runMu.TryLock() {
		return &RunResult{Error: fmt.Errorf("agent: another run is active")}
	}
	defer a.runMu.Unlock()
	if opts.Output != nil {
		defer a.BindOutput(*opts.Output)()
	}
	if opts.Interaction != nil {
		defer a.BindInteraction(*opts.Interaction)()
	}
	return a.loopRunner.runWithOptions(ctx, input, images, callback, opts)
}

func (a *Agent) getCtx() context.Context {
	return calllog.WithSession(protocol.WithExecutionIdentity(a.life.Context(), a.run.identity), a.sessionID())
}

func (a *Agent) TrySteer(msg string) error {
	return a.TrySteerPrepared("", msg, nil)
}

// TrySteerPrepared reserves queue capacity before granting access to inputs.
// Preparation completes before the run can observe the steering message.
func (a *Agent) TrySteerPrepared(runID, msg string, prepare func() error, toolImagePaths ...string) error {
	a.steerMu.Lock()
	defer a.steerMu.Unlock()
	if len(toolImagePaths) != 0 && prepare == nil {
		return fmt.Errorf("image steering requires attachment validation")
	}
	if a.steeringRun == "" || (runID != "" && runID != a.steeringRun) || (prepare != nil && runID == "") {
		return fmt.Errorf("the requested model turn is not accepting input; submit a new message")
	}
	queue := a.life.Steering()
	if len(queue) == cap(queue) {
		return fmt.Errorf("steering queue is full; wait for the agent to process an earlier message")
	}
	if prepare != nil {
		if err := prepare(); err != nil {
			return err
		}
	}
	logger.Log("Steer: msg=%q", msg)
	queue <- kernel.SteeringMessage{Text: msg, ToolImagePaths: slices.Clone(toolImagePaths)}
	a.life.ReplaceContext()
	logger.Log("Steer: context replaced")
	return nil
}

func (a *Agent) setSteeringRun(id string) {
	a.steerMu.Lock()
	if id != "" {
		a.life.StartSteering()
	}
	a.steeringRun = id
	a.steerMu.Unlock()
}

func (a *Agent) Abort() {
	logger.Log("Abort: user interrupt requested")
	a.life.Abort()
}

func (a *Agent) Reset() {
	a.life.ResetContextIfCanceled()
	a.run.reset()
	a.gate.Reset()
	if a.deps.toolExecutor != nil {
		a.deps.toolExecutor.ExecutionState().Reads.Reset()
	}

	a.life.Start()
	a.tokens.snapshot(a.contextTokens())
	if a.deps.gov != nil {
		a.deps.gov.ResetRun()
	}
	a.deps.ctxMgr.SetHints("")
	a.llmUsage.reset()
}

func (a *Agent) injectHint(h *aggov.Hint) {
	if h != nil {
		a.run.pendingHints = append(a.run.pendingHints, *h)
	}
}

func (a *Agent) applyTurnHints() {
	a.deps.ctxMgr.SetHints(aggov.FormatHints(a.run.pendingHints))
	a.run.pendingHints = nil
}

func (a *Agent) drainSteering() error {
	var err error
	for {
		select {
		case msg := <-a.life.Steering():
			if a.deps.checkpoints != nil {
				if checkpointErr := a.deps.checkpoints.RotateMessage(msg.Text); checkpointErr != nil {
					err = errors.Join(err, fmt.Errorf("checkpoint steering boundary: %w", checkpointErr))
				}
			}
			a.run.recovery.mode = ""
			a.run.latestUserText = msg.Text
			a.deps.ctxMgr.AddSteering(msg.Text, msg.ToolImagePaths)
			err = errors.Join(err, a.capturePreservedFiles(msg.Text))
		default:
			return err
		}
	}
}

func (a *Agent) PhaseFn() protocol.PhaseFunc {
	return a.stream.Phase
}

func (a *Agent) Governance() *aggov.Policy {
	return a.deps.gov
}

func (a *Agent) AddCompletionTokens(completion int) {
	a.tokens.addCompletion(completion)
}

// RestoreSessionUsage replaces the session total and clears the previous run's
// metrics. Call only between runs, after restoring or clearing the context.
func (a *Agent) RestoreSessionUsage(completion int) {
	a.life.ResetTiming()
	a.tokens.completion.Store(int64(max(0, completion)))
	a.tokens.snapshot(a.contextTokens())
	a.llmUsage.reset()
}

func (a *Agent) RecordLLMUsage(usage types.StreamUsage) {
	a.llmUsage.record(usage)
}

func (a *Agent) TokenUsage() (prompt, completion int) {
	return a.tokens.total(a.contextTokens())
}

func (a *Agent) contextTokens() int {
	return a.deps.ctxMgr.Status().Tokens
}

// Metrics returns one complete operational snapshot for runtime adapters.
func (a *Agent) Metrics() protocol.Metrics {
	status := a.deps.ctxMgr.Status()
	contextTokens := status.Tokens
	prompt, completion := a.tokens.total(contextTokens)
	turnPrompt, turnCompletion := a.tokens.turn(contextTokens)
	turnTotal, turnInput, turnCached, turnNew, turnOutput, turnReasoning, cacheReported := a.llmUsage.snapshot()
	return protocol.Metrics{
		PromptTokens: prompt, CompletionTokens: completion,
		TurnPrompt: turnPrompt, TurnCompletion: turnCompletion,
		TurnTotal: turnTotal, TurnInput: turnInput, TurnCached: turnCached, TurnNew: turnNew,
		TurnOutput: turnOutput, TurnReasoning: turnReasoning, TurnCacheReported: cacheReported,
		ContextTokens: contextTokens, ContextBudget: status.Budget,
		CompactCount: status.CompactCount,
		Duration:     duration.FormatDuration(a.life.Duration()),
	}
}

// Executor exposes the tool executor so callers can configure tool-level
// behavior (confirm/permission/workspace/plan mode) directly, without the
// Agent relaying one setter per option.
func (a *Agent) Executor() *runner.Executor {
	return a.deps.toolExecutor
}

func (a *Agent) ConfirmFn() protocol.ConfirmFunc {
	return a.deps.toolExecutor.ConfirmFn()
}

// BindInteraction installs callbacks for one run and returns a restore
// function. Runtime adapters should defer the returned function.
func (a *Agent) BindInteraction(next Interaction) func() {
	a.interactionMu.Lock()
	previous := a.interaction
	a.interaction = next
	a.interactionMu.Unlock()
	return func() {
		a.interactionMu.Lock()
		a.interaction = previous
		a.interactionMu.Unlock()
	}
}

// BindOutput installs streaming callbacks for one run and restores the
// previous callbacks afterward.
func (a *Agent) BindOutput(next Output) func() {
	previous := a.stream
	a.setOutput(next)
	return func() { a.setOutput(previous) }
}

func (a *Agent) setOutput(output Output) {
	a.stream = output
	a.deps.toolExecutor.SetPhaseFn(output.Phase)
}

// SandboxEngine returns the concrete permission engine shared with tools.
func (a *Agent) SandboxEngine() *permission.Engine {
	return a.deps.toolExecutor.SandboxEngine()
}

func (a *Agent) ToolExecutionState() *execution.ExecutionState {
	return a.deps.toolExecutor.ExecutionState()
}

// ToolInteraction returns the callbacks used by the concrete question and
// todo tools owned by the application composition root.
func (a *Agent) ToolInteraction() (protocol.QuestionFunc, protocol.TodoUpdateFunc) {
	return a.ask, a.updateTodos
}

func (a *Agent) confirmHandler() protocol.ConfirmFunc {
	a.interactionMu.RLock()
	interaction := a.interaction
	a.interactionMu.RUnlock()
	if interaction.ConfirmSource != nil {
		return interaction.ConfirmSource()
	}
	return interaction.Confirm
}

func (a *Agent) confirm(req protocol.ConfirmRequest) protocol.ConfirmReply {
	fn := a.confirmHandler()
	if fn == nil {
		return protocol.Deny()
	}
	return fn(req)
}

func (a *Agent) ask(req protocol.QuestionRequest) protocol.QuestionReply {
	a.interactionMu.RLock()
	fn := a.interaction.Ask
	a.interactionMu.RUnlock()
	if fn == nil {
		return protocol.QuestionReply{Rejected: true}
	}
	return fn(req)
}

func (a *Agent) updateTodos(update protocol.TodoUpdate) (protocol.TodoPlan, error) {
	coordination := protocol.CoordinationFromContext(a.getCtx())
	if coordination.Notification {
		if coordination.GroupID == "" {
			return protocol.TodoPlan{}, fmt.Errorf("completion notification has no plan_id; no changes were applied")
		}
		if update.PlanID != "" && update.PlanID != coordination.GroupID {
			return protocol.TodoPlan{}, fmt.Errorf("completion notification cannot update plan_id %q; allowed plan_id is %q. Retry with that exact plan_id or omit plan_id to use the notification plan; no changes were applied", update.PlanID, coordination.GroupID)
		}
		update.PlanID = coordination.GroupID
	}
	if err := a.getCtx().Err(); err != nil {
		return protocol.TodoPlan{}, err
	}
	// A patch also selects its target. Opening or resuming a saved plan
	// changes the selection, but never clears this request's admissions.
	if !coordination.Notification && !update.SelectOnly && update.PlanID != "" && len(a.run.dispatches(a.run.identity.RunID)) > 0 {
		current := a.deps.ctxMgr.ActiveTodoPlanID()
		if update.PlanID != current && a.planBusy(coordination, update.PlanID) {
			return protocol.TodoPlan{}, fmt.Errorf("plan_id %q has pending background work. Keep this request on plan_id %q. To explicitly reopen the other plan, send its plan_id alone first. No changes were applied", update.PlanID, current)
		}
	}
	plan, err := a.deps.ctxMgr.ApplyTodos(update, a.deps.persistTodos)
	if err != nil {
		return protocol.TodoPlan{}, err
	}
	a.interactionMu.RLock()
	fn := a.interaction.Todos
	a.interactionMu.RUnlock()
	if fn != nil {
		fn(append([]protocol.TodoItem(nil), plan.Items...))
	}
	return plan, nil
}

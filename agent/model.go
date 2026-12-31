package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/contextmgr"
	"nekocode/agent/internal/llmstream"
	"nekocode/agent/internal/toolpolicy"
	"nekocode/agent/mode"
	"nekocode/agent/policy"
	logger "nekocode/internal/logging"
	"nekocode/protocol"
	"nekocode/provider/llm"
	"nekocode/provider/types"
	"nekocode/tools/core"
	"nekocode/tools/execution"
)

const synthesizePrompt = "Based on the information collected above, provide a final answer. Do NOT call any more tools. Output your conclusion directly. Explicitly report unfinished todo steps and blockers; a limit is not task completion."

const fallbackSynthesize = "Unable to produce a final summary — the model is currently unavailable. The task's tool operations may have completed, but the results could not be synthesized. Please try again or check the conversation log for details."

// modelRunner wraps the LLM call for a turn: streaming, retry, response
// classification, and final-answer synthesis.
type modelRunner struct {
	agent *Agent
}

func newModelRunner(agent *Agent) *modelRunner {
	return &modelRunner{agent: agent}
}

func (r *modelRunner) reason(input string) *reasoningResult {
	a := r.agent
	a.stream.emitPhase(protocol.PhaseThinking)

	ctx := a.getCtx()
	result, err := r.callLLMForTool(ctx, input)
	if err != nil {
		a.stream.discardText()
		if errors.Is(err, context.Canceled) && (ctx.Err() != nil || a.life.Finished().Load() || a.run.stopReason == policy.StopInterrupted) {
			return &reasoningResult{Interrupted: true}
		}
		a.run.err = err
		return &reasoningResult{}
	}
	if len(result.ToolCalls) == 0 && strings.TrimSpace(result.Text) == "" {
		a.stream.discardText()
		return &reasoningResult{Action: actionEmptyResponse}
	}
	if len(result.ToolCalls) == 0 {
		result.Text = a.deliveryText(result.Text)
	}
	reasoning := fromLLM(result.ToolCalls, result.Text)
	if reasoning.GarbledToolCall {
		a.stream.discardText()
	}
	reasoning.ReasoningContent = result.Reasoning
	reasoning.ReasoningSignature = result.ReasoningSignature
	reasoning.ReplayBlocks = result.ReplayBlocks
	reasoning.SignedThinking = result.SignedThinking
	return reasoning
}

// Sample the active agent at each request, even when the caller supplied
// observations from a different execution profile.
func (a *Agent) modelContext(ctx context.Context) context.Context {
	ctx = protocol.WithPolicyConfiguration(ctx, a.deps.gov.Configuration())
	ctx = protocol.WithProfileConfiguration(ctx, "")
	return protocol.WithAccessObservation(ctx, a.deps.toolExecutor.AccessObservation())
}

// CompactAfterRun keeps the next request within budget after the workspace
// checkpoint closes. Cancellation of this maintenance step does not change
// the outcome of the finished turn.
func (a *Agent) CompactAfterRun(ctx context.Context) error {
	_, err := a.deps.ctxMgr.AutoCompactIfNeeded(a.modelContext(ctx))
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return nil
	}
	return err
}

// The collector rejects the whole malformed batch before dispatch. Runs may
// spend up to maxToolBatchRepairs ordinary steps to repair malformed tool JSON,
// never a delivery reserve.
func (a *Agent) canRepairToolBatch() bool {
	if a.run.toolBatchRepairs >= maxToolBatchRepairs || a.run.step+1 >= a.maxSteps || a.run.deliveryOnly || !errors.Is(a.run.err, llmstream.ErrToolArguments) || !protocol.OnlyIncompleteResponse(a.run.err) {
		return false
	}
	ctx := a.getCtx()
	budget := modelbudget.FromContext(ctx)
	return ctx.Err() == nil && (budget == nil || budget.Snapshot().WorkRemaining > 0)
}

func (a *Agent) canRetryOutputLimit() bool {
	if a.run.outputLimitRetries >= maxOutputLimitRetries || a.run.step+1 >= a.maxSteps || a.run.deliveryOnly || !errors.Is(a.run.err, protocol.ErrOutputTokenLimit) || !protocol.OnlyIncompleteResponse(a.run.err) {
		return false
	}
	ctx := a.getCtx()
	budget := modelbudget.FromContext(ctx)
	return ctx.Err() == nil && (budget == nil || budget.Snapshot().WorkRemaining > 0)
}

func (r *modelRunner) callLLMForTool(ctx context.Context, input string) (*llmstream.LLMCallResult, error) {
	a := r.agent
	snapshot, _ := mode.FromContext(ctx)
	descriptors := a.deps.toolExecutor.ToolDescriptors()
	// This request spends an ordinary call before a worker can be queued.
	// Admission still checks the live budget after retries or concurrent work.
	if budget := modelbudget.FromContext(ctx); snapshot.Strategy == mode.Delegated && budget != nil && budget.Snapshot().WorkRemaining <= 1 {
		descriptors = slices.DeleteFunc(descriptors, func(d core.Descriptor) bool { return d.Name == "task_submit" })
	}
	toolDefs := core.ToToolDefs(descriptors)
	policyHints, err := r.preModelHints(ctx)
	if err != nil {
		return nil, err
	}
	ctx = a.modelContext(ctx)
	reminder := a.todoProgressReminder(toolDefs)
	hasTodoReminder := len(reminder) > 0
	if a.run.step == 0 {
		a.run.recordNotice = a.recordSourceNotice(ctx)
	}
	if remaining := a.maxSteps - a.run.step; remaining == 20 || remaining == 5 {
		reminder = append(reminder, types.Message{Role: "user", Source: types.MessageSourceHint,
			Content: fmt.Sprintf("This run has %d working steps left, including this one. Use the remaining steps for the user's outstanding requirements and verification. Report any unfinished work accurately.", remaining)})
	}
	if !a.run.lowBudgetWarned {
		if budget := modelbudget.FromContext(ctx); budget != nil {
			snap := budget.Snapshot()
			lowCalls := snap.Limit > 0 && snap.WorkRemaining > 0 && snap.WorkRemaining*5 <= snap.Limit
			lowTokens := snap.ExternalTokenLimit > 0 && snap.ObservedTokens > 0 && snap.ObservedTokens*5 >= snap.ExternalTokenLimit*4
			if lowCalls || lowTokens {
				a.run.lowBudgetWarned = true
				reminder = append(reminder, types.Message{Role: "user", Source: types.MessageSourceHint,
					Content: fmt.Sprintf("Session budget is below 20%% remaining (work calls left: %d/%d). Prioritize integrating existing work, running final verification, and delivering a clear status report over starting broad new subagent explorations.", snap.WorkRemaining, snap.Limit)})
			}
		}
	}
	req := contextmgr.ModelRequest{RecordNotice: a.run.recordNotice, TaskReferences: r.taskReferences(ctx), Tools: toolDefs, PolicyHints: policyHints, ExtraMessages: reminder, OutputTokens: llm.MaxOutputTokensFor(a.deps.llmClient)}
	call, err := r.prepareWorkingRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	toolpolicy.ObserveReadContext(execution.WithExecutionState(ctx, a.deps.toolExecutor.ExecutionState()), call.Messages)

	result, err := llmstream.CallLLMWithRetry(ctx, a.deps.llmClient, func() llmstream.LLMCallOptions {
		call.ContextWindow = a.deps.ctxMgr.Status().Budget
		call.Callbacks = r.streamCallbacks()
		call.CheckDone = a.life.Finished().Load
		call.Source = "main"
		call.SessionID = a.sessionID()
		call.Diagnostics = a.deps.ctxMgr.PrefixDiagnostics
		return call
	})
	if err != nil {
		return nil, err
	}

	if a.run.deliveryOnly && len(result.ToolCalls) > 0 {
		return nil, fmt.Errorf("%w: delivery request returned tool calls", protocol.ErrIncompleteResponse)
	}
	if hasTodoReminder {
		a.run.todoBatches = 0
	}

	if len(result.ToolCalls) > 0 {
		if snapshot.Strategy == mode.Delegated && offersTool(call.ToolDefs, "task_submit") {
			fresh := a.run.step == 0 && !a.run.recovery.active() && !protocol.CoordinationFromContext(ctx).Notification
			toolpolicy.ResolveTaskPrompts(result.ToolCalls, a.run.latestUserText, fresh)
		}
		if isGarbledToolCall(result.Text) || garbledPrefix(result.Text) {
			result.Text = ""
			a.stream.discardText()
		}
		return r.persistToolCalls(result)
	}
	return result, nil
}

func (r *modelRunner) persistToolCalls(result *llmstream.LLMCallResult) (*llmstream.LLMCallResult, error) {
	a := r.agent
	a.deps.ctxMgr.AddAssistant(types.Message{Role: "assistant", Content: result.Text,
		ReasoningContent: result.Reasoning, ReasoningSignature: result.ReasoningSignature, ReplayBlocks: result.ReplayBlocks, SignedThinking: result.SignedThinking,
		ToolCalls: llmstream.ToLLMToolCalls(result.ToolCalls)})
	if save := a.deps.beforeToolDispatch; save != nil {
		if err := save(); err != nil {
			return nil, fmt.Errorf("save tool call before dispatch: %w", err)
		}
	}
	return result, nil
}

// synthesize produces a final answer when the run ended without one (step
// limit, repeated failures): it asks the LLM once for a tool-free summary
// and persists it. On failure or garbled output it falls back to a fixed
// message — no retries: this path fires precisely when the model is already
// misbehaving, so extra calls rarely help. The fallback itself is not
// persisted: it is not a model response, and recording it as one would mark
// an unanswered run as answered, stranding the user message in the context.
func (r *modelRunner) synthesize() string {
	a := r.agent
	if a.run.err != nil {
		return ""
	}
	ctx := a.getCtx()
	summary, err := r.streamSynthesize(ctx)
	text := summary.Content
	if err == nil {
		text = a.deliveryText(text)
	}
	if a.run.err != nil {
		a.stream.discardText()
		return ""
	}
	usable := err == nil && usableFinalText(text)
	garbled := isGarbledToolCall(text)
	if ctx.Err() != nil || a.run.stopReason == policy.StopInterrupted {
		a.stream.discardText()
		a.run.stopReason = policy.StopInterrupted
		return ""
	}
	if !usable {
		a.stream.discardText()
		if errors.Is(err, context.Canceled) || errors.Is(err, modelbudget.ErrExhausted) || errors.Is(err, modelbudget.ErrTokenLimit) {
			a.run.err = err
			return ""
		}
		var budgetErr *contextmgr.RequestBudgetError
		if !errors.Is(err, context.DeadlineExceeded) && (errors.As(err, &budgetErr) || errors.Is(err, protocol.ErrIncompleteResponse)) {
			a.run.err = err
			return ""
		}
		logger.Log("synthesize: LLM summary failed (err=%v), using fallback", err)
		text = fallbackSynthesize
	}
	intent := policy.FinalIntentFinal
	if !usable {
		intent = policy.FinalIntentError
	}
	out := a.resolveStop(policy.TurnResult{Intent: intent, Text: text, Garbled: garbled}, false)
	if out.Action == policy.Terminate {
		a.stopByHook(out.StopReason, out.Reason)
		if out.StopReason != policy.StopCompleted {
			return ""
		}
	}
	text = a.turnRunner.closeAnswer(text)
	if usable {
		summary.Content = text
		a.recordAnswer(summary)
	}
	return text
}

// usableFinalText reports whether text is a non-empty, non-garbled final answer.
func usableFinalText(text string) bool {
	return strings.TrimSpace(text) != "" && !isGarbledToolCall(text)
}

func (r *modelRunner) streamSynthesize(ctx context.Context) (types.Message, error) {
	a := r.agent
	policyHints, err := r.preModelHints(ctx)
	if err != nil {
		return types.Message{}, err
	}
	ctx = a.modelContext(ctx)
	var toolDefs []types.ToolDef
	if a.deps.toolExecutor != nil {
		toolDefs = core.ToToolDefs(a.deps.toolExecutor.ToolDescriptors())
	}
	// Keep active tool definitions on the first synthesis attempt so providers
	// reuse the warm main-conversation KV prefix cache instead of invalidating
	// the entire prompt. Fall back to a strict tool-free call only if tools do
	// not fit the budget or the model ignores the no-tools directive.
	if len(toolDefs) > 0 {
		msg, retryWithoutTools, err := r.runSynthesizeAttempt(ctx, policyHints, toolDefs)
		if err == nil || !retryWithoutTools || ctx.Err() != nil {
			return msg, err
		}
		a.stream.discardText()
		logger.Log("synthesize: retrying without tool definitions (%v)", err)
	}
	msg, _, err := r.runSynthesizeAttempt(ctx, policyHints, nil)
	return msg, err
}

func (r *modelRunner) runSynthesizeAttempt(ctx context.Context, policyHints string, toolDefs []types.ToolDef) (types.Message, bool, error) {
	a := r.agent
	messages, err := a.deps.ctxMgr.PrepareRequest(ctx, contextmgr.ModelRequest{
		RecordNotice:   a.run.recordNotice,
		TaskReferences: r.taskReferences(ctx),
		Tools:          toolDefs,
		PolicyHints:    policyHints,
		OutputTokens:   llm.MaxOutputTokensFor(a.deps.llmClient),
		ExtraMessages:  []types.Message{{Role: "user", Content: synthesizePrompt}},
	})
	if err != nil {
		var budgetErr *contextmgr.RequestBudgetError
		return types.Message{}, len(toolDefs) > 0 && errors.As(err, &budgetErr), err
	}

	result, err := llmstream.CallLLM(a.deps.llmClient, llmstream.LLMCallOptions{
		Ctx:         ctx,
		Messages:    messages,
		ToolDefs:    toolDefs,
		Callbacks:   r.streamCallbacks(),
		Source:      "synthesize",
		SessionID:   a.sessionID(),
		Diagnostics: a.deps.ctxMgr.PrefixDiagnostics,
	})
	if err != nil {
		return types.Message{}, false, err
	}
	if len(result.ToolCalls) != 0 {
		return types.Message{}, len(toolDefs) > 0, fmt.Errorf("%w: final synthesis requested a tool", protocol.ErrIncompleteResponse)
	}
	return types.Message{Role: "assistant", Content: result.Text, ReasoningContent: result.Reasoning, ReasoningSignature: result.ReasoningSignature, SignedThinking: result.SignedThinking, ReplayBlocks: result.ReplayBlocks}, false, nil
}

func (r *modelRunner) preModelHints(ctx context.Context) (string, error) {
	gov := r.agent.deps.gov
	if gov == nil {
		return "", nil
	}
	out := policy.Resolve(gov.BeforeModel(ctx))
	if out.StopReason == policy.StopInterrupted {
		if ctx.Err() == nil {
			r.agent.run.stopReason = policy.StopInterrupted
			r.agent.life.Finished().Store(true)
		}
		return "", context.Canceled
	}
	if out.Action != policy.Continue {
		r.agent.run.err = fmt.Errorf("model request rejected by hook: %s", out.Reason)
		return "", r.agent.run.err
	}
	hints := out.Hints
	if len(hints) == 0 {
		return "", nil
	}
	return policy.FormatHints(hints), nil
}

func (r *modelRunner) streamCallbacks() llmstream.StreamCallbacks {
	a := r.agent
	return llmstream.StreamCallbacks{
		OnText:      a.stream.Text,
		OnTextReset: a.stream.ResetText,
		OnReasoning: a.stream.Reason,
		OnPhase:     a.stream.Phase,
		AddTokens: func(prompt, completion int) {
			a.AddCompletionTokens(completion)
		},
		OnUsage: func(usage types.StreamUsage) {
			a.deps.ctxMgr.RecordModelUsage(usage)
			a.RecordLLMUsage(usage)
			a.run.reserve.Observe(usage.PromptTokens, usage.CompletionTokens)
		},
	}
}

type actionType int

const (
	actionChat actionType = iota
	actionExecuteTool
	actionEmptyResponse
)

type reasoningResult struct {
	Action             actionType
	ActionInput        string
	ToolCalls          []core.ToolCallItem
	TextContent        string
	ReasoningContent   string
	ReasoningSignature string
	ReplayBlocks       []types.ReplayBlock
	SignedThinking     []types.SignedThinkingBlock
	Interrupted        bool
	GarbledToolCall    bool
}

func fromLLM(toolCalls []core.ToolCallItem, text string) *reasoningResult {
	if len(toolCalls) > 0 {
		return &reasoningResult{Action: actionExecuteTool, ToolCalls: toolCalls, TextContent: text}
	}
	if isGarbledToolCall(text) {
		logger.Log("GarbledToolCall: XML leaked (len=%d)", len(text))
		return &reasoningResult{Action: actionChat, GarbledToolCall: true}
	}
	return &reasoningResult{Action: actionChat, ActionInput: text}
}

func (r *modelRunner) taskReferences(ctx context.Context) contextmgr.TaskReferences {
	a := r.agent
	if a.deps.taskReferences == nil {
		return contextmgr.TaskReferences{}
	}
	sessionID := a.sessionID()
	if cached := a.run.taskReferences; cached != nil && cached.SessionID == sessionID {
		return *cached
	}
	refs := a.deps.taskReferences(ctx, sessionID)
	if !refs.Unavailable && ctx.Err() == nil {
		// Keep only the bounded request view, never source metadata or task bodies.
		refs = refs.Snapshot()
		a.run.taskReferences = &refs
	}
	return refs
}

package subagent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	modelbudget "nekocode/agent/budget"
	submission "nekocode/agent/subagent/internal/handoff"
	"nekocode/extension/roles"
	"nekocode/internal/calllog"
	logger "nekocode/internal/logging"
	"nekocode/protocol"
	"nekocode/provider/llm"
	"nekocode/provider/types"
	"nekocode/tools"
	"nekocode/tools/refbridge"
)

const (
	taskToolName                 = "task"
	submitResultToolName         = protocol.SubmitResultTool
	maxSubAgentSteps             = roles.DefaultMaxSteps
	maxCompletionProtocolRetries = 2
	// MaxEvidenceIDs bounds optional parent handoff association work.
	MaxEvidenceIDs = submission.MaxEvidenceIDs
)

type Engine struct {
	llmClient       llm.Client
	toolRegistry    *tools.Registry
	compactionModel llm.Client
}

// Config contains the services shared by subagent runs.
type Config struct {
	LLM             llm.Client
	Tools           *tools.Registry
	CompactionModel llm.Client
}

// New creates a reusable subagent engine.
func New(config Config) *Engine {
	return &Engine{
		llmClient: config.LLM, toolRegistry: config.Tools, compactionModel: config.CompactionModel,
	}
}

func (e *Engine) Run(ctx context.Context, cfg RunConfig) (result *Result, runErr error) {
	identity := protocol.ExecutionFromContext(ctx)
	if identity.RunID == "" {
		identity.RunID = uuid.NewString()
	}
	identity.TaskID, identity.AttemptID = cfg.SubagentID, cfg.AttemptID
	ctx = calllog.WithSession(protocol.WithExecutionIdentity(ctx, identity), cfg.SessionID)
	ctx = modelbudget.BeginTokens(ctx, cfg.Profile.MaxTokens)
	ctx = modelbudget.WithRole(ctx, modelbudget.Work, identity.TaskID+":"+identity.AttemptID)
	if cfg.Profile.MaxSteps < 0 || cfg.Profile.MaxSteps > roles.MaxSteps {
		return nil, fmt.Errorf("max_steps must be between 0 and %d", roles.MaxSteps)
	}
	if len(cfg.SkillNames) != 0 && len(cfg.SkillNames) != len(cfg.SkillContents) {
		return nil, fmt.Errorf("skill names and contents must have matching lengths")
	}
	cfg.SkillNames = append([]string(nil), cfg.SkillNames...)
	cfg.SkillContents = append([]string(nil), cfg.SkillContents...)
	cfg.Profile = roles.Clone(cfg.Profile)
	ctx = protocol.WithProfileConfiguration(ctx, cfg.Profile.ConfigurationHash())
	if e.toolRegistry.Has(submitResultToolName) {
		return nil, fmt.Errorf("sub-agent tool registry contains reserved lifecycle tool name %q", submitResultToolName)
	}
	cfg.guard = newRunGuard()
	profile := cfg.Profile
	subLog := logger.Sub(profile.Name)
	subLog("start: prompt=%q", cfg.Prompt[:min(len(cfg.Prompt), 120)])
	defer func(start time.Time) {
		subLog("done: duration=%v", time.Since(start).Round(time.Millisecond))
	}(time.Now())

	state := newRunState()
	executor, cleanupExecutor := e.newExecutor(cfg)
	defer cleanupExecutor()

	ctxMgr := e.newContextManager(cfg)
	store := executor.ExecutionState().OutputStore
	ctxMgr.SetOutputStore(store)
	ctxMgr.SetLLMUsageRecorder(func(usage types.StreamUsage) {
		state.addTokens(cfg.AddTokens)(usage.PromptTokens, usage.CompletionTokens)
		if cfg.RecordLLMUsage != nil {
			cfg.RecordLLMUsage(usage)
		}
	})

	if cfg.ResumeContext != nil {
		// Refresh trusted instructions rather than restoring old authority.
		restored := *cfg.ResumeContext
		restored.SystemPrompt = buildSystemPrompt(cfg)
		ctxMgr.Restore(restored)
		closeInterruptedTools(ctxMgr, restored.Messages)
	}
	if cfg.Profile.Package != nil {
		ctxMgr.SetSkillList(cfg.SkillList)
	}
	// Mask any inherited reader, including standalone children with no durable identity.
	if cfg.ReviewOnly && cfg.hasReferenceScope(store) && slices.Contains(profile.Tools, "context_refs") && slices.Contains(profile.Tools, "read") {
		cfg.visibleReads = &readPreviews{}
	}
	ctx = refbridge.WithReader(ctx, referenceReader(cfg, ctxMgr, store))
	// The restored tracker is cumulative; the parent records only this run's usage.
	initialUsage := ctxMgr.Status()
	state.initialCacheHit, state.initialCacheMiss = initialUsage.CacheHit, initialUsage.CacheMiss
	ctxMgr.Add("user", buildTaskPrompt(cfg))
	cfg.onRequestPrepared = sync.OnceFunc(func() {
		ctxMgr.RecordSkillWorkflows(cfg.SkillNames, cfg.SkillContents)
	})

	run := &engineRun{
		engine: e, ctx: ctx, cfg: cfg, ctxMgr: ctxMgr, executor: executor,
		state: state, phase: phaseReporter(cfg), log: subLog,
	}
	if err := run.checkpoint("running", nil); err != nil {
		return nil, fmt.Errorf("save subagent: %w", err)
	}
	if cfg.OnStarted != nil {
		cfg.OnStarted()
	}
	defer func() {
		run.appendSharedModifiedFiles(result)
		runErr = run.saveTerminal(ctx, result, runErr)
	}()
	run.phase("Waiting")

	if cfg.ForegroundInterval > 0 {
		var cancel context.CancelFunc
		run.ctx, cancel = context.WithTimeoutCause(ctx, cfg.ForegroundInterval, errForegroundReview)
		defer cancel()
	}
	for !run.stepOnce() {
		if err := run.checkpoint("running", nil); err != nil {
			run.err = fmt.Errorf("save subagent: %w", err)
			break
		}
	}

	// The parent context owns cancellation and the terminal checkpoint. An
	// expired scheduling interval only ends this attempt, after its executor
	// has unwound. Never detach a worker that can still edit the workspace.
	if ctx.Err() == nil && errors.Is(context.Cause(run.ctx), errForegroundReview) &&
		(run.result == nil || run.result.Handoff == nil) &&
		(run.err == nil || errors.Is(run.err, context.DeadlineExceeded) || errors.Is(run.err, context.Canceled)) && !protocol.EvidenceIncomplete(run.err) {
		return run.foregroundPartial(), nil
	}
	return run.finish()
}

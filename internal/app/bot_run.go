package app

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"

	agentcore "nekocode/agent"
	"nekocode/agent/mode"
	"nekocode/extension/a2a"
	"nekocode/protocol"
	"nekocode/provider/types"
)

func (b *Bot) Steer(ctx context.Context, msg string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return b.getAgent().TrySteerPrepared(protocol.ExecutionFromContext(ctx).RunID, msg, nil)
}

// SteerImages receives host-supplied image metadata separately from user text.
func (b *Bot) SteerImages(ctx context.Context, msg string, images []protocol.ImageAttachment) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !slices.Contains(b.ToolNames(), "image_understand") {
		return errors.New("reading images during a turn requires image_understand; attach the image to the next message")
	}
	imagePaths := make([]string, 0, len(images))
	for _, image := range images {
		imagePaths = append(imagePaths, image.Path)
	}
	ag := b.getAgent()
	return ag.TrySteerPrepared(protocol.ExecutionFromContext(ctx).RunID, msg, func() error {
		return grantSteeredImages(b.toolbox.Workspace(), b.sessions.store.CurrentID(), images)
	}, imagePaths...)
}

func (b *Bot) getAgent() *agentcore.Agent {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ag
}

func (b *Bot) Run(ctx context.Context, input string, images []types.MessageImage, host protocol.RunHost) (string, error) {
	if err := b.operations.acquire(ctx, foregroundOperation); err != nil {
		return "", err
	}
	defer b.operations.release()
	admission := ctx
	if ctx.Err() != nil {
		// A cancelled submission still flushes its pre-existing journal tail,
		// under the same writer lease as a normal foreground submission.
		admission = context.WithoutCancel(ctx)
	}
	leaseCtx, releaseTurn, err := b.beginCurrentWrite(admission)
	if err != nil {
		return "", err
	}
	defer releaseTurn()
	if ctx.Err() != nil {
		if base, end, _ := b.sessions.ctxMgr.TranscriptPosition(); end > base {
			return "", errors.Join(ctx.Err(), b.saveSession())
		}
		return "", ctx.Err()
	}
	ctx = leaseCtx
	b.flushPendingProjectReload()
	if submitter, ok := host.(protocol.BackgroundSubmitter); ok {
		ctx = protocol.WithBackgroundSubmitter(ctx, submitter)
	}
	ctx = b.operations.bindHost(ctx, host)

	return b.runAgent(ctx, input, images, host)
}

func checkBackgroundRole(ctx context.Context, scope protocol.TaskRoleScope) error {
	expected := protocol.TaskRoleFromContext(ctx)
	if expected.Role.ID == "" {
		return nil
	}
	if expected.Role != scope.Role || protocol.CoordinationFromContext(ctx).Notification && !expected.Mixed && scope.Mixed {
		return protocol.ErrTaskRoleChanged
	}
	return nil
}

func (b *Bot) runAgent(ctx context.Context, input string, images []types.MessageImage, host protocol.RunHost) (string, error) {
	if err := b.prepareMainRole(); err != nil {
		return "", err
	}
	if protocol.ExecutionFromContext(ctx).RunID == "" {
		ctx = protocol.WithExecutionIdentity(ctx, protocol.ExecutionIdentity{RunID: uuid.NewString()})
	}
	definition, err := b.runMode(ctx, input)
	if err != nil {
		return "", err
	}
	ctx = mode.WithSnapshot(ctx, definition.Snapshot)
	sessionID := b.sessions.store.CurrentID()
	ag := b.getAgent()
	restoreMode, err := ag.Executor().BindInteractionMode(definition.Snapshot)
	if err != nil {
		return "", err
	}
	defer restoreMode()
	// A server becoming ready changes the role digest. Give startup a bounded
	// window before binding a new demand, never rebind an existing receipt.
	if definition.ID == mode.SuperAgent && b.ext != nil && b.role.declared == nil && protocol.TaskRoleFromContext(ctx).Role.ID == "" {
		b.ext.AwaitMCPStartup(ctx)
	}
	scope, err := b.prepareRoleHistory(ctx, protocol.ExecutionFromContext(ctx).RunID)
	if err != nil {
		return "", err
	}
	defer b.sessions.ctxMgr.SetRole(types.MessageActor{RoleIdentity: scope.Role}, nil)
	if err := checkBackgroundRole(ctx, scope); err != nil {
		return "", err
	}
	ctx = protocol.WithTaskRole(ctx, scope)
	ctx = a2a.WithSendScope(ctx)
	if len(images) > 0 && (b.role.declared != nil || scope.Mixed) {
		if err := grantRunImages(b.toolbox.Workspace(), sessionID, images); err != nil {
			return "", err
		}
	}
	options := agentcore.HostOptions(host)
	onStep := host.Step
	prompt := definition.Prompt
	audit := b.sessions.goalForRun(ctx, sessionID, definition.ID)
	if audit != nil {
		b.sessions.goalRunning.Store(true)
		defer b.sessions.goalRunning.Store(false)
		prompt += "\n" + audit.prompt()
		ctx, onStep = audit.bind(ctx, host, &options)
	}
	b.sessions.ctxMgr.SetRuntimePolicy(prompt)
	defer b.sessions.ctxMgr.SetRuntimePolicy("")
	result, checkpointErr := b.sessions.runWithCheckpoint(sessionID, input, func() *agentcore.RunResult {
		return ag.RunWithOptions(ctx, input, images, onStep, options)
	})
	if result == nil {
		return "", checkpointErr
	}
	compactionErr := ag.CompactAfterRun(ctx)
	var saveErr error
	if audit != nil {
		saveErr = b.commitGoalRun(audit, result, ctx.Err(), errors.Join(checkpointErr, compactionErr))
		if status, ok := host.(interface{ GoalStatus(string) }); ok && saveErr == nil {
			status.GoalStatus(goalSummary(audit.goal))
		}
	} else {
		saveErr = b.saveSession()
	}
	result.Error = errors.Join(
		result.Error,
		checkpointErr,
		compactionErr,
		saveErr,
	)
	return result.FinalOutput, result.Error
}

func (b *Bot) IsSlashCommand(input string) bool {
	return b.cmd.IsSlashCommand(input)
}

func (b *Bot) CommandMenu(ctx context.Context, input string) (protocol.CommandMenu, bool) {
	// The registry synchronizes lookup. Menu callbacks may read files or
	// request their own model snapshot and must run outside the bot lock.
	b.mu.Lock()
	commands, refreshing := b.cmd, b.reload.previous != nil
	b.mu.Unlock()
	if commands == nil {
		return protocol.CommandMenu{}, false
	}
	if refreshing {
		input = strings.TrimSpace(input)
		if input != "/" && !commands.IsSlashCommand(input) && !strings.HasPrefix(input, "$") {
			return protocol.CommandMenu{}, false
		}
		return protocol.CommandMenu{Title: "Workspace refreshing", Empty: "Command choices will update when refresh completes."}, true
	}
	return commands.Menu(ctx, input)
}

func (b *Bot) ExecuteCommand(ctx context.Context, input string, host protocol.RunHost) (protocol.CommandResult, error) {
	if err := b.operations.acquire(ctx, foregroundOperation); err != nil {
		return protocol.CommandResult{}, err
	}
	defer b.operations.release()
	ctx = b.operations.bindHost(ctx, host)

	cmd := b.cmd.Parse(input)
	if cmd.NeedsWriter() {
		admitted, release, err := b.beginCurrentWrite(ctx)
		if err != nil {
			return protocol.CommandResult{}, err
		}
		defer release()
		ctx = admitted
		if cmd.NeedsRoleHistory() {
			scope, err := b.prepareRoleHistory(ctx, "")
			if err != nil {
				return protocol.CommandResult{}, err
			}
			if err := checkBackgroundRole(ctx, scope); err != nil {
				return protocol.CommandResult{}, err
			}
		}
	}
	save := cmd.SavesHistory()
	var previousSessionID string
	if save {
		previousSessionID = b.sessions.store.CurrentID()
	}
	result, err := b.cmd.Execute(ctx, cmd)
	if err != nil || result.Action != protocol.CommandHandled || !save {
		return result, err
	}
	if b.sessions.store.CurrentID() != previousSessionID {
		_, release, err := b.beginCurrentWrite(ctx)
		if err != nil {
			return protocol.CommandResult{}, err
		}
		defer release()
	}
	if err := b.saveSession(); err != nil {
		return protocol.CommandResult{}, err
	}
	return result, nil
}

// ExecuteLocalCommand runs a during-task-safe command without a run
// lifecycle: no run ID, no busy check, no session save (local commands do
// not touch conversation context by definition). Commands that need the run
// path report LocalCommandRequiresIdle so callers can route or reject them.
func (b *Bot) ExecuteLocalCommand(ctx context.Context, input string) (string, protocol.LocalCommandResult) {
	cmd := b.cmd.Parse(input)
	if !cmd.Registered() {
		return "", protocol.LocalCommandNotCommand
	}
	if !cmd.Local() {
		return "", protocol.LocalCommandRequiresIdle
	}
	if cmd.RequiresExclusiveAccess() {
		if err := b.operations.acquire(ctx, foregroundOperation); err != nil {
			return err.Error(), protocol.LocalCommandExecuted
		}
		defer b.operations.release()
	}
	result, err := cmd.Execute(ctx)
	if err != nil {
		return err.Error(), protocol.LocalCommandExecuted
	}
	return result.Output, protocol.LocalCommandExecuted
}

func (b *Bot) PrepareSideQuestion(question string) (func(context.Context) (string, error), error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ag == nil {
		return nil, errors.New("btw: no active agent")
	}
	// A permission change can precede the next foreground history projection.
	// Capture the current owner without replacing the running turn's context.
	return b.ag.PrepareSideQuestionForRole(question, b.historyRole())
}

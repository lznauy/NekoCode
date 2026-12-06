package core

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"
	agentcore "nekocode/bot/agent"
	"nekocode/bot/command"
	"nekocode/bot/extension/a2a"
	"nekocode/bot/provider/types"
	"nekocode/mode"
	"nekocode/protocol"
	"nekocode/util/attachment"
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
		sessionID := b.sess.CurrentID()
		dir, err := attachment.ImageDir(sessionID)
		if err != nil {
			return err
		}
		ws := b.toolbox.Workspace()
		paths := make([]string, 0, len(images))
		for _, image := range images {
			if filepath.Dir(image.Path) == dir {
				path, err := attachment.CanonicalSessionFile(sessionID, image.Path)
				if err != nil {
					return err
				}
				paths = append(paths, path)
				continue
			}
			if _, _, allowed, err := ws.CheckRead(image.Path); err != nil || !allowed {
				return fmt.Errorf("image attachment %q is unavailable in the current workspace", image.Label)
			}
		}
		return ws.AllowOutputFiles(paths)
	}, imagePaths...)
}

func (b *Bot) getAgent() *agentcore.Agent {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ag
}

func (b *Bot) Run(ctx context.Context, input string, images []types.MessageImage, host RunHost) (string, error) {
	if err := b.operations.acquire(ctx, foregroundOperation); err != nil {
		return "", err
	}
	defer b.operations.release()
	b.ensureSessionIdentity()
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
		_, tail, _ := b.ctxMgr.TranscriptTail()
		if len(tail) > 0 {
			return "", errors.Join(ctx.Err(), b.saveSession())
		}
		return "", ctx.Err()
	}
	ctx = leaseCtx
	b.flushPendingProjectReload()
	if submitter, ok := host.(protocol.BackgroundSubmitter); ok {
		ctx = protocol.WithBackgroundSubmitter(ctx, submitter)
	}
	if reader, ok := host.(protocol.BackgroundResultReader); ok {
		ctx = protocol.WithBackgroundResultReader(ctx, reader)
	}
	release := b.bindHost(host)
	defer release()

	output, err := b.runAgent(ctx, input, images, host.Step)
	return output, err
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

func (b *Bot) runAgent(ctx context.Context, input string, images []types.MessageImage, onStep func(ev protocol.StepEvent)) (string, error) {
	if b.role != nil {
		b.mu.Lock()
		err := b.refreshSystemPrompt()
		// Assembly can supply a declared builtin after construction. Check the
		// actual registry before the model sees this role's first request.
		if err == nil {
			for _, name := range b.role.Tools {
				if !strings.HasPrefix(name, "mcp__") && !b.toolbox.Registry.Has(name) {
					err = fmt.Errorf("role %s: host has not registered tool %s", b.role.Name, name)
					break
				}
			}
		}
		b.mu.Unlock()
		if err != nil {
			return "", err
		}
	}
	if protocol.ExecutionFromContext(ctx).RunID == "" {
		ctx = protocol.WithExecutionIdentity(ctx, protocol.ExecutionIdentity{RunID: uuid.NewString()})
	}
	snapshot, captured := mode.FromContext(ctx)
	if !captured {
		var err error
		snapshot, err = b.ResolveInteractionMode(input)
		if err != nil {
			return "", err
		}
	}
	definition, err := mode.Validate(snapshot)
	if err != nil {
		return "", err
	}
	if err := b.checkRoleMode(definition.ID); err != nil {
		return "", err
	}
	// Direct and delegated strategies share the agent loop. The captured policy
	// selects direct execution or coordination-only dispatch into task workers.
	run, err := interactionStrategy(definition.Strategy)
	if err != nil {
		return "", err
	}
	ctx = mode.WithSnapshot(ctx, snapshot)
	sessionID := b.sess.CurrentID()
	ag := b.getAgent()
	if err := ag.Executor().SetInteractionMode(snapshot); err != nil {
		return "", err
	}
	if err := b.prepareRoleHistory(ctx, protocol.ExecutionFromContext(ctx).RunID); err != nil {
		return "", err
	}
	actor, mixed := b.ctxMgr.RoleState()
	defer b.ctxMgr.SetRole(types.MessageActor{RoleIdentity: actor.RoleIdentity}, nil)
	scope := b.TaskRoleScope()
	if err := checkBackgroundRole(ctx, scope); err != nil {
		return "", err
	}
	ctx = protocol.WithTaskRole(ctx, scope)
	ctx = a2a.WithSendScope(ctx)
	b.bindSessionResources()
	if b.role != nil || mixed {
		dir, err := attachment.ImageDir(sessionID)
		if err != nil {
			return "", err
		}
		var paths []string
		for _, image := range images {
			if filepath.Dir(image.Path) == dir {
				path, err := attachment.CanonicalSessionFile(sessionID, image.Path)
				if err != nil {
					return "", err
				}
				paths = append(paths, path)
			}
		}
		if err := b.toolbox.Workspace().AllowOutputFiles(paths); err != nil {
			return "", err
		}
	}
	goal := b.sess.CurrentGoal()
	var audit *goalAudit
	prompt := definition.Prompt
	if goal != nil && goal.Status == "active" && snapshot.ID == mode.Standard && !protocol.CoordinationFromContext(ctx).Notification {
		b.goalRunning.Store(true)
		defer b.goalRunning.Store(false)
		audit = &goalAudit{external: protocol.GoalScheduling(ctx), goal: goal, runID: protocol.ExecutionFromContext(ctx).RunID}
		prompt += "\n" + audit.prompt()
		if goal.CheckTest != "" {
			ctx = protocol.WithGoalTest(ctx, goal.Check, goal.CheckTest)
		}
		audit.preservation = agentcore.GoalPreservation{
			Files: goal.PreservedFiles, Criteria: goal.Criteria,
			Save: func(files []protocol.PreservedFile) error {
				// Only update the last committed session. In-flight conversation
				// history still belongs to the turn's normal closeout.
				snapshot := b.sess.Current()
				snapshot.Goal.PreservedFiles = slices.Clone(files)
				return b.sess.Save(snapshot)
			},
		}
		ctx = agentcore.WithGoalPreservation(ctx, &audit.preservation)
		ctx = agentcore.WithGoalReview(ctx, func(answer string) string {
			hint := audit.review(answer)
			if h, ok := b.currentHost().(interface{ GoalContinuation(int) }); ok && hint != "" {
				h.GoalContinuation(goal.Attempts)
			}
			return hint
		})
		publish := onStep
		onStep = func(event protocol.StepEvent) {
			event.GoalProgress = audit.observe(event)
			if publish != nil {
				publish(event)
			}
		}
	}
	b.ctxMgr.SetRuntimePolicy(prompt)
	defer func() {
		ag.Executor().SetPlanMode(false)
		b.ctxMgr.SetRuntimePolicy("")
	}()
	if b.checkpoints != nil {
		if _, err := b.checkpoints.BeginMessage(sessionID, input); err != nil {
			return "", err
		}
	}
	result := run(ag, ctx, input, images, onStep)
	var checkpointErr error
	if b.checkpoints != nil {
		checkpointErr = b.checkpoints.Finish(sessionID)
	}
	// The trailing compaction is housekeeping, not part of the run's outcome:
	// after a caller-side cancellation it reports context.Canceled, which
	// would surface as a run failure even though the turn itself was fine.
	compactionCtx := protocol.WithPolicyConfiguration(ctx, b.policy.Configuration())
	compactionCtx = protocol.WithProfileConfiguration(compactionCtx, "")
	compactionCtx = protocol.WithAccessObservation(compactionCtx, ag.Executor().AccessObservation())
	_, compactionErr := b.ctxMgr.AutoCompactIfNeeded(compactionCtx)
	if compactionErr != nil && (errors.Is(compactionErr, context.Canceled) || errors.Is(compactionErr, context.DeadlineExceeded)) {
		compactionErr = nil
	}
	var saveErr error
	if audit != nil {
		goal.PreservedFiles = audit.preservation.Files
		audit.finish(result, ctx.Err(), errors.Join(checkpointErr, compactionErr))
		saveErr = b.saveGoal(goal)
		if status, ok := b.currentHost().(interface{ GoalStatus(string) }); ok && saveErr == nil {
			status.GoalStatus(goalSummary(goal))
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

// bindHost exposes the current synchronous operation to callbacks registered
// on long-lived agents and tools.
func (b *Bot) bindHost(host RunHost) func() {
	b.hostMu.Lock()
	b.runHost = host
	b.hostMu.Unlock()
	return func() {
		b.hostMu.Lock()
		b.runHost = nil
		b.hostMu.Unlock()
	}
}

func (b *Bot) currentHost() RunHost {
	b.hostMu.RLock()
	defer b.hostMu.RUnlock()
	return b.runHost
}

func (b *Bot) stream(delta string) {
	if host := b.currentHost(); host != nil {
		host.Text(delta)
	}
}

func (b *Bot) reasoning(delta string) {
	if host := b.currentHost(); host != nil {
		host.Reason(delta)
	}
}

// resetStream forwards a discard signal to hosts that can retract streamed
// text. Hosts without the extension simply keep the text, which is the old
// behavior.
func (b *Bot) resetStream() {
	if host := b.currentHost(); host != nil {
		if resetter, ok := host.(RunTextResetter); ok {
			resetter.ResetText()
		}
	}
}

func (b *Bot) phase(phase string) {
	if host := b.currentHost(); host != nil {
		host.Phase(phase)
	}
}

func (b *Bot) todos(items []protocol.TodoItem) {
	if host := b.currentHost(); host != nil {
		host.Todos(items)
	}
}

func (b *Bot) confirm(request protocol.ConfirmRequest) protocol.ConfirmReply {
	if host := b.currentHost(); host != nil {
		return host.Confirm(request)
	}
	return protocol.ConfirmReply{Allowed: false}
}

func (b *Bot) ask(request protocol.QuestionRequest) protocol.QuestionReply {
	if host := b.currentHost(); host != nil {
		return host.Ask(request)
	}
	return protocol.QuestionReply{Rejected: true}
}

func (b *Bot) configureAgent(ag *agentcore.Agent) {
	if ag == nil {
		return
	}
	ag.Executor().SetProjectStore(b.cwd)
	ag.Executor().SetPermissionPolicy(b.cfg.Permissions.Clone(), b.cwd, b.home)
}

func (b *Bot) IsSlashCommand(input string) bool {
	return b.cmd.Parser().Parse(input).Prefix == command.SlashPrefix
}

func (b *Bot) CommandMenu(ctx context.Context, input string) (protocol.CommandMenu, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cmd == nil {
		return protocol.CommandMenu{}, false
	}
	if b.reloadView != nil {
		input = strings.TrimSpace(input)
		if input != "/" && !b.IsSlashCommand(input) && !strings.HasPrefix(input, "$") {
			return protocol.CommandMenu{}, false
		}
		return protocol.CommandMenu{Title: "Workspace refreshing", Empty: "Command choices will update when refresh completes."}, true
	}
	if fields := strings.Fields(input); len(fields) > 0 && strings.EqualFold(fields[0], "/a2a") {
		ctx = protocol.WithTaskRole(ctx, b.taskRoleScopeLocked())
	}
	return b.cmd.Menu(ctx, input)
}

func (b *Bot) ExecuteCommand(ctx context.Context, input string, host RunHost) (protocol.CommandResult, error) {
	if err := b.operations.acquire(ctx, foregroundOperation); err != nil {
		return protocol.CommandResult{}, err
	}
	defer b.operations.release()
	if reader, ok := host.(protocol.BackgroundResultReader); ok {
		ctx = protocol.WithBackgroundResultReader(ctx, reader)
	}
	release := b.bindHost(host)
	defer release()

	cmd := b.cmd.Parser().Parse(input)
	write := b.sessionWriteCommand(cmd)
	if write {
		admitted, release, err := b.beginCurrentWrite(ctx)
		if err != nil {
			return protocol.CommandResult{}, err
		}
		defer release()
		ctx = admitted
		if cmd.Prefix == command.DollarPrefix || cmd.Name == "compact" {
			if err := b.prepareRoleHistory(ctx, ""); err != nil {
				return protocol.CommandResult{}, err
			}
			if expected := protocol.TaskRoleFromContext(ctx); expected.Role.ID != "" {
				actor, mixed := b.ctxMgr.RoleState()
				if err := checkBackgroundRole(ctx, protocol.TaskRoleScope{Role: actor.RoleIdentity, Mixed: mixed}); err != nil {
					return protocol.CommandResult{}, err
				}
			}
		}
	}
	if cmd.Prefix == "/" && cmd.Name == "goal" {
		return b.goalCommand(ctx, cmd)
	}
	previousMode := b.InteractionMode()
	previousSessionID := b.sess.CurrentID()
	resp, handled := b.cmd.Execute(ctx, input, b.ctxMgr)
	if !handled {
		if b.cmd.TakeContinuation() {
			return protocol.CommandResult{Action: protocol.CommandContinue}, nil
		}
		return protocol.CommandResult{Action: protocol.CommandIgnored}, nil
	}

	// A command may already have committed a session switch. Its target's
	// policy must not be replaced with the source policy if persistence fails.
	sameSession := b.sess.CurrentID() == previousSessionID
	// Opening or listing saved conversations is a read. Publishing the restored
	// projection here could change the saved actor without submitting a turn.
	if write && !(cmd.Prefix == command.SlashPrefix && cmd.Name == "fork") {
		if !sameSession {
			_, release, err := b.beginCurrentWrite(ctx)
			if err != nil {
				return protocol.CommandResult{}, err
			}
			defer release()
		}
		if err := b.saveSession(); err != nil {
			if sameSession {
				b.storeInteractionMode(string(previousMode))
			}
			return protocol.CommandResult{}, err
		}
	}

	return protocol.CommandResult{Action: protocol.CommandHandled, Output: resp}, nil
}

// ExecuteLocalCommand runs a during-task-safe command without a run
// lifecycle: no run ID, no busy check, no session save (local commands do
// not touch conversation context by definition). Commands that need the run
// path report LocalCommandRequiresIdle so callers can route or reject them.
func (b *Bot) ExecuteLocalCommand(ctx context.Context, input string) (string, protocol.LocalCommandResult) {
	if strings.EqualFold(strings.TrimSpace(input), "/goal") && b.sess != nil {
		return goalStatus(b.sess.CurrentGoal()), protocol.LocalCommandExecuted
	}
	isCommand, duringTask := b.cmd.CommandAvailability(input)
	if !isCommand {
		return "", protocol.LocalCommandNotCommand
	}
	if !duringTask {
		return "", protocol.LocalCommandRequiresIdle
	}
	// Run directly on the parser: Handler.Execute also resets command
	// continuation state, which a during-task status command must not touch.
	parser := b.cmd.Parser()
	cmd := parser.Parse(input)
	args := cmd.Args
	if len(args) > 0 && strings.HasPrefix(args[0], "--if-match=") {
		args = args[1:]
	}
	if cmd.Name == "mcp" && len(args) > 0 && (args[0] == "enable" || args[0] == "disable") {
		if err := b.operations.acquire(ctx, foregroundOperation); err != nil {
			return err.Error(), protocol.LocalCommandExecuted
		}
		defer b.operations.release()
	}
	out, handled := parser.Execute(ctx, cmd)
	if !handled {
		return "", protocol.LocalCommandNotCommand
	}
	return out, protocol.LocalCommandExecuted
}

package core

import (
	"context"
	"strings"

	"nekocode/bot/command"
)

// BeginSubmission admits a command together with any model turn it prepares.
// Reading a conversation and opening another conversation need no writer.
func (b *Bot) BeginSubmission(ctx context.Context, input string) (context.Context, func(), error) {
	cmd := b.cmd.Parser().Parse(input)
	if cmd.Name != "" && !b.sessionWriteCommand(cmd) {
		return ctx, func() {}, nil
	}
	return b.beginCurrentWrite(ctx)
}

func (b *Bot) beginCurrentWrite(ctx context.Context) (context.Context, func(), error) {
	id := b.sess.CurrentID()
	if id == "" {
		id = b.ensureSessionIdentity()
	}
	ctx, release, err := b.sess.BeginWrite(ctx, id)
	if err != nil {
		return ctx, nil, err
	}
	b.historyMu.Lock()
	if b.checkpoints != nil {
		err = b.restoreWriterCheckpoints(ctx, id)
	}
	b.historyMu.Unlock()
	if err != nil {
		release()
		return ctx, nil, err
	}
	return ctx, release, nil
}

// Registered commands with unknown effects use writer admission. Read-only
// variants and navigation must not publish the active role's history projection.
func (b *Bot) sessionWriteCommand(cmd *command.Command) bool {
	registered, local := b.cmd.CommandAvailability(cmd.Raw)
	if !registered || local {
		return false
	}
	if cmd.Prefix == command.DollarPrefix {
		return true
	}
	action := ""
	if len(cmd.Args) != 0 {
		action = strings.ToLower(cmd.Args[0])
	}
	switch cmd.Name {
	case "new", "sessions", "export":
		return false
	case "mode", "goal", "model", "effort", "plan":
		return action != ""
	case "workspace":
		return action != ""
	case "index":
		return action != "" && action != "status"
	case "worktree":
		return action != "" && action != "list" && action != "diff"
	case "a2a":
		// Remote status can persist the result; task listing reads local records.
		return action != "" && action != "setup" && action != "tasks"
	}
	return true
}

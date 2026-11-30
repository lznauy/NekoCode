package core

import (
	"context"
	"fmt"

	"nekocode/bot/extension/tool/runtime/execution"
	"nekocode/bot/session"
)

// ForkSession must run within the caller's idle mutation lifecycle, like resume.
func (b *Bot) ForkSession(ctx context.Context) (*session.Snapshot, error) {
	ctx, release, err := b.beginCurrentWrite(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	b.historyMu.Lock()
	defer b.historyMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	live := b.captureCurrentSession()
	if len(live.Messages) == 0 && len(live.Transcript) == 0 && live.TranscriptBase == 0 {
		return nil, fmt.Errorf("cannot fork an empty conversation")
	}
	// Give a new conversation its first durable record so the user can
	// return to it. Existing parents keep their committed working context.
	exists, err := b.sess.Exists(live.ID)
	if err != nil {
		return nil, err
	}
	if !exists {
		if err := b.persistSession(live); err != nil {
			return nil, fmt.Errorf("save source session: %w", err)
		}
	}
	fork, err := b.sess.ForkCurrent(ctx, live)
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, fmt.Errorf("fork %s saved but not activated: %w", fork.ID, err)
	}
	restored, err := b.resumeSessionLocked(fork.ID)
	if err != nil {
		return restored, fmt.Errorf("fork %s saved; session switch failed: %w", fork.ID, err)
	}
	if ag := b.getAgent(); ag != nil {
		state := ag.ToolExecutionState()
		state.FileCache = execution.NewFileStateCache()
		state.SnapshotStore = execution.NewSnapshotStore()
	}
	return restored, nil
}

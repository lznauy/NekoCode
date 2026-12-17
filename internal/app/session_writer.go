package app

import "context"

// BeginSubmission admits a command together with any model turn it prepares.
// Reading a conversation and opening another conversation need no writer or cleanup.
func (b *Bot) BeginSubmission(ctx context.Context, input string) (context.Context, func(), error) {
	if !b.cmd.SubmissionNeedsWriter(input) {
		return ctx, nil, nil
	}
	return b.beginCurrentWrite(ctx)
}

func (b *Bot) beginCurrentWrite(ctx context.Context) (context.Context, func(), error) {
	id := b.sessions.store.CurrentID()
	if id == "" {
		id = b.EnsureSessionIdentity()
	}
	ctx, release, err := b.sessions.store.BeginWrite(ctx, id)
	if err != nil {
		return ctx, nil, err
	}
	b.sessions.mu.Lock()
	err = b.restoreWriterCheckpoints(ctx, id)
	b.sessions.mu.Unlock()
	if err != nil {
		release()
		return ctx, nil, err
	}
	return ctx, release, nil
}

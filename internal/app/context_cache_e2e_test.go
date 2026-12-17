package app

import (
	"context"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/provider/types"
)

func TestContextReportAfterResumeOfCompactedSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	newBot := func() *Bot {
		b := &Bot{cwd: root}
		b.initSessionState(ctxmgr.Config{
			Summarizer: func([]types.Message, string) (string, error) {
				return "<summary>durable summary of the earlier conversation</summary>", nil
			},
		})
		b.sessions.ctxMgr.SetRole(sessionTestActor, nil)
		return b
	}
	b := newBot()

	for range 8 {
		b.sessions.ctxMgr.Add("user", "old question")
		b.sessions.ctxMgr.Add("assistant", "old answer")
	}
	b.sessions.ctxMgr.RecordModelUsage(types.StreamUsage{
		PromptTokens: 1000, CacheHitTokens: 800, CacheMissTokens: 200, CacheUsageReported: true,
	})
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	id := b.sessions.store.CurrentID()

	if _, err := b.sessions.ctxMgr.Summarize(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	rC := b.sessions.ctxMgr.Report()
	t.Logf("after compaction: hit=%d miss=%d archive=%v compactCount=%d",
		rC.CacheHitTokens, rC.CacheMissTokens, rC.HasArchive, rC.CompactCount)

	b2 := newBot()
	if _, err := b2.resumeSession(id); err != nil {
		t.Fatal(err)
	}
	rR := b2.sessions.ctxMgr.Report()
	t.Logf("after resume of compacted: hit=%d miss=%d archive=%v compactCount=%d",
		rR.CacheHitTokens, rR.CacheMissTokens, rR.HasArchive, rR.CompactCount)
	if rR.CacheHitTokens != 800 || rR.CacheMissTokens != 200 {
		t.Fatalf("cache stats lost after resuming compacted session: hit=%d miss=%d", rR.CacheHitTokens, rR.CacheMissTokens)
	}
	if !rR.HasArchive || rR.CompactCount != 1 {
		t.Fatalf("archive state lost after resume: has=%v count=%d", rR.HasArchive, rR.CompactCount)
	}
}

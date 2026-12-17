package app

import (
	"reflect"
	"testing"

	"nekocode/agent/policy"
	"nekocode/agent/policy/ledger"
	"nekocode/internal/config"
	"nekocode/provider/types"
)

func TestSandboxAuthorityIncludesWorkspaceChanges(t *testing.T) {
	current := config.Default.Clone()
	next := current.Clone()
	if sandboxAuthorityChanged(&current, next) {
		t.Fatal("identical configuration changed sandbox authority")
	}
	next.Workspaces = []config.WorkspaceConfig{{Path: "/tmp/data", Access: "read-write"}}
	if !sandboxAuthorityChanged(&current, next) {
		t.Fatal("workspace change did not change sandbox authority")
	}
}

func TestAgentRebuildRetainsSessionUsageWithoutCountingANewTurn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b, err := NewAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	})
	b.ag.AddCompletionTokens(37)
	b.mu.Lock()
	b.rebuildAgentLocked()
	b.mu.Unlock()
	if got := b.Metrics(); got.CompletionTokens != 37 || got.TurnPrompt != 0 || got.TurnCompletion != 0 || got.TurnTotal != 0 {
		t.Fatalf("rebuilding the agent changed usage ownership: %+v", got)
	}
}

func TestApplyConfigurationPreservesSessionState(t *testing.T) {
	b := newPersistTestBot(t)
	b.sessions.ctxMgr.Add("user", "Loaded skill instructions already in this session")
	b.ext.SetSessionSkills([]string{"session-skill"})
	audit := ledger.Snapshot{
		ModifiedFiles:  []string{"changed.go"},
		ToolErrors:     []ledger.ToolEvent{{Name: "shell", Error: "verification failed"}},
		ToolEventCount: 2,
	}
	b.policy.Restore(audit)
	b.policy.RecordTool(policy.ToolResult{Name: "read", Args: map[string]any{"path": "stale.go"}})
	audit.ToolEventCount++
	b.ag.AddCompletionTokens(37)
	b.ag.RecordLLMUsage(types.StreamUsage{PromptTokens: 8, CompletionTokens: 37})
	sessionID := b.CurrentSessionID()
	before := b.sessions.ctxMgr.Snapshot().Messages
	store := b.ag.Executor().ExecutionState().OutputStore
	// A full rebuild must preserve the same conversation even when the
	// settings editor is not the caller.
	for i := range 3 {
		if i == 1 {
			b.mu.Lock()
			b.rebuildRuntime()
			b.mu.Unlock()
		} else if err := b.ApplyConfiguration(b.Configuration()); err != nil {
			t.Fatal(err)
		}
		if b.CurrentSessionID() != sessionID || !reflect.DeepEqual(b.sessions.ctxMgr.Snapshot().Messages, before) {
			t.Fatal("configuration reload changed the current conversation")
		}
		if !b.ext.Snapshot().LoadedSkills["session-skill"] {
			t.Error("configuration reload forgot loaded skill state")
		}
		if got := b.policy.Snapshot(); !reflect.DeepEqual(got, audit) {
			t.Errorf("configuration reload lost audit facts: %+v", got)
		}
		if got := b.Metrics(); got.CompletionTokens != 37 || got.TurnPrompt != 0 || got.TurnCompletion != 0 || got.TurnTotal != 0 {
			t.Errorf("configuration reload assigned historical usage to a new turn: %+v", got)
		}
		if b.ag.Executor().ExecutionState().OutputStore != store {
			t.Error("configuration reload replaced session output ownership")
		}
	}
	if err := b.saveSession(); err != nil {
		t.Fatal(err)
	}
	saved, err := b.sessions.store.Load(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.CompletionTokens != 37 || !reflect.DeepEqual(saved.LoadedSkills, []string{"session-skill"}) || !reflect.DeepEqual(saved.Ledger, audit) {
		t.Fatalf("persisted state: completion=%d skills=%v ledger=%+v", saved.CompletionTokens, saved.LoadedSkills, saved.Ledger)
	}
}

func TestDraftResumeRestoresOnlyCurrentRoleState(t *testing.T) {
	b := newPersistTestBot(t)
	b.EnsureSessionIdentity()
	b.ext.SetSessionSkills([]string{"from-draft"})
	b.policy.Restore(ledger.Snapshot{ToolEventCount: 8})
	b.ag.AddCompletionTokens(37)
	restore, err := b.CaptureSessionDraft()
	if err != nil || restore == nil {
		t.Fatalf("no draft: %v", err)
	}
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	if !b.ext.LoadedSkills()["from-draft"] || b.policy.Snapshot().ToolEventCount != 8 {
		t.Fatal("own draft lost skill or audit markers")
	}
	b.SetFullAccess(true)
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	if b.ext.LoadedSkills()["from-draft"] || b.policy.Snapshot().ToolEventCount != 0 {
		t.Fatal("draft transferred skill or audit markers across role revisions")
	}
	if got := b.Metrics().CompletionTokens; got != 37 {
		t.Fatalf("role change discarded session usage: %d", got)
	}
}

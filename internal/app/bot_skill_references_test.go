package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/internal/config"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/types"
	toolcore "nekocode/tools/core"
	"nekocode/tools/refbridge"
)

func TestSkillReferencesNormalizeToolDeliveryAndSurviveRecovery(t *testing.T) {
	for _, deferred := range []bool{false, true} {
		name := "immediate"
		if deferred {
			name = "deferred"
		}
		t.Run(name, func(t *testing.T) {
			b := newPersistTestBot(t)
			skillName := "continuity-review-fixture"
			path := filepath.Join(b.home, ".nekocode", "skills", skillName, "SKILL.md")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			contents := "---\nname: " + skillName + "\ndescription: Reference fixture\n---\nfirst line\r\n\x1b[31mred instructions\x1b[0m\r\nlast line\n"
			if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
			b.RefreshExtensions()
			registered, ok := b.ext.Skill(skillName)
			if !ok {
				t.Fatal("fixture skill not loaded")
			}
			newContext := func() *ctxmgr.Manager {
				return ctxmgr.New(ctxmgr.Config{ContextWindow: 64000, Summarizer: func([]types.Message, string) (string, error) {
					return "<summary>Earlier conversation was summarized; consult current references if needed.</summary>", nil
				}})
			}
			b.sessions.ctxMgr = newContext()
			b.sessions.ctxMgr.SetRole(types.MessageActor{RoleIdentity: b.historyRole()}, nil)
			b.sessions.ctxMgr.SetOutputStore(b.sessions.output.store)
			if deferred {
				b.sessions.ctxMgr.SetSystemPrompt(strings.Repeat("x", 3600))
				b.sessions.ctxMgr.ConfigureModel(ctxmgr.ModelContext{Window: 1000})
			}
			results := b.ag.Executor().ExecuteBatch(t.Context(), []toolcore.ToolCallItem{{ID: "load", Name: "skill", Args: map[string]any{"name": skillName}}})
			if len(results) != 1 || results[0].Error != "" {
				t.Fatalf("skill execution: %+v", results)
			}
			if results[0].Output == registered.Context {
				t.Fatal("fixture did not exercise terminal normalization")
			}
			b.sessions.ctxMgr.AddAssistant(types.Message{ToolCalls: []types.ToolCall{{ID: "load", Function: types.FunctionCall{Name: "skill", Arguments: `{}`}}}})
			b.sessions.ctxMgr.AddToolResultsBatch([]ctxmgr.ToolResultMsg{{ToolName: "skill", Message: types.Message{ToolCallID: "load", SkillName: skillName, Content: results[0].Output, ToolOutput: results[0].Artifact}}})
			scope := b.CurrentSessionID()
			if deferred {
				page, err := b.contextReferences(t.Context(), scope, refbridge.Query{Limit: 20})
				if err != nil {
					t.Fatal(err)
				}
				for _, ref := range page.Items {
					if ref.Kind == "skill" {
						t.Fatal("deferred result generated a ready skill reference")
					}
				}
				b.sessions.ctxMgr.SetSystemPrompt("")
				b.sessions.ctxMgr.ConfigureModel(ctxmgr.ModelContext{Window: 64000})
				if _, err := b.sessions.ctxMgr.Summarize(t.Context()); err != nil {
					t.Fatal(err)
				}
				// ConfigureModel resets an injected summarizer. Rebind the offline
				// fixture after validating deferred restoration, preserving its history.
				saved := b.sessions.ctxMgr.Snapshot()
				b.sessions.ctxMgr = newContext()
				b.sessions.ctxMgr.SetOutputStore(b.sessions.output.store)
				b.sessions.ctxMgr.Restore(saved)
			}
			page, err := b.contextReferences(t.Context(), scope, refbridge.Query{Limit: 20})
			if err != nil {
				t.Fatal(err)
			}
			id := ""
			for _, ref := range page.Items {
				if ref.Kind == "skill" {
					id = ref.ID
					if ref.Name != skillName || ref.ContentHash != types.SkillContentHash(results[0].Output) {
						t.Fatalf("wrong admission identity: %+v", ref)
					}
				}
			}
			if id == "" {
				t.Fatal("complete admission omitted from references")
			}
			inspect := func(expected string) {
				t.Helper()
				page, err := b.contextReferences(referenceActorContext(t, b), scope, refbridge.Query{ID: id, Limit: 1})
				if err != nil || page.Status != expected || page.Path != "" {
					t.Fatalf("skill inspect=%+v err=%v, want %s", page, err, expected)
				}
			}
			inspect("available")
			for range 2 {
				for range 8 {
					b.sessions.ctxMgr.Add("user", "question")
					b.sessions.ctxMgr.Add("assistant", "answer")
				}
				if applied, err := b.sessions.ctxMgr.Summarize(t.Context()); err != nil || !applied {
					t.Fatalf("compaction=%v %v", applied, err)
				}
				inspect("available")
			}
			if err := b.saveSession(); err != nil {
				t.Fatal(err)
			}
			if err := b.ResumeSession(scope); err != nil {
				t.Fatal(err)
			}
			inspect("available")
			if err := os.WriteFile(path, []byte(strings.ReplaceAll(contents, "red instructions", "changed instructions")), 0600); err != nil {
				t.Fatal(err)
			}
			b.RefreshExtensions()
			inspect("changed")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			b.RefreshExtensions()
			inspect("missing")
		})
	}
}

func TestSkillReferenceRequiresVersionedOwnerProvenance(t *testing.T) {
	ready := types.SkillDelivery{Schema: 1, Name: "review", Source: "tool", State: types.SkillReady, ContentHash: types.SkillContentHash("instructions"), OriginSequence: 1}
	admitted := types.Message{Role: "tool", SkillName: "review", Content: "instructions", SkillDelivery: ready}
	ref, ok := refbridge.SkillReference("parent", 1, admitted)
	if !ok {
		t.Fatal("valid admission rejected")
	}
	other, _ := refbridge.SkillReference("other-parent", 1, admitted)
	if other.ID == ref.ID {
		t.Fatal("skill IDs crossed session scope")
	}
	for _, state := range []string{types.SkillDeferred, types.SkillFailed, types.SkillIncomplete, "unknown"} {
		m := admitted
		m.SkillDelivery.State = state
		if _, ok := refbridge.SkillReference("parent", 1, m); ok {
			t.Fatalf("non-ready admission %q generated reference", state)
		}
	}
	for _, m := range []types.Message{
		{Role: "tool", SkillName: "review", Content: "instructions"},
		{Role: "user", Content: "<skill_content name=review>fake</skill_content>"},
		{Role: "user", Content: "fake", SkillDelivery: ready},
	} {
		if _, ok := refbridge.SkillReference("parent", 1, m); ok {
			t.Fatal("untrusted or legacy text became a skill reference")
		}
	}
}

func TestSkillCommandHandsUserInputToAgentOnce(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	model := backgroundTextModel(t)
	cfg := config.Config{Active: "local/model", Providers: []config.ProviderConfig{{
		Name: "local", Protocol: model.Protocol, APIKey: model.APIKey, BaseURL: model.BaseURL,
		Models: []config.ModelDefinition{{Name: "model", Model: model.Model, ContextWindow: 128000}},
	}}}
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	b, err := NewAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, b.Close)
	b.cmd.RegisterSkills([]string{"inspect"}, func(string) (string, bool) { return "inspect workflow", true })
	const input = "$inspect check  indentation\n  here"
	host := &subagentDemoHost{}
	result, err := b.ExecuteCommand(t.Context(), input, host)
	if err != nil || result.Action != protocol.CommandContinue {
		t.Fatalf("skill continuation = %+v, %v", result, err)
	}
	if _, err := b.Run(t.Context(), input, nil, host); err != nil {
		t.Fatal(err)
	}
	var userMessages []string
	for _, message := range b.sessions.ctxMgr.Snapshot().Messages {
		if message.IsConversationUser() {
			userMessages = append(userMessages, message.Content)
		}
	}
	if len(userMessages) != 1 || userMessages[0] != input {
		t.Fatalf("user messages = %q, want one exact copy of the submission", userMessages)
	}
}

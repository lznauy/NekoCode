package command

import (
	"context"
	"errors"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/internal/config"
	"nekocode/protocol"
	"nekocode/provider/types"
)

func commandText(t *testing.T, ctx context.Context, cmd Command) string {
	t.Helper()
	result, err := cmd.Execute(ctx)
	if err != nil || result.Action != protocol.CommandHandled {
		t.Fatalf("%q: expected text, got %+v (%v)", cmd.prefix+cmd.name, result, err)
	}
	return result.Output
}

func TestNewBuildsCommandHandler(t *testing.T) {
	handler := New(Deps{})

	if len(handler.Commands()) == 0 {
		t.Fatal("New registered no commands")
	}
	if response := commandText(t, context.Background(), handler.Parse("/help")); response == "" {
		t.Fatalf("help result = %q", response)
	}
}

func TestNewCommandDelegatesReset(t *testing.T) {
	calls := 0
	handler := New(Deps{
		ResetConversation: func() error {
			calls++
			return nil
		},
	})
	if result := commandText(t, context.Background(), handler.Parse("/new")); result != "New session started." {
		t.Fatalf("/new result=%q", result)
	}
	if calls != 1 {
		t.Fatalf("reset calls = %d, want 1", calls)
	}
	if result, err := handler.Execute(t.Context(), handler.Parse("/clear")); err != nil || result.Action != protocol.CommandIgnored || result.Output != "" {
		t.Fatalf("removed /clear result=%+v err=%v", result, err)
	}
}

func TestRewindCommandDelegatesOptionalTurn(t *testing.T) {
	writeErr := errors.New("snapshot write failed")
	var got string
	handler := New(Deps{
		Rewind: func(_ context.Context, turn string) (string, error) {
			got = turn
			if turn == "" {
				return "", protocol.MarkEvidenceIncomplete(writeErr)
			}
			return "rewound", nil
		},
	})
	result := commandText(t, context.Background(), handler.Parse("/rewind 2"))
	if result != "rewound" || got != "2" {
		t.Fatalf("rewind result=%q turn=%q", result, got)
	}
	if _, err := handler.Parse("/rewind").Execute(t.Context()); !errors.Is(err, writeErr) || !protocol.EvidenceIncomplete(err) {
		t.Fatalf("rewind lost storage failure: %v", err)
	}
}

func TestModelCommandPreservesSpacedName(t *testing.T) {
	var got string
	handler := New(Deps{
		CurrentModel: func() config.ModelConfig { return config.ModelConfig{} },
		SwitchModel: func(name string) error {
			got = name
			return nil
		},
	})
	commandText(t, t.Context(), handler.Parse("/model deep reasoner"))
	if got != "deep reasoner" {
		t.Fatalf("model name = %q, want %q", got, "deep reasoner")
	}
}

func TestRegisterSkillsReplacesDynamicCommands(t *testing.T) {
	manager := ctxmgr.New(ctxmgr.Config{})
	handler := New(Deps{CtxMgr: manager})
	var loaded string
	handler.RegisterSkills([]string{"Review", "Second"}, func(name string) (string, bool) {
		loaded = name
		return "review context", true
	})
	if result, err := handler.Execute(t.Context(), handler.Parse("$review inspect")); err != nil || result.Action != protocol.CommandContinue {
		t.Fatal("skill with arguments should continue into the agent")
	}
	if loaded != "Review" {
		t.Fatalf("loader got %q instead of the registered name", loaded)
	}

	if _, err := handler.Execute(t.Context(), handler.Parse("/help")); err != nil || len(manager.Snapshot().Messages) != 1 {
		t.Fatal("local command cleared a one-turn workflow")
	}
	if _, err := handler.Execute(t.Context(), handler.Parse("next request")); err != nil || len(manager.Snapshot().Messages) != 0 {
		t.Fatal("ordinary input retained a one-turn workflow")
	}
	pending := handler.Parse("$SECOND")
	handler.RegisterSkills(nil, nil)
	if result, err := pending.Execute(t.Context()); err != nil || result.Action != protocol.CommandHandled || loaded != "Second" {
		t.Fatalf("bound skill lost its registered loader: %q, %+v, %v", loaded, result, err)
	}
	if handler.Parse("$review").Registered() || handler.Parse("$second").Registered() {
		t.Fatal("replaced skill command remained registered")
	}
}

func TestSelectedAndCommandSkillsHaveExplicitWorkflowProvenance(t *testing.T) {
	manager := ctxmgr.New(ctxmgr.Config{ContextWindow: 64000})
	handler := New(Deps{CtxMgr: manager})
	handler.SelectSkill("selected-review", "selected workflow")
	selected := manager.Snapshot().Messages[0]
	if selected.SkillName != "selected-review" || selected.SkillDelivery.Name != "selected-review" || selected.SkillDelivery.Source != "selected" || selected.SkillDelivery.State != types.SkillReady {
		t.Fatalf("selection lost owner identity: %+v", selected)
	}
	if manager.Snapshot().Messages[0].IsConversationUser() {
		t.Fatal("selected workflow counted as user request")
	}
	manager.BuildRequest(ctxmgr.ModelRequest{})
	if manager.PrefixDiagnostics().SkillMessages != 1 {
		t.Fatal("selected workflow absent from diagnostic")
	}
	handler.ClearSkill()
	handler.RegisterSkills([]string{"review"}, func(string) (string, bool) { return "command workflow", true })
	if result, err := handler.Execute(t.Context(), handler.Parse("$review actual request")); err != nil || result.Action != protocol.CommandContinue {
		t.Fatal("skill arguments did not start agent")
	}
	messages := manager.Snapshot().Messages
	if messages[0].SkillDelivery.Source != "command" || messages[0].SkillDelivery.Name != "review" || messages[0].SkillDelivery.ContentHash != types.SkillContentHash("command workflow") {
		t.Fatal("command lost skill admission identity")
	}
	if len(messages) != 1 || messages[0].IsConversationUser() {
		t.Fatal("command preparation must add only the workflow")
	}
	manager.BuildRequest(ctxmgr.ModelRequest{})
	if manager.PrefixDiagnostics().SkillMessages != 1 {
		t.Fatal("command workflow absent from diagnostic")
	}
}

func TestSelectedSkillSurvivesOrdinaryInputAndHistoryChanges(t *testing.T) {
	manager := ctxmgr.New(ctxmgr.Config{})
	handler := New(Deps{CtxMgr: manager})
	manager.Add("user", "prior turn")
	handler.SelectSkill("review", "workflow")
	if result, err := handler.Execute(t.Context(), handler.Parse("use the selected skill")); err != nil || result.Action != protocol.CommandIgnored {
		t.Fatalf("ordinary turn: %+v (%v)", result, err)
	}
	if got := manager.Snapshot().Messages; len(got) != 2 || got[1].Content != "workflow" {
		t.Fatalf("selected workflow missing before agent turn: %+v", got)
	}
	manager.RemoveMessages(0, 0)
	manager.Add("user", "next turn")
	handler.ClearSkill()
	if got := manager.Snapshot().Messages; len(got) != 1 || got[0].Content != "next turn" {
		t.Fatalf("clearing shifted workflow changed the wrong message: %+v", got)
	}
}

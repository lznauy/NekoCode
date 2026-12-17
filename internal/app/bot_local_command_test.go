package app

import (
	"context"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/internal/command"
	"nekocode/protocol"
	"nekocode/tools/permission"
)

// ExecuteLocalCommand: during-task-safe commands run without a run; context
// commands defer to the run path; plain text is not a command.
func TestExecuteLocalCommandFork(t *testing.T) {
	b := &Bot{sessions: sessionState{ctxMgr: ctxmgr.New(ctxmgr.Config{})}}
	b.cmd = command.New(command.Deps{
		CtxMgr:            b.sessions.ctxMgr,
		PermissionOptions: b.permissionOptions,
		SetPermissionMode: b.SetPermissionMode,
	})
	ctx := protocol.WithCommandStatusDisplay(context.Background())

	out, status := b.ExecuteLocalCommand(ctx, "/permission full")
	if status != protocol.LocalCommandExecuted || b.PermissionMode() != permission.ModeFull || out != "" {
		t.Fatalf("local command: status=%v mode=%s out=%q", status, b.PermissionMode().Name(), out)
	}

	if _, status = b.ExecuteLocalCommand(ctx, "/new"); status != protocol.LocalCommandRequiresIdle {
		t.Fatalf("/new: status=%v, want RequiresIdle", status)
	}
	if _, status = b.ExecuteLocalCommand(ctx, "hello world"); status != protocol.LocalCommandNotCommand {
		t.Fatalf("plain text: status=%v, want NotCommand", status)
	}
}

func TestLocalTodosReadsTheCompleteRestoredChecklist(t *testing.T) {
	manager := ctxmgr.New(ctxmgr.Config{})
	bot := &Bot{sessions: sessionState{ctxMgr: manager}}
	bot.cmd = command.New(command.Deps{CtxMgr: manager})
	read := func() string {
		t.Helper()
		report, status := bot.ExecuteLocalCommand(t.Context(), "/todos")
		if status != protocol.LocalCommandExecuted {
			t.Fatalf("unexpected status %v", status)
		}
		return report
	}
	if got := read(); got != "No items in the active checklist." {
		t.Fatal(got)
	}
	manager.SetTodos([]protocol.TodoItem{
		{Step: 2, Content: "Reviewed", Status: "completed", Result: "Tests passed"},
		{Step: 4, Content: "Release", Status: "blocked", Reason: "Waiting for review"},
	})
	saved := manager.Snapshot()
	manager.SetTodos(nil)
	manager.Restore(saved)
	if got := read(); got != "Completed 1/2\n✓ 2. Reviewed\n    Tests passed\n! 4. Release\n    Waiting for review" {
		t.Fatal(got)
	}
	manager.SetTodos([]protocol.TodoItem{{Content: "Released", Status: "completed", Result: "Tagged"}})
	if got := read(); got != "Completed 1/1\n✓ 1. Released\n    Tagged" {
		t.Fatal(got)
	}
}

package transcript

import (
	"testing"

	"nekocode/client/tui/components/block"
	"nekocode/client/tui/components/message"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
	"nekocode/runtime/api"
)

func TestRestoredRoleUsesDisplayNameOrShortID(t *testing.T) {
	for _, c := range []struct{ id, display, want string }{
		{"user/debugger", "调试助手", "调试助手"},
		{"user/debugger", "", "Debugger"},
		{"builtin/default", "", "Default"},
		{"project/SQL", "", "SQL"},
		{"", "", "历史角色未知"},
	} {
		history := Restore([]controlruntime.DisplayMessage{{Role: "assistant", RoleID: c.id, RoleDisplayName: c.display}})
		if history[0].Title != c.want {
			t.Errorf("role %q (%q): got %q, want %q", c.id, c.display, history[0].Title, c.want)
		}
	}
}

func TestTurnTelemetryDoesNotCrossLatestUserBoundary(t *testing.T) {
	telemetry := &controlruntime.MetricsSnapshot{TurnInput: 1000, TurnOutput: 12}
	history := []message.ChatMessage{{Role: "user", Content: "previous question"}, {Role: "assistant", Content: "previous answer"}, {Role: "user", Content: "latest question"}, {Role: "system", Content: "no answer"}}
	restored := WithTurnTelemetry(history, telemetry)
	if restored[1].Telemetry != nil {
		t.Fatal("latest usage attached to the previous answer")
	}
	if len(restored) != len(history)+1 || restored[len(restored)-1].Role != "telemetry" {
		t.Fatal("answerless turn must keep a standalone telemetry footer")
	}
}

func TestShellSummaryUsesLastExecutionAndLegacyStatus(t *testing.T) {
	const failed = "status: failed\nexit_code: 1\noutput"
	bad := protocol.ExecutionReceipt{Tool: "shell", Process: protocol.ProcessObservation{ExitCodeKnown: true, ExitCode: 1}}
	good := protocol.ExecutionReceipt{Tool: "shell", Status: "success"}
	if ShellFailure("", false, []protocol.ExecutionReceipt{bad}, protocol.ToolNonExecution{}) != block.ShellNonzero || ShellFailure(failed, false, []protocol.ExecutionReceipt{bad, good}, protocol.ToolNonExecution{}) != block.ShellOK {
		t.Fatal("last receipt should determine command failure")
	}
	history := Restore([]controlruntime.DisplayMessage{{Role: "assistant", Blocks: []api.DisplayBlock{
		{ToolName: "shell", Content: failed},
		{ToolName: "shell", Content: "task: build\nstatus: timeout\nexit_code: -1"},
		{ToolName: "shell", Content: "output\n" + failed},
		{ToolName: "read", Content: failed},
	}}})
	for i, b := range history[0].Blocks {
		if b.IsError != (i < 2) {
			t.Fatalf("block %d: %+v", i, b)
		}
	}
}

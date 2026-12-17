package connect

import (
	"strings"
	"testing"

	controlruntime "nekocode/runtime"
)

func TestApprovalTextShowsCombinedSecurityDetails(t *testing.T) {
	text := ApprovalText(controlruntime.ApprovalView{
		ID:       "apr_1",
		ToolName: "shell",
		Args: map[string]any{
			"command": `echo "$(date)"`,
		},
		Approval: (&controlruntime.ApprovalContext{
			Risk:         "dynamic shell execution",
			Structures:   []string{"command_substitution"},
			Capabilities: []string{"net.outbound"},
			Scope:        controlruntime.ApprovalScopeOnce,
		}).WithDecisionOptions("shell"),
	})
	for _, want := range []string{"命令替换", "出站网络", "仅当前调用"} {
		if !strings.Contains(text, want) {
			t.Fatalf("ApprovalText() missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "/always") {
		t.Fatalf("once-only approval must not advertise /always:\n%s", text)
	}
}

func TestWorkspaceApprovalDetailsShowTargetExtent(t *testing.T) {
	for kind, label := range map[string]string{"file": "仅此文件", "directory": "目录及其子项", "": "工作区"} {
		text := ApprovalText(controlruntime.ApprovalView{
			ToolName: "workspace",
			Approval: (&controlruntime.ApprovalContext{Workspace: "/outside", WorkspaceTarget: kind, WritePaths: []string{"/outside"}}).WithDecisionOptions("workspace"),
		})
		if !strings.Contains(text, label+": /outside") || !strings.Contains(text, "可写路径: /outside") {
			t.Fatalf("workspace target %q: %s", kind, text)
		}
	}
}

func TestTruncateRunesIncludesEllipsisInLimit(t *testing.T) {
	for _, tc := range []struct {
		limit int
		want  string
	}{
		{4, "甲😊乙丙"}, {3, "甲😊…"}, {1, "…"}, {0, ""}, {-1, ""},
	} {
		if got := TruncateRunes("甲😊乙丙", tc.limit); got != tc.want {
			t.Errorf("limit %d: got %q, want %q", tc.limit, got, tc.want)
		}
	}
}

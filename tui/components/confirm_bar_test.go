package components

import (
	"fmt"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/tui/styles"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

func TestPermissionConfirmDoesNotRepeatCommand(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	cb.SetRequest(&controlruntime.ConfirmRequest{
		ToolName: "shell",
		Args: map[string]any{
			"command": `echo "喵~ bash 命令测试成功！当前工作目录: $(pwd)" && date`,
		},
		Kind: controlruntime.ConfirmKindPermission,
		Approval: (&controlruntime.ApprovalContext{
			Reason:       "command requests unsandboxed host execution",
			Capabilities: []string{"process.host"},
			Scope:        controlruntime.ApprovalScopeOnce,
			Workspace:    "/repo",
		}).WithDecisionOptions("shell"),
	}, nil)

	view := strings.Join(strings.Fields(ansi.Strip(cb.View(100, 40))), " ")
	if strings.Contains(view, "echo") || strings.Contains(view, "pwd") {
		t.Fatalf("permission confirm should not repeat the full command:\n%s", view)
	}
	for _, want := range []string{"主机执行", "仅本次", "/repo"} {
		if !strings.Contains(view, want) {
			t.Fatalf("permission confirm missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "Command class") || strings.Contains(view, "Capabilities:") {
		t.Fatalf("permission confirm should not expose raw backend labels:\n%s", view)
	}
}

func TestWorkspacePermissionConfirmShowsPath(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	cb.SetRequest(&controlruntime.ConfirmRequest{
		ToolName: "workspace",
		Args: map[string]any{
			"path":           "/repo/other",
			"access":         "read-only",
			"requested_path": "/repo/other/src/a.go",
		},
		Kind: controlruntime.ConfirmKindPermission,
		Approval: (&controlruntime.ApprovalContext{
			Reason:          "add read-only workspace for read",
			Scope:           controlruntime.ApprovalScopeProject,
			Workspace:       "/repo/other",
			WorkspaceTarget: "directory",
		}).WithDecisionOptions("workspace"),
	}, nil)

	view := strings.Join(strings.Fields(ansi.Strip(cb.View(100, 40))), " ")
	for _, want := range []string{"目录及其子项 /repo/other", "/repo/other/src/a.go"} {
		if !strings.Contains(view, want) {
			t.Fatalf("workspace confirm missing %q:\n%s", want, view)
		}
	}
}

func TestUnifiedPermissionConfirmAllowsOnce(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	ch := make(chan controlruntime.ConfirmReply, 1)
	cb.SetRequest(&controlruntime.ConfirmRequest{
		ToolName: "shell",
		Args:     map[string]any{"command": "go get example.com/pkg"},
		Kind:     controlruntime.ConfirmKindPermission,
		Approval: (&controlruntime.ApprovalContext{Scope: controlruntime.ApprovalScopeOnce}).WithDecisionOptions("shell"),
	}, func(ok, remember bool) {
		ch <- controlruntime.ConfirmReply{Allowed: ok, Remember: ok && remember}
	})

	view := strings.Join(strings.Fields(ansi.Strip(cb.View(100, 40))), " ")
	if strings.Contains(view, "并授权") {
		t.Fatalf("unified confirm must not expose a separate escalation action:\n%s", view)
	}
	if !strings.Contains(view, "仅本次允许") {
		t.Fatalf("confirm view should expose plain one-time approval:\n%s", view)
	}

	cb.Submit()
	reply := <-ch
	if !reply.Allowed || reply.Remember {
		t.Fatalf("unexpected reply: %+v", reply)
	}
}

func TestUnifiedPermissionConfirmCanRemember(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	ch := make(chan controlruntime.ConfirmReply, 1)
	cb.SetRequest(&controlruntime.ConfirmRequest{
		ToolName: "shell",
		Args: map[string]any{
			"command": "go get example.com/pkg",
		},
		Kind:     controlruntime.ConfirmKindPermission,
		Approval: (&controlruntime.ApprovalContext{Scope: controlruntime.ApprovalScopeProject}).WithDecisionOptions("shell"),
	}, func(ok, remember bool) {
		ch <- controlruntime.ConfirmReply{Allowed: ok, Remember: ok && remember}
	})

	view := strings.Join(strings.Fields(ansi.Strip(cb.View(100, 40))), " ")
	if strings.Contains(view, "并授权") {
		t.Fatalf("confirm view must not expose merged allow+escalate button:\n%s", view)
	}
	if !strings.Contains(view, "始终允许") {
		t.Fatalf("confirm view should expose remember option for project scope:\n%s", view)
	}

	// Option order: 0=仅本次允许, 1=始终允许, 2=拒绝.
	cb.Move(1)
	cb.Submit()
	reply := <-ch
	if !reply.Allowed || !reply.Remember {
		t.Fatalf("unexpected reply: %+v", reply)
	}
}

func TestDestructiveConfirmDefaultsToCancel(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	confirmed := true
	cb.SetDestructive("删除会话", "确定删除 session_1？", "删除", func(ok bool) {
		confirmed = ok
	})

	view := cb.View(80, 24)
	for _, want := range []string{"删除会话", "session_1", "删除", "取消"} {
		if !strings.Contains(view, want) {
			t.Fatalf("destructive confirm missing %q:\n%s", want, view)
		}
	}
	// Options render horizontally with cancel first (the safe default).
	if cb.Selected() != 0 {
		t.Fatalf("selected = %d, want cancel option", cb.Selected())
	}
	cb.Submit()
	if confirmed {
		t.Fatal("default destructive action should cancel")
	}

	// Moving right highlights the destructive accept action.
	confirmed = false
	cb.SetDestructive("删除会话", "确定删除 session_1？", "删除", func(ok bool) {
		confirmed = ok
	})
	cb.Move(1)
	cb.Submit()
	if !confirmed {
		t.Fatal("move then submit should confirm deletion")
	}
}

func TestCombinedApprovalShowsCommandRiskAndCapabilities(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	cb.SetRequest(&controlruntime.ConfirmRequest{
		ToolName: "shell",
		Args: map[string]any{
			"command": `bash -c "$(cat task.txt)"`,
		},
		Kind: controlruntime.ConfirmKindPermission,
		Approval: (&controlruntime.ApprovalContext{
			Risk:            "dynamic shell execution",
			Reason:          "command requests sandbox profile: net.outbound",
			Capabilities:    []string{"net.outbound"},
			Scope:           controlruntime.ApprovalScopeProject,
			Structures:      []string{"command_substitution", "shell_command_string"},
			WritePaths:      []string{"/tmp/cache"},
			OutboundDomains: []string{"registry.npmjs.org"},
			DeniedDomains:   []string{"internal.npmjs.org"},
			Combined:        true,
		}).WithDecisionOptions("shell"),
	}, nil)

	view := strings.Join(strings.Fields(ansi.Strip(cb.View(100, 40))), " ")
	for _, want := range []string{"允许执行这条命令？", `bash -c`, "原因 运行时生成内容", "出站网络", "/tmp/cache", "registry.npmjs.org", "禁止域名", "internal.npmjs.org", "始终允许"} {
		if !strings.Contains(view, want) {
			t.Fatalf("combined approval missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "并授权") {
		t.Fatalf("combined approval exposed a redundant action:\n%s", view)
	}
}

func TestDynamicApprovalWithoutCapabilitiesShowsExecutionRisk(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	cb.SetRequest(&controlruntime.ConfirmRequest{
		ToolName: "shell",
		Args:     map[string]any{"command": `env -S "bash -c echo"`},
		Kind:     controlruntime.ConfirmKindPermission,
		Approval: (&controlruntime.ApprovalContext{
			Risk:       "dynamic shell execution",
			Reason:     "dynamic shell execution",
			Scope:      controlruntime.ApprovalScopeProject,
			Structures: []string{"dynamic_command"},
		}).WithDecisionOptions("shell"),
	}, nil)

	view := strings.Join(strings.Fields(ansi.Strip(cb.View(100, 40))), " ")
	for _, want := range []string{"允许执行这条命令？", "原因 运行时生成内容"} {
		if !strings.Contains(view, want) {
			t.Fatalf("dynamic approval missing %q:\n%s", want, view)
		}
	}
	for _, jargon := range []string{"动态执行结构", "动态命令名", "执行结构", "每次都需要确认"} {
		if strings.Contains(view, jargon) {
			t.Fatalf("dynamic approval still reads as jargon (%q):\n%s", jargon, view)
		}
	}
	if strings.Contains(view, "开放所列权限") {
		t.Fatalf("dynamic-only approval invented capabilities:\n%s", view)
	}
}

func TestJevJudgedApprovalShowsFooterNote(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	cb.SetRequest(&controlruntime.ConfirmRequest{
		ToolName: "shell",
		Args:     map[string]any{"command": "rm -rf build"},
		Kind:     controlruntime.ConfirmKindPermission,
		Approval: (&controlruntime.ApprovalContext{
			Risk:   "jev: judged dangerous",
			Reason: "jev: judged dangerous",
			Scope:  controlruntime.ApprovalScopeProject,
		}).WithDecisionOptions("shell"),
	}, nil)

	view := strings.Join(strings.Fields(ansi.Strip(cb.View(100, 40))), " ")
	for _, want := range []string{"原因 风险判定不安全"} {
		if !strings.Contains(view, want) {
			t.Fatalf("jev approval missing %q:\n%s", want, view)
		}
	}
}

func TestNonJevApprovalHasNoJevFooter(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	cb.SetRequest(&controlruntime.ConfirmRequest{
		ToolName: "shell",
		Args:     map[string]any{"command": "rm -rf build"},
		Kind:     controlruntime.ConfirmKindPermission,
		Approval: (&controlruntime.ApprovalContext{
			Risk:   "dynamic shell execution",
			Reason: "dynamic shell execution",
			Scope:  controlruntime.ApprovalScopeProject,
		}).WithDecisionOptions("shell"),
	}, nil)

	if view := strings.Join(strings.Fields(ansi.Strip(cb.View(100, 40))), " "); strings.Contains(view, "经过 Jev 判定") {
		t.Fatalf("non-jev approval must not show the jev footer:\n%s", view)
	}
}

func TestPartialShellApprovalShowsOnlyNewGrants(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	cb.SetRequest(&controlruntime.ConfirmRequest{ToolName: "shell", Args: map[string]any{"command": "curl https://a.test && python report.py"}, Kind: controlruntime.ConfirmKindPermission, Approval: (&controlruntime.ApprovalContext{
		Scope:         controlruntime.ApprovalScopeProject,
		ApprovedRules: []protocol.ApprovalRememberRule{{Tool: "shell", Specifier: "curl *"}},
		RememberRules: []protocol.ApprovalRememberRule{{Tool: "shell", Specifier: "python *"}},
	}).WithDecisionOptions("shell")}, nil)
	desc := permissionSummary(cb)
	if !strings.Contains(desc, "待确认: shell(python *)") || !strings.Contains(desc, "通过: shell(curl *)") {
		t.Fatalf("misleading partial approval:\n%s", desc)
	}
	if strings.Contains(desc, "待确认: shell(curl *)") || strings.Contains(desc, "已授权，本次复用") {
		t.Fatalf("reused grant shown as a decision:\n%s", desc)
	}
	if opts := cb.options(); !hasOptionLabel(opts, "始终允许（记住 shell(python *)）") {
		t.Fatalf("persistent rule not named on the button: %+v", opts)
	}
}

func TestSessionOnlyApprovalOffersNoPersistentOption(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	cb.SetRequest(&controlruntime.ConfirmRequest{ToolName: "shell", Args: map[string]any{"command": `curl https://a.test > out.json`}, Kind: controlruntime.ConfirmKindPermission, Approval: (&controlruntime.ApprovalContext{
		Scope:         controlruntime.ApprovalScopeProject,
		RememberRules: []protocol.ApprovalRememberRule{{Tool: "shell", Literal: `curl https://a.test > out.json`, Lifetime: "session"}},
	}).WithDecisionOptions("shell")}, nil)
	desc := permissionSummary(cb)
	if !strings.Contains(desc, "本会话: 整段脚本") || !strings.Contains(desc, "会话结束后失效") {
		t.Fatalf("session grant not explained:\n%s", desc)
	}
	if strings.Contains(desc, "curl https://a.test > out.json") {
		t.Fatalf("full script repeated in the summary:\n%s", desc)
	}
	if strings.Contains(desc, "长期授权生效项目") {
		t.Fatalf("session grant claims a file write:\n%s", desc)
	}
	opts := cb.options()
	if !hasOptionLabel(opts, "本次会话允许") || hasOptionLabel(opts, "始终允许") {
		t.Fatalf("one-off statement offered a permanent grant: %+v", opts)
	}
}

func hasOptionLabel(opts []confirmOption, label string) bool {
	for _, opt := range opts {
		if opt.Label == label {
			return true
		}
	}
	return false
}

func TestMandatoryAskExplainsWhyPermanentApprovalIsUnavailable(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	cb.SetRequest(&controlruntime.ConfirmRequest{ToolName: "shell", Args: map[string]any{"command": "curl https://a.test"}, Kind: controlruntime.ConfirmKindPermission, Approval: (&controlruntime.ApprovalContext{Scope: controlruntime.ApprovalScopeOnce, Source: "user_rule", Reason: "explicit ask rule requires approval on every call"}).WithDecisionOptions("shell")}, nil)
	view := strings.Join(strings.Fields(ansi.Strip(cb.View(100, 40))), " ")
	if strings.Contains(view, "始终允许") || !strings.Contains(view, "每次确认") {
		t.Fatalf("misleading mandatory approval:\n%s", view)
	}
}

func TestFailedJevApprovalDoesNotClaimACompletedJudgment(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	cb.SetRequest(&controlruntime.ConfirmRequest{ToolName: "shell", Args: map[string]any{"command": "make all"}, Kind: controlruntime.ConfirmKindPermission, Approval: (&controlruntime.ApprovalContext{Risk: "jev: judgment failed", Reason: "jev: judgment failed", Scope: controlruntime.ApprovalScopeProject}).WithDecisionOptions("shell")}, nil)
	view := strings.Join(strings.Fields(ansi.Strip(cb.View(100, 40))), " ")
	// Stated exactly once, and it must not read as a completed safe verdict.
	if strings.Count(view, "风险判定失败") != 1 || strings.Contains(view, "安全") {
		t.Fatalf("misleading failure status:\n%s", view)
	}
}

// The header answers "why am I being asked?" once. Repeating the same fact as
// a title, a reason and a structure list reads as jargon and tells the user
// nothing more the second and third time.
func TestApprovalHeaderStatesTheReasonOnce(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	cb.SetRequest(&controlruntime.ConfirmRequest{
		ToolName: "shell",
		Args:     map[string]any{"command": "x=$(date)\necho \"$x\""},
		Kind:     controlruntime.ConfirmKindPermission,
		Approval: (&controlruntime.ApprovalContext{
			Risk:       "dynamic shell execution",
			Reason:     "dynamic shell execution",
			Scope:      controlruntime.ApprovalScopeProject,
			Structures: []string{"command_substitution", "file_redirection"},
		}).WithDecisionOptions("shell"),
	}, nil)
	desc := permissionSummary(cb)
	header := strings.SplitN(desc, "\n", 2)[0]
	if got := strings.Count(desc, "运行时生成内容"); got != 1 {
		t.Fatalf("reason repeated %d times:\n%s", got, desc)
	}
	if header != "原因: 运行时生成内容" {
		t.Fatalf("first line should be the reason field only, got %q", header)
	}
	for _, jargon := range []string{"动态执行结构", "执行结构", "命令替换", "文件写入重定向", "Shell 语法", "需要确认后才能执行"} {
		if strings.Contains(desc, jargon) {
			t.Fatalf("body still carries jargon %q:\n%s", jargon, desc)
		}
	}
}

// The button must name exactly what gets written, and the workspace line must
// appear only for the persistent part: a session-only decision never claims a
// file write.
func TestRememberButtonNamesEveryPersistentRule(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	cb.SetRequest(&controlruntime.ConfirmRequest{ToolName: "shell", Args: map[string]any{"command": "npm install && go build"}, Kind: controlruntime.ConfirmKindPermission, Approval: (&controlruntime.ApprovalContext{
		Scope:             controlruntime.ApprovalScopeProject,
		RememberWorkspace: "/repo",
		RememberRules: []protocol.ApprovalRememberRule{
			{Tool: "shell", Specifier: "npm *"},
			{Tool: "shell", Specifier: "go *"},
		},
	}).WithDecisionOptions("shell")}, nil)
	opts := cb.options()
	if !hasOptionLabel(opts, "始终允许（记住 2 条规则）") {
		t.Fatalf("multi-rule decision not summarized on the button: %+v", opts)
	}
	desc := permissionSummary(cb)
	if !strings.Contains(desc, "待确认: shell(npm *, go *)") {
		t.Fatalf("same-tool rules should share one pair of parentheses:\n%s", desc)
	}
	if !strings.Contains(desc, "长期授权生效项目: /repo") {
		t.Fatalf("persistent decision should name the target file scope:\n%s", desc)
	}
}

// A mixed decision offers both scopes: persistent rules can be written, while
// the exact statement only holds for this session.
func TestMixedApprovalOffersPersistentScopeOnly(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	cb.SetRequest(&controlruntime.ConfirmRequest{ToolName: "shell", Args: map[string]any{"command": `npm install && curl https://a.test > out.json`}, Kind: controlruntime.ConfirmKindPermission, Approval: (&controlruntime.ApprovalContext{
		Scope:             controlruntime.ApprovalScopeProject,
		RememberWorkspace: "/repo",
		RememberRules: []protocol.ApprovalRememberRule{
			{Tool: "shell", Specifier: "npm *"},
			{Tool: "shell", Literal: `curl https://a.test > out.json`, Lifetime: "session"},
		},
	}).WithDecisionOptions("shell")}, nil)
	opts := cb.options()
	if !hasOptionLabel(opts, "始终允许（记住 shell(npm *)），并在本会话允许精确脚本") {
		t.Fatalf("persistent part must drive the button label: %+v", opts)
	}
	if hasOptionLabel(opts, "本次会话允许") {
		t.Fatalf("a mixed decision is still persistable; session-only label is wrong: %+v", opts)
	}
	desc := permissionSummary(cb)
	for _, want := range []string{"待确认: shell(npm *)", "本会话: 整段脚本", "长期授权生效项目: /repo"} {
		if !strings.Contains(desc, want) {
			t.Fatalf("mixed approval missing %q:\n%s", want, desc)
		}
	}
}

// Long rule lists collapse; the count is what matters past a few entries.
func TestRuleListCollapsesPastThreeEntries(t *testing.T) {
	rules := []protocol.ApprovalRememberRule{
		{Tool: "shell", Specifier: "a *"},
		{Tool: "shell", Specifier: "b *"},
		{Tool: "shell", Specifier: "c *"},
		{Tool: "shell", Specifier: "d *"},
	}
	got := (&ConfirmBar{Language: "zh"}).formatRuleList(rules)
	if !strings.Contains(got, "等 4 项") {
		t.Fatalf("long list should collapse to a count, got %q", got)
	}
	if strings.Contains(got, "d *") {
		t.Fatalf("collapsed list must not spell out the overflow, got %q", got)
	}
	if got := (&ConfirmBar{Language: "zh"}).formatRuleList(nil); got != "" {
		t.Fatalf("empty list should render nothing, got %q", got)
	}
}

// Approving must send the exact decision the user highlighted, and the card
// clears itself afterwards so a stale request cannot be resubmitted.
func TestSessionOnlyButtonSendsRemember(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	replies := make(chan controlruntime.ConfirmReply, 1)
	cb.SetRequest(&controlruntime.ConfirmRequest{ToolName: "shell", Args: map[string]any{"command": `curl https://a.test > out.json`}, Kind: controlruntime.ConfirmKindPermission, Approval: (&controlruntime.ApprovalContext{
		Scope:         controlruntime.ApprovalScopeProject,
		RememberRules: []protocol.ApprovalRememberRule{{Tool: "shell", Literal: `curl https://a.test > out.json`, Lifetime: "session"}},
	}).WithDecisionOptions("shell")}, func(ok, remember bool) {
		replies <- controlruntime.ConfirmReply{Allowed: ok, Remember: ok && remember}
	})
	// 0=仅本次允许, 1=本次会话允许, 2=拒绝
	cb.Move(1)
	cb.Submit()
	reply := <-replies
	if !reply.Allowed || !reply.Remember {
		t.Fatalf("session approval should be allowed+remembered: %+v", reply)
	}
	if cb.View(100, 40) != "" {
		t.Fatal("card should clear after submitting")
	}
}

func TestConfirmCardSeparatesContentAndFitsTerminal(t *testing.T) {
	for _, size := range [][2]int{{180, 48}, {80, 24}, {40, 40}} {
		t.Run(fmt.Sprintf("%dx%d", size[0], size[1]), func(t *testing.T) {
			sty := styles.DefaultStyles()
			cb := newChineseConfirmBar(&sty)
			cb.SetRequest(&controlruntime.ConfirmRequest{ToolName: "shell", Args: map[string]any{"command": `cd /home/lznauy/precode/NekoCode && git status --porcelain=v1 && git diff --stat && git log --oneline -5`}, Kind: controlruntime.ConfirmKindPermission, Approval: (&controlruntime.ApprovalContext{Combined: true, Risk: "dynamic shell execution", Scope: controlruntime.ApprovalScopeProject, RememberRules: []protocol.ApprovalRememberRule{{Tool: "shell", Literal: "git status && git diff", Lifetime: "session"}}}).WithDecisionOptions("shell")}, nil)
			view := cb.View(size[0], size[1])
			plain := ansi.Strip(view)
			if !strings.HasPrefix(plain, "\n") || !strings.HasSuffix(plain, "\n") {
				t.Fatal("card touches surrounding conversation")
			}
			for _, line := range strings.Split(view, "\n") {
				if lipgloss.Width(line) > size[0] {
					t.Fatalf("card exceeds terminal width: %d > %d", lipgloss.Width(line), size[0])
				}
			}
			border := lipgloss.RoundedBorder()
			if styles.Horizontal == "-" {
				border = lipgloss.ASCIIBorder()
			}
			rows := strings.Split(strings.Trim(plain, "\n"), "\n")
			labelColumn, optionColumn := -1, -1
			for _, row := range rows {
				if before, _, ok := strings.Cut(row, "原因"); ok {
					labelColumn = lipgloss.Width(before)
				}
				if before, _, ok := strings.Cut(row, "仅本次允许"); ok {
					optionColumn = lipgloss.Width(before)
				}
			}
			if labelColumn < 0 || labelColumn != optionColumn {
				t.Fatalf("permission label column %d, option text column %d:\n%s", labelColumn, optionColumn, plain)
			}
			first, last := strings.TrimLeft(rows[0], " "), strings.TrimLeft(rows[len(rows)-1], " ")
			if !strings.HasPrefix(first, border.TopLeft) || !strings.HasSuffix(first, border.TopRight) ||
				!strings.HasPrefix(last, border.BottomLeft) || !strings.HasSuffix(last, border.BottomRight) {
				t.Fatalf("confirmation frame is open:\n%s", plain)
			}
			for _, row := range rows[1 : len(rows)-1] {
				if !strings.HasPrefix(strings.TrimLeft(row, " "), border.Left) || !strings.HasSuffix(row, border.Right) ||
					lipgloss.Width(row) != lipgloss.Width(rows[0]) || lipgloss.Width(row) != lipgloss.Width(rows[len(rows)-1]) {
					t.Fatalf("confirmation frame is misaligned:\n%s", plain)
				}
			}
			if lipgloss.Height(view) > size[1]-6 {
				t.Fatalf("card crowds out input: %d rows in %d-row terminal\n%s", lipgloss.Height(view), size[1], plain)
			}
			for _, want := range []string{"允许执行这条命令？", "$ ", "原因", "本次会话允许", "Esc"} {
				if !strings.Contains(plain, want) {
					t.Fatalf("missing %q\n%s", want, plain)
				}
			}
			if size[0] > 110 && lipgloss.Width(view) > 110 {
				t.Fatal("card stretches across wide terminal")
			}
		})
	}
}

func TestConfirmSelectionKeepsLabelsAlignedAndHintsTogether(t *testing.T) {
	sty := styles.DefaultStyles()
	for _, lang := range []string{"en", "zh"} {
		cb := NewConfirmBar(&sty)
		if lang == "zh" {
			cb.Language = "zh"
		}
		for _, width := range []int{22, 28, 40, 80} {
			cb.SetDestructive("Confirm", "session_1", cb.Language.Text("删除归档", "Delete archive"), nil)
			before := ansi.Strip(cb.View(width, 24))
			cb.Move(1)
			after := ansi.Strip(cb.View(width, 24))
			if strings.Count(after, "▸") != 1 || before == after ||
				strings.ReplaceAll(before, "▸", " ") != strings.ReplaceAll(after, "▸", " ") {
				t.Fatalf("%s %d columns: moving focus shifted text\n%s\n%s", lang, width, before, after)
			}
			nav := "↑↓"
			for _, line := range strings.Split(after, "\n") {
				if strings.Contains(line, cb.Language.Text("取消", "Cancel")) && strings.Contains(line, "▸") {
					nav = "←→"
				}
			}
			for _, hint := range []string{nav + cb.Language.Text(" 选择", " select"), cb.Language.Text("Enter 确认", "Enter confirm"), cb.Language.Text("Esc 取消", "Esc cancel")} {
				if !strings.Contains(after, hint) {
					t.Errorf("%s %d columns: split hint %q\n%s", lang, width, hint, after)
				}
			}
			if lipgloss.Width(after) > width || cb.Height(width, 24) != lipgloss.Height(after) {
				t.Errorf("%s %d columns: confirmation exceeds layout\n%s", lang, width, after)
			}
		}
	}
}

func TestDestructiveOptionCarriesExplicitDanger(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	cb.SetDestructive("删除", "记录", "删除", nil)
	opts := cb.options()
	if len(opts) != 2 || opts[0].Danger || !opts[1].Danger {
		t.Fatal("danger is not attached to the destructive action")
	}
	// Reordering must carry the semantic danger flag with the action.
	opts[0], opts[1] = opts[1], opts[0]
	if !opts[0].Danger || opts[1].Danger {
		t.Fatal("danger depends on position")
	}
}

func TestCapabilityAndWorkspaceApprovalsShowProject(t *testing.T) {
	sty := styles.DefaultStyles()
	for _, approval := range []protocol.ApprovalContext{
		{Source: "workspace", Workspace: "/reports"},
		{Source: "capability", Capabilities: []string{"net.outbound"}},
	} {
		approval.Scope = protocol.ApprovalScopeProject
		approval.RememberWorkspace = "/checkout"
		cb := newChineseConfirmBar(&sty)
		cb.SetRequest(&controlruntime.ConfirmRequest{ToolName: approval.Source, Kind: controlruntime.ConfirmKindPermission, Approval: approval.WithDecisionOptions(approval.Source)}, nil)
		if desc := permissionSummary(cb); !strings.Contains(desc, "长期授权生效项目: /checkout") {
			t.Fatalf("%s approval omitted checkout: %s", approval.Source, desc)
		}
	}
}

func newChineseConfirmBar(sty *styles.Styles) *ConfirmBar {
	cb := NewConfirmBar(sty)
	cb.Language = "zh"
	return cb
}

func TestConfirmBarFormatsChainedCommandWithoutOrphanCd(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	cmd := `cd /home/lznauy/.nekocode/worktrees/20261205T082944-152414203/f48a79b8-2e34-41df-abd3-7bd40a808c93/tree && echo "=== toplevel ===" && git rev-parse --show-toplevel && echo "=== branch ===" && git branch --show-current && echo "=== status --short ===" && git status --short`
	cb.SetRequest(&controlruntime.ConfirmRequest{
		ToolName: "shell",
		Args:     map[string]any{"command": cmd},
		Kind:     controlruntime.ConfirmKindPermission,
		Approval: (&protocol.ApprovalContext{Reason: "运行时生成内容", Scope: protocol.ApprovalScopeProject, Structures: []string{"compound_command"}}).WithDecisionOptions("shell"),
	}, nil)
	view := ansi.Strip(cb.View(110, 48))
	if strings.Contains(view, "$ cd \n") || strings.Contains(view, "$ cd│") {
		t.Fatalf("command preview stranded '$ cd' on its own line:\n%s", view)
	}
	if !strings.Contains(view, "$ cd /home/lznauy/") {
		t.Fatalf("expected path prefix to stay on the first command line:\n%s", view)
	}
	if !strings.Contains(view, "  && git status --short") {
		t.Fatalf("expected chained && step on its own indented line:\n%s", view)
	}
}

func permissionSummary(cb *ConfirmBar) string {
	var lines []string
	for _, field := range cb.permissionFields() {
		lines = append(lines, field.label+": "+field.value)
	}
	return strings.Join(lines, "\n")
}

func TestNetworkConfirmationLayoutAndPaging(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := newChineseConfirmBar(&sty)
	a := protocol.ApprovalContext{Combined: true, Rule: "image_understand()", Scope: protocol.ApprovalScopeOnce, Capabilities: []string{"net.outbound"}, Workspace: "/home/lznauy/precode"}
	request := func() {
		cb.SetRequest(&protocol.ConfirmRequest{ToolName: "image_understand", Approval: a.WithDecisionOptions("image_understand")}, nil)
	}
	request()
	view := ansi.Strip(cb.View(80, 24))
	for _, want := range []string{"允许 image_understand 访问网络？", "工作区  /home/lznauy/precode", "▸ 仅本次允许", "Esc 拒绝"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q in %s", want, view)
		}
	}
	for _, redundant := range []string{"触发规则", "不会记住", "Tab", "出站网络"} {
		if strings.Contains(view, redundant) {
			t.Fatalf("unexpected %q in %s", redundant, view)
		}
	}
	a.Rule = "image_understand(custom)"
	a.Reason = "send local images /tmp/a.png to vision.example"
	a.OutboundDomains = []string{"vision.example"}
	a.Workspace = "/" + strings.Repeat("long-directory/", 18)
	request()
	cb.Move(1)
	first := ansi.Strip(cb.View(36, 24))
	if !strings.Contains(first, "Tab") || cb.detailPages < 2 {
		t.Fatalf("missing details navigation: %s", first)
	}
	var pages []string
	for i := 0; i < cb.detailPages; i++ {
		page := ansi.Strip(cb.View(36, 24))
		if lipgloss.Width(page) > 36 || !strings.Contains(page, "▸ 拒绝") || lipgloss.Height(page) != lipgloss.Height(first) {
			t.Fatal(page)
		}
		pages = append(pages, page)
		cb.NextDetails()
	}
	all := strings.Join(strings.Fields(strings.ReplaceAll(strings.Join(pages, "\n"), styles.Vertical, "")), "")
	for _, want := range []string{"image_understand(custom)", "本地图片", "网络域名", "vision.example"} {
		if !strings.Contains(all, want) {
			t.Fatalf("missing %q in %s", want, all)
		}
	}
	if ansi.Strip(cb.View(36, 24)) != first {
		t.Fatal("paging should cycle without changing the selected decision")
	}
	cb.NextDetails()
	request()
	if cb.detailPage != 0 || cb.Selected() != 0 {
		t.Fatal("new request inherited state")
	}
}

func TestShortConfirmRetainsAllDetailsAndSelection(t *testing.T) {
	sty := styles.DefaultStyles()
	cb := NewConfirmBar(&sty)
	cb.SetDestructive("Delete session", strings.Repeat("review ", 90)+"final-value", "Delete", nil)
	for _, size := range [][2]int{{16, 10}, {35, 12}, {80, 14}} {
		w, h := size[0], size[1]
		first := ansi.Strip(cb.View(w, h))
		if !strings.Contains(first, "Tab") || cb.detailPages < 2 {
			t.Fatalf("missing details: %s", first)
		}
		var all strings.Builder
		for range cb.detailPages {
			view := ansi.Strip(cb.View(w, h))
			if lipgloss.Height(view) > h || lipgloss.Width(view) > w || !strings.Contains(view, "▸ Cancel") || !strings.Contains(view, "Delete") {
				t.Fatalf("focus or dimensions changed at %dx%d: %s", w, h, view)
			}
			all.WriteString(view)
			cb.NextDetails()
		}
		if !strings.Contains(all.String(), "final-value") || ansi.Strip(cb.View(w, h)) != first {
			t.Fatal("last page missing or cycle changed the selection")
		}
	}
}

func TestWrapTextKeepsGraphemesAtLineBreaks(t *testing.T) {
	for _, cluster := range []string{"👩‍💻", "🇨🇳", "👍🏽", "e\u0301"} {
		row := "ab" + cluster
		got := wrapText(row+"cd", lipgloss.Width(row))
		if len(got) != 2 || got[0] != row || got[1] != "cd" {
			t.Fatalf("split %q across rows: %q", cluster, got)
		}
	}
}

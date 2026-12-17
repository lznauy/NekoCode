package taskpanel

import (
	"context"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"nekocode/client/tui/components"
	"nekocode/client/tui/styles"
	"nekocode/internal/i18n"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

func TestAllTasksViewLabelsSessionAndManagementKeys(t *testing.T) {
	m := openedTaskModel(t)
	m.Runtime = &taskDeleteIdentityRuntime{}
	m.overlay.detail = nil
	m.overlay.allSessions = true
	m.overlay.listPage.Items = []controlruntime.SubagentSummary{
		{ID: "A", SessionID: "parent-A", Title: "task A", Status: "completed"},
		{ID: "B", SessionID: "parent-B", Title: "task B", Status: "completed"},
	}
	m.overlay.selected = m.overlay.selectionKey(m.overlay.listPage.Items[0])
	m.overlay.listPage.Total = 2
	view := ansi.Strip(m.View(120, 24))
	for _, want := range []string{"全部会话", "[parent-A]", "[parent-B]", "a 范围", "d 删除"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q in task panel: %s", want, view)
		}
	}
}

func TestDependencyTaskStatusesHaveHumanReadableLabels(t *testing.T) {
	for status, want := range map[string]string{"waiting_dependencies": "等待上游", "blocked": "上游未成功"} {
		if got := Status("zh", status); !strings.Contains(got, want) {
			t.Fatalf("status %s = %s", status, got)
		}
	}
}

type taskDeleteIdentityRuntime struct {
	taskFakeRuntime
	deletedParent, deletedID string
}

func (r *taskDeleteIdentityRuntime) DeleteSubagent(_ context.Context, parent, id string) error {
	r.deletedParent, r.deletedID = parent, id
	return nil
}

func TestCrossSessionTasksWithSameIDKeepIndependentSelectionAndDeletion(t *testing.T) {
	m := openedTaskModel(t)
	rt := &taskDeleteIdentityRuntime{}
	m.Runtime = rt
	s := m.overlay
	s.detail = nil
	s.allSessions = true
	a := controlruntime.SubagentSummary{ID: "same", SessionID: "parent-A", Title: "first task", Status: "completed"}
	b := controlruntime.SubagentSummary{ID: "same", SessionID: "parent-B", Title: "second task", Status: "completed"}
	s.listPage.Items = []controlruntime.SubagentSummary{a, b}
	s.selected = s.selectionKey(b)
	m.openSelectedTask()
	if s.detail == nil || s.detail.info.SessionID != "parent-B" || m.taskParentSession() != "parent-B" {
		t.Fatal("same ID opened the wrong parent session")
	}
	if m.subscribeTask() != nil {
		t.Fatal("read-only archive subscribed to ambiguous task-ID events")
	}
	s.savedDetail = s.detail
	s.detail = nil
	s.selected = s.selectionKey(a)
	m.openSelectedTask()
	if s.detail.info.SessionID != "parent-A" {
		t.Fatal("same ID restored another session's saved detail")
	}
	s.detail = nil
	s.selected = s.selectionKey(b)
	sty := styles.DefaultStyles()
	confirm := components.NewConfirmBar(&sty)
	m.Confirm = confirm.SetDestructive
	m.requestTaskDelete()
	confirm.Respond(true, false)
	if rt.deletedParent != "parent-B" || rt.deletedID != "same" {
		t.Fatalf("deleted wrong identity: %s/%s", rt.deletedParent, rt.deletedID)
	}
	if len(s.listPage.Items) != 1 || s.listPage.Items[0].SessionID != "parent-A" {
		t.Fatalf("deletion removed another session's task: %+v", s.listPage.Items)
	}
}

func TestTaskRowRefreshRetainsDuplicateIDsFromDistinctParents(t *testing.T) {
	old := []controlruntime.SubagentSummary{{ID: "same", SessionID: "parent-A", Status: "running"}, {ID: "same", SessionID: "parent-B", Status: "running"}}
	updated := []controlruntime.SubagentSummary{{ID: "same", SessionID: "parent-A", Status: "completed"}, {ID: "same", SessionID: "parent-B", Status: "failed"}}
	rows := mergeTaskRows(old, updated, false)
	if len(rows) != 2 || rows[0].SessionID != "parent-A" || rows[0].Status != "completed" || rows[1].SessionID != "parent-B" || rows[1].Status != "failed" {
		t.Fatalf("parent task identity collapsed: %+v", rows)
	}
}

func TestTaskDeleteRepairsSelectionAndRejectsPreDeleteRefresh(t *testing.T) {
	for _, all := range []bool{false, true} {
		t.Run(fmt.Sprintf("all_sessions=%v", all), func(t *testing.T) {
			m := openedTaskModel(t)
			m.Runtime = &taskDeleteIdentityRuntime{}
			s := m.overlay
			s.allSessions = all
			s.detail = nil
			a := controlruntime.SubagentSummary{ID: "A", SessionID: "parent", Status: "completed"}
			b := controlruntime.SubagentSummary{ID: "B", SessionID: "parent", Status: "completed"}
			s.listPage.Items = []controlruntime.SubagentSummary{a, b}
			s.selected = s.selectionKey(b)
			m.openSelectedTask()
			s.savedDetail = s.detail
			s.detail = nil
			oldRequest := s.listRequest
			s.listLoading = true
			sty := styles.DefaultStyles()
			confirm := components.NewConfirmBar(&sty)
			m.Confirm = confirm.SetDestructive
			m.requestTaskDelete()
			confirm.Respond(true, false)
			if s.selected != s.selectionKey(a) || s.savedDetail != nil {
				t.Errorf("selection/detail not repaired: selected=%q saved=%v", s.selected, s.savedDetail != nil)
			}
			m.Update(taskListMsg{generation: s.generation, request: oldRequest, page: controlruntime.SubagentPage{Items: []controlruntime.SubagentSummary{a, b}, Total: 2}})
			if len(s.listPage.Items) != 1 || s.listPage.Items[0].ID != "A" {
				t.Errorf("stale refresh resurrected deleted task: %+v", s.listPage.Items)
			}
			m.openSelectedTask()
			if s.detail == nil || s.detail.id != "A" {
				t.Error("Enter did not open remaining task immediately")
			}
			s.detail = nil
			s.selected = s.selectionKey(a)
			m.requestTaskDelete()
			confirm.Respond(true, false)
			if len(s.listPage.Items) != 0 || s.selected != "" {
				t.Error("deleting final task retained a stale selection")
			}
		})
	}
}

func TestTaskDeleteKeepsSelectionChangedWhileConfirming(t *testing.T) {
	m := openedTaskModel(t)
	m.Runtime = &taskDeleteIdentityRuntime{}
	s := m.overlay
	s.detail = nil
	a := controlruntime.SubagentSummary{ID: "A", SessionID: "parent", Status: "completed"}
	b := controlruntime.SubagentSummary{ID: "B", SessionID: "parent", Status: "completed"}
	s.listPage.Items = []controlruntime.SubagentSummary{a, b}
	s.selected = a.ID
	sty := styles.DefaultStyles()
	confirm := components.NewConfirmBar(&sty)
	m.Confirm = confirm.SetDestructive
	m.requestTaskDelete()
	s.selected = b.ID
	confirm.Respond(true, false)
	if s.selected != b.ID || len(s.listPage.Items) != 1 || s.listPage.Items[0].ID != b.ID {
		t.Fatal("deletion overwrote a newer selection")
	}
}

func TestDeletingLastTaskOnFinalPageMovesBack(t *testing.T) {
	m := openedTaskModel(t)
	m.Runtime = &taskDeleteIdentityRuntime{}
	s := m.overlay
	s.detail = nil
	item := controlruntime.SubagentSummary{ID: "last", SessionID: "parent", Status: "completed"}
	s.listPage.Items = []controlruntime.SubagentSummary{item}
	s.selected = item.ID
	s.listOffset = 1000
	s.listPage.Total = 1001
	sty := styles.DefaultStyles()
	confirm := components.NewConfirmBar(&sty)
	m.Confirm = confirm.SetDestructive
	m.requestTaskDelete()
	confirm.Respond(true, false)
	if s.listOffset != 0 || s.listPage.Total != 1000 || s.selected != "" {
		t.Fatalf("deleted final page left invalid pagination: offset=%d total=%d selection=%q", s.listOffset, s.listPage.Total, s.selected)
	}
}

func TestTaskDeleteConfirmationDoesNotAffectReplacedPanel(t *testing.T) {
	m := openedTaskModel(t)
	rt := &taskDeleteIdentityRuntime{}
	m.Runtime = rt
	old := controlruntime.SubagentSummary{ID: "old", SessionID: "old-parent", Status: "completed"}
	m.overlay.detail = nil
	m.overlay.listPage.Items = []controlruntime.SubagentSummary{old}
	m.overlay.selected = old.ID
	sty := styles.DefaultStyles()
	confirm := components.NewConfirmBar(&sty)
	m.Confirm = confirm.SetDestructive
	m.requestTaskDelete()
	current := controlruntime.SubagentSummary{ID: "new", SessionID: "new-parent", Status: "completed"}
	next := &overlayState{open: true, sessionID: "new-parent", listPage: controlruntime.SubagentPage{Items: []controlruntime.SubagentSummary{current}}, selected: current.ID}
	m.overlay = next
	confirm.Respond(true, false)
	if rt.deletedID != "" || next.listDirty || next.listRequest != 0 || next.selected != current.ID {
		t.Fatal("old confirmation deleted history or changed the new panel")
	}
}

func TestTaskRefreshPromotesNewDecisions(t *testing.T) {
	rows := make([]controlruntime.SubagentSummary, 20)
	for i := range rows {
		rows[i] = controlruntime.SubagentSummary{SessionID: "parent", ID: fmt.Sprintf("worker-%02d", i), Status: "running"}
	}
	incoming := append([]controlruntime.SubagentSummary(nil), rows...)
	incoming[18].Status, incoming[19].Status = "waiting_question", "waiting_approval"
	got := mergeTaskRows(rows, incoming, false)
	for i, want := range []string{"worker-18", "worker-19", "worker-00"} {
		if got[i].ID != want {
			t.Fatalf("position %d: got %s, want %s", i+1, got[i].ID, want)
		}
	}
	incoming[18].Status = "running"
	got = mergeTaskRows(got, incoming, false)
	if got[0].ID != "worker-19" || got[1].Status != "running" {
		t.Fatal("resolved task still precedes the remaining approval")
	}
}

type decisionListRuntime struct {
	taskFakeRuntime
	filter controlruntime.SubagentFilter
	items  []controlruntime.SubagentSummary
}

func (r *decisionListRuntime) Subagents(f controlruntime.SubagentFilter) (controlruntime.SubagentPage, error) {
	r.filter = f
	return controlruntime.SubagentPage{SessionID: f.SessionID, Total: len(r.items), Items: r.items}, nil
}

func TestTaskPanelShowsBothNewDecisionsAndKeepsSelection(t *testing.T) {
	m := openedTaskModel(t)
	m.SetLanguage("en")
	r := &decisionListRuntime{}
	m.Runtime = r
	for i := 0; i < 20; i++ {
		r.items = append(r.items, controlruntime.SubagentSummary{ID: fmt.Sprintf("worker-%02d", i), SessionID: "parent", Status: "running"})
	}
	refresh := func() {
		m.Update(m.loadTasks()().(taskListMsg))
	}
	refresh()
	m.overlay.selected = m.overlay.selectionKey(r.items[0])
	selected := m.overlay.selected
	r.items[18].Status, r.items[19].Status = "waiting_question", "waiting_approval"
	refresh()
	screen := ansi.Strip(m.View(80, 24))
	visible := 0
	for _, label := range []string{"Awaiting answer", "Awaiting approval"} {
		if strings.Contains(screen, label) {
			visible++
		}
	}
	t.Logf("80x24 visible decisions=%d/2 selected=%s prioritize_active=%t", visible, m.overlay.selected, r.filter.PrioritizeActive)
	if !r.filter.PrioritizeActive || visible != 2 || selected != m.overlay.selected {
		t.Fatal(screen)
	}
	m.overlay.allSessions = true
	refresh()
	if r.filter.PrioritizeActive {
		t.Fatal("all-session archive requested active-first pagination")
	}
}

func TestTaskPanelSignalsDecisionsAboveViewport(t *testing.T) {
	for _, lang := range []i18n.Language{i18n.Chinese, i18n.English} {
		t.Run(string(lang), func(t *testing.T) {
			m := openedTaskModel(t)
			m.SetLanguage(lang)
			r := &decisionListRuntime{}
			m.Runtime = r
			for i := 0; i < 60; i++ {
				r.items = append(r.items, controlruntime.SubagentSummary{ID: fmt.Sprintf("worker-%02d", i), SessionID: "parent", Status: "running"})
			}
			refresh := func() { m.Update(m.loadTasks()().(taskListMsg)) }
			screen := func() string { return ansi.Strip(m.View(80, 24)) }
			refresh()
			processKey(m, "end")
			selected := m.overlay.selected
			r.items[18].Status, r.items[19].Status = "waiting_question", "waiting_approval"
			refresh()
			hint := m.language.Text("Home 查看待处理任务", "Home view pending decisions")
			before := screen()
			if !strings.Contains(before, hint) || m.overlay.selected != selected || strings.Contains(before, Status(m.language, "waiting_question")) || strings.Contains(before, Status(m.language, "waiting_approval")) {
				t.Fatalf("selected=%s, jump hint visible=%t\n%s", m.overlay.selected, strings.Contains(before, hint), before)
			}
			processKey(m, "/")
			if strings.Contains(screen(), hint) {
				t.Fatal("jump advertised while editing a search")
			}
			processKey(m, "enter")
			processKey(m, "home")
			top := screen()
			if !m.overlay.selectedItem().AwaitingInteraction() || strings.Contains(top, hint) ||
				!strings.Contains(top, Status(m.language, "waiting_question")) || !strings.Contains(top, Status(m.language, "waiting_approval")) {
				t.Fatalf("jump did not reveal both decisions: %s", top)
			}
			processKey(m, "end")
			r.items[18].Status, r.items[19].Status = "running", "completed"
			refresh()
			if strings.Contains(screen(), hint) {
				t.Fatal("settled decisions still advertised")
			}
		})
	}
}

func TestTaskGroupToggleIgnoresLatePageAndEscapesEmptyResults(t *testing.T) {
	m := openedTaskModel(t)
	r := &decisionListRuntime{}
	m.Runtime = r
	s := m.overlay
	s.listPage.Items = []controlruntime.SubagentSummary{{ID: "test-agent", GroupID: "plan-A"}}
	s.selected = s.selectionKey(s.listPage.Items[0])
	s.listOffset = 20
	late := taskListMsg{generation: s.generation, request: s.listRequest, page: taskTestPage()}
	cmd := processKey(m, "g")
	if cmd == nil {
		t.Fatal("no group request")
	}
	m.Update(cmd().(taskListMsg))
	m.Update(late)
	if r.filter.GroupID != "plan-A" || r.filter.Offset != 0 || len(s.listPage.Items) != 0 || s.appliedFilter.groupID != "plan-A" {
		t.Fatalf("filter=%+v items=%v", r.filter, s.listPage.Items)
	}
	cmd = processKey(m, "g")
	if cmd == nil {
		t.Fatal("cannot leave empty group")
	}
	m.Update(cmd().(taskListMsg))
	if r.filter.GroupID != "" || s.appliedFilter.groupID != "" {
		t.Fatal(r.filter)
	}
}

type attentionListRuntime struct {
	taskFakeRuntime
	resolved bool
}

func (r *attentionListRuntime) Subagents(f controlruntime.SubagentFilter) (controlruntime.SubagentPage, error) {
	p := taskTestPage()
	p.Items = p.Items[:1]
	p.Total = 1
	if f.AttentionOnly {
		if r.resolved {
			page := controlruntime.SubagentPage{SessionID: "parent"}
			if f.DetailTaskID == "test-agent" && f.DetailSessionID == "parent" {
				page.ResolvedDetail = &p.Items[0]
			}
			return page, nil
		}
		p.Items[0].Status = "partial"
		p.Items[0].Attention = "decision"
	}
	return p, nil
}

func TestTaskAttentionResolutionRefreshesOpenDetail(t *testing.T) {
	m := openedTaskModel(t)
	r := &attentionListRuntime{}
	m.Runtime = r
	s := m.overlay
	s.groupID = "plan"
	s.listOffset = 20
	cmd := processKey(m, "f")
	if cmd == nil {
		t.Fatal("missing focus request")
	}
	m.Update(cmd().(taskListMsg))
	if !s.appliedFilter.attentionOnly || s.appliedFilter.groupID != "plan" || s.listOffset != 0 || !strings.Contains(ansi.Strip(m.View(110, 24)), "待决策") {
		t.Fatal(m.View(110, 24))
	}
	openTestDetail(m)
	r.resolved = true
	m.Update(m.loadTasks()().(taskListMsg))
	if s.detail == nil || s.detail.info.Status != "running" || len(s.listPage.Items) != 0 || s.selected != "" {
		t.Fatalf("resolved detail=%v items=%v", s.detail, s.listPage.Items)
	}
	processKey(m, "esc")
	if !strings.Contains(ansi.Strip(m.View(110, 24)), "没有异常或待处理") {
		t.Fatal(m.View(110, 24))
	}
	cmd = processKey(m, "f")
	if cmd == nil {
		t.Fatal("cannot exit empty attention list")
	}
	m.Update(cmd().(taskListMsg))
	if s.appliedFilter.attentionOnly || s.appliedFilter.groupID != "plan" || len(s.listPage.Items) != 1 {
		t.Fatal(s.listPage.Items)
	}
}

func TestGroupReviewAvailableDuringEmptyAttentionSearch(t *testing.T) {
	m := openedTaskModel(t)
	var report string
	m.ShowInfo = func(title, body string) { report = body }

	s := m.overlay
	s.listPage.Items = nil
	s.attentionOnly = true
	s.groupID = "A"
	s.listPage = controlruntime.SubagentPage{GroupReview: &protocol.GroupReview{GroupID: "A", Tasks: 4, Active: 1, WithoutChecks: 1, ReportedEvidence: protocol.ReportedEvidence{Files: 3, Failed: 1, Passed: 2, Risks: 2}}}
	view := ansi.Strip(m.View(112, 24))
	if !strings.Contains(view, "v 执行统计") || strings.Contains(view, "文件条目") {
		t.Fatal(view)
	}
	processKey(m, "v")
	if report == "" {
		t.Fatal("missing statistics")
	}
	view = report
	for _, want := range []string{"整组 4", "文件条目 3", "检查通过 2/3\n失败 1\n风险 2", "未单列检查项的任务 1"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q in %s", want, view)
		}
	}
	report = ""
	s.groupID = "B"
	processKey(m, "v")
	if report != "" || strings.Contains(ansi.Strip(m.View(112, 24)), "执行统计") {
		t.Fatal("showed stale workline")
	}
}

func TestGroupListTitleFirstAndReviewReturn(t *testing.T) {
	m := openedTaskModel(t)
	var report string
	m.ShowInfo = func(title, body string) { report = body }

	s := m.overlay
	id := "queued_27d735da-3ece-49ba-acee-999cad9e1e2e"
	s.groupID = id
	m.GroupTitle = func(session, group string) string {
		if session == s.sessionID && group == id {
			return "第 1 组"
		}
		return ""
	}
	s.listPage.Items = []controlruntime.SubagentSummary{
		{ID: "673feb84", Background: true, Title: "Super Agent 架构梳理（收尾）", Status: "completed", Attention: "verification_gap"},
		{ID: "2a37728c", Background: true, Title: "梳理 Super Agent 架构", Status: "partial"},
	}
	s.selected = s.selectionKey(s.listPage.Items[1])
	s.listPage.Total = 2
	s.listPage.GroupReview = &protocol.GroupReview{GroupID: id, Tasks: 2, Incomplete: 1, IsolatedFileTasks: 2, ReportedEvidence: protocol.ReportedEvidence{Files: 77, Passed: 13, NotRun: 2, Gaps: 11, Risks: 5, Unfinished: 5}}
	for _, size := range [][2]int{{112, 24}, {48, 14}, {32, 10}, {160, 32}} {
		w, h := size[0], size[1]
		raw := ansi.Strip(m.View(w, h))
		if lipgloss.Width(raw) > w || lipgloss.Height(raw) > h || !strings.Contains(raw, "第 1 组") || !strings.Contains(raw, "已完成") || strings.Contains(raw, "待验证") || !strings.Contains(raw, "› 梳理") || !strings.Contains(raw, "部分完成") {
			t.Fatal(raw)
		}
		for _, hidden := range []string{"queued_", "673feb84", "后台 ·", "文件条目", "未成功", "投递失败"} {
			if strings.Contains(raw, hidden) {
				t.Fatal(raw)
			}
		}
		if w == 112 && (!strings.Contains(raw, "? 快捷键") || strings.Contains(raw, "a 范围")) {
			t.Fatal(raw)
		}
	}
	sel := s.selected
	m.Key(tea.KeyPressMsg{Code: 'v', Text: "v"})
	if report == "" || !strings.Contains(report, id) || !strings.Contains(report, "检查通过 13/15") || strings.Contains(report, "投递失败 0") {
		t.Fatal("invalid group stats")
	}
	report = ""
	if report != "" || !s.open || s.selected != sel {
		t.Fatal("lost group state")
	}
	processKey(m, "?")
	if report == "" || !strings.Contains(report, "a 范围") || !strings.Contains(report, "/ 搜索") {
		t.Fatal("missing group shortcuts")
	}
	report = ""
	s.listPage.Items[1].Title = s.listPage.Items[0].Title
	if raw := ansi.Strip(m.View(112, 24)); !strings.Contains(raw, "673feb84") || !strings.Contains(raw, "2a37728c") {
		t.Fatal(raw)
	}
}

func TestTaskRowsStayCompact(t *testing.T) {
	m := openedTaskModel(t)
	items := []controlruntime.SubagentSummary{
		{Title: "compose panic 可达性验证", GroupSize: 10, GroupDone: 1, Status: "partial"},
		{Title: "看看目前的superagent模块架构是怎样的", GroupSize: 2, GroupDone: 1, Status: "partial"},
		{Title: "调查工作区未提交改动", GroupSize: 1, GroupDone: 1, Status: "completed", Attention: "verification_gap"},
	}
	for i := range items {
		items[i].GroupID = fmt.Sprint(i)
	}
	items[1].GroupTitle = items[1].Title
	m.overlay.listPage.Items = items
	m.overlay.selected = m.overlay.selectionKey(items[2])
	m.overlay.listPage.Total = len(items)
	for _, width := range []int{24, 48, 80, 156} {
		panel := ansi.Strip(m.View(width, 14))
		if lipgloss.Width(panel) > width || lipgloss.Height(panel) > 14 || !strings.Contains(panel, "› 调查") || strings.Contains(panel, "1/1 ") {
			t.Fatal(panel)
		}
		if width >= 48 && (!strings.Contains(panel, "3 项需求 · 13 个子任务") || !strings.Contains(panel, "已完成") || strings.Contains(panel, "待验证") || !strings.Contains(panel, "进度")) {
			t.Fatal(panel)
		}
		raw := ansi.Strip(m.groupTaskRows(items, 2, width, false))
		lines := strings.Split(raw, "\n")
		if len(lines) != 3 || !strings.HasPrefix(lines[2], "› ") || ansi.StringWidth(lines[2]) != width || lipgloss.Width(raw) > width {
			t.Fatal(raw)
		}
		if width >= 80 {
			if !strings.Contains(lines[1], items[1].Title) {
				t.Fatal(raw)
			}
			col := -1
			if strings.Contains(lines[2], "1/1") {
				t.Fatal(raw)
			}
			for _, line := range lines[:2] {
				before, _, ok := strings.Cut(line, "/")
				if !ok || col >= 0 && ansi.StringWidth(before) != col {
					t.Fatal(raw)
				}
				col = ansi.StringWidth(before)
			}
		}
	}
}

func TestRequestStatusSeparatesReviewFromDelivery(t *testing.T) {
	m := openedTaskModel(t)
	for _, tc := range []struct{ delivery, attention, want string }{
		{"pending", "verification_gap", "整理结果"},
		{"claimed", "limitations", "整理结果"},
		{"failed", "", "投递失败"},
		{"delivered", "limitations", "已完成"},
		{"delivered", "verification_gap", "已完成"},
		{"delivered", "check_failed", "失败"},
	} {
		row := controlruntime.SubagentSummary{GroupSize: 1, GroupDone: 1, Title: "检查", Status: "completed", Delivery: tc.delivery, Attention: tc.attention}
		got := ansi.Strip(m.groupTaskRows([]controlruntime.SubagentSummary{row}, 0, 48, true))
		if !strings.Contains(got, tc.want) || strings.Contains(got, "1/1") {
			t.Fatal(got)
		}
	}
}

func TestTaskDetailKeepsExecutionAndAttentionSeparate(t *testing.T) {
	m := openedTaskModel(t)
	for _, tc := range []struct{ status, attention, want string }{

		{"completed", "delivery_failed", "投递失败"},
		{"partial", "check_failed", "检查失败"},
	} {
		d := &taskDetail{info: controlruntime.SubagentSummary{Status: tc.status, Attention: tc.attention}}
		fields := m.taskDetailFields(d, true)
		if len(fields) < 2 || fields[0] != Status(m.language, tc.status) || !strings.Contains(fields[1], tc.want) {
			t.Fatal(fields)
		}
	}
}

func TestTaskOverviewSeparatesMetadataFromSummary(t *testing.T) {
	m := openedTaskModel(t)
	var report string
	m.ShowInfo = func(title, body string) { report = body }

	openTestDetail(m)
	d := m.overlay.detail
	d.info = controlruntime.SubagentSummary{
		ID: "worker-id", GroupID: "run_private", Background: true, Status: "partial", Delivery: "delivered", DeliveryAttempts: 1, BackgroundTokens: 2400048,
		AttemptReport: protocol.AttemptReport{Evidence: protocol.ReportedEvidence{Passed: 5, Failed: 1, Blocked: 2, Unfinished: 6, Gaps: 4},
			NextAction: strings.Repeat("继续静态审查", 20) + "最后一项", ReportedFileCount: 2, ReportedFiles: []string{"a.go", "b.go"}},
	}
	d.fullPrompt = new("审查改动")
	d.attempt = nil
	m.rebuildTaskDetail()
	for _, width := range []int{38, 80, 160} {
		view := ansi.Strip(m.View(width, 30))
		for _, v := range []string{"worker-id", "run_private", "2400048", "验证缺口", "最后一项", "a.go", "[Attempt budget]", "[Current delegated task]", "[Read-only inspection]"} {
			if strings.Contains(view, v) {
				t.Fatalf("unexpected %s in %s", v, view)
			}
		}
		for _, v := range []string{"审查改动", "检查通过 5/8", "未完成  6 项", "后续建议", "?"} {
			if !strings.Contains(view, v) {
				t.Fatalf("missing %s in %s", v, view)
			}
		}
		for _, line := range strings.Split(view, "\n") {
			if strings.HasPrefix(line, "│ 继续静态") || ansi.StringWidth(line) > width || (strings.Contains(line, "未完成") && strings.Contains(line, "后续建议")) {
				t.Fatal(line)
			}
		}
	}
	processKey(m, "?")
	if report == "" {
		t.Fatal("missing info panel")
	}
	for _, v := range []string{"worker-id", "run_private", "2400048", "验证缺口 4", "最后一项", "a.go\n  b.go", "结果已送达"} {
		if !strings.Contains(report, v) {
			t.Fatalf("missing %s in %s", v, report)
		}
	}
}

func TestCompletedTaskGapsOnlyInTaskInformation(t *testing.T) {
	m := openedTaskModel(t)
	d := &taskDetail{info: controlruntime.SubagentSummary{Status: "completed", Background: true, AttemptReport: protocol.AttemptReport{Evidence: protocol.ReportedEvidence{Gaps: 4, NotRun: 1}}}}
	if fields := m.taskDetailFields(d, true); len(fields) != 1 || fields[0] != Status(m.language, "completed") {
		t.Fatal(fields)
	}
	if info := m.taskInfoText(d.info); !strings.Contains(info, "验证缺口 4") || !strings.Contains(info, "未运行 1") {
		t.Fatal(info)
	}
}

func TestDuplicateTaskNameUsesDisplayWidth(t *testing.T) {
	m := openedTaskModel(t)
	items := []controlruntime.SubagentSummary{
		{ID: "12345678", Title: "abcdefghijklmnopqrstuvwxyz", Status: "completed"},
		{ID: "abcdefgh", Title: "abcdefghijklmnopqrstuvwxyz", Status: "completed"},
		{GroupSize: 2, GroupDone: 1, GroupTitle: "另一组", Status: "running"},
	}
	got := ansi.Strip(m.groupTaskRows(items, 0, 80, true))
	if !strings.Contains(got, "abcdefghijklmnopqrst… · 12345678") || !strings.Contains(got, "进度") {
		t.Fatal(got)
	}
}

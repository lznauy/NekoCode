package app

import (
	"context"
	"fmt"
	"strings"
	"unicode"

	"nekocode/internal/i18n"
	"nekocode/internal/worktree"
	"nekocode/protocol"
	"nekocode/session"
)

// Use saved observations so opening the menu never starts a Git scan per task.
func worktreeItems(parent string) ([]protocol.WorktreeItem, error) {
	items := []protocol.WorktreeItem{}
	if parent == "" {
		return items, nil
	}
	rows, err := worktree.List(parent)
	if err != nil || len(rows) == 0 {
		return items, err
	}
	tasks, _ := session.ListSubagents(parent)
	byID := make(map[string]*session.SubagentInfo, len(tasks))
	for i := range tasks {
		byID[tasks[i].ID] = &tasks[i]
	}
	for _, r := range rows {
		item := protocol.WorktreeItem{SessionID: parent, TaskID: r.TaskID, Path: r.Path, Base: r.Base, SourceHead: r.SourceHead, Snapshot: r.Snapshot, Removing: r.Removing, Repository: r.Repository, Summary: r.Changes, AppliedPatchID: r.AppliedPatchID}
		if t := byID[r.TaskID]; t != nil {
			item.Title = t.Title
			item.Status = t.Status
		}
		items = append(items, item)
	}
	return items, nil
}

func worktreePanel(ctx context.Context, parent string) protocol.CommandMenu {
	tr := i18n.FromContext(ctx, i18n.English).Text
	menu := protocol.CommandMenu{Title: "Manage worktrees"}
	rows, err := worktreeItems(parent)
	if err != nil {
		menu.Empty = err.Error()
		return menu
	}
	for _, r := range rows {
		label := strings.Join(strings.FieldsFunc(r.Title, func(c rune) bool { return unicode.IsControl(c) || unicode.IsSpace(c) }), " ")
		if label == "" {
			label = r.TaskID
		}
		source := "HEAD"
		if r.Snapshot {
			source = tr("快照", "Snapshot")
		}
		item := protocol.CommandMenuItem{Label: protocol.SubagentTextPreview(label, 48), Description: source + " · " + r.TaskID, Submit: true}
		add := func(name, action string) {
			item.Actions = append(item.Actions, protocol.CommandMenuAction{Label: name, Value: "/worktree " + action + " " + r.TaskID})
		}
		s := r.Summary
		switch {
		case r.Removing:
			item.Tag = tr("清理中断", "Cleanup pending")
			add(tr("重试", "Retry"), "remove")
		case protocol.TaskActive(r.Status):
			item.Tag = tr("进行中", "Active")
			item.Actions = []protocol.CommandMenuAction{{Label: tr("列表", "List"), Value: "/worktree list"}}
		default:
			switch s.State {
			case "none":
				item.Tag = tr("无改动", "No changes")
			case "applied":
				item.Tag = tr("曾应用", "Previously applied")
			case "changed":
				item.Tag = tr("副本有改动", "Checkout changed")
			default:
				item.Tag = tr("未检查", "Unchecked")
			}
			if r.Status == "completed" {
				item.Tag = tr("任务完成", "Task complete") + " · " + item.Tag
			}
			if s.Files > 0 {
				item.Tag += fmt.Sprintf(" · %d +%d -%d", s.Files, s.Added, s.Deleted)
			}
			add(tr("差异", "Diff"), "diff")
			add(tr("检查", "Verify"), "verify")
			if s.State != "applied" && s.State != "none" {
				add(tr("应用", "Apply"), "apply")
			}
			add(tr("移除", "Remove"), "remove")
		}
		item.Value = item.Actions[0].Value
		menu.Items = append(menu.Items, item)
	}
	menu.Items = append(menu.Items,
		protocol.CommandMenuItem{Value: "/worktree list", Label: tr("当前会话路径", "Current paths"), Submit: true},
		protocol.CommandMenuItem{Value: "/worktree list --all", Label: tr("全部会话", "All sessions"), Submit: true},
		protocol.CommandMenuItem{Value: "/worktree prune", Label: tr("清理预览", "Prune preview"), Submit: true})
	return menu
}

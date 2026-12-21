package taskpanel

import (
	"context"
	"fmt"

	tea "charm.land/bubbletea/v2"

	"nekocode/client/tui/components"
	controlruntime "nekocode/runtime"
)

func (s *overlayState) selectedIndex() int {
	for i, item := range s.listPage.Items {
		if s.selectionKey(item) == s.selected {
			return i
		}
	}
	return -1
}

// Retain the current selection across refreshes and local deletions.
func (s *overlayState) restoreSelection(fallback int) {
	items := s.listPage.Items
	if len(items) == 0 {
		s.selected = ""
	} else if s.selectedIndex() < 0 {
		s.selected = s.selectionKey(items[min(fallback, len(items)-1)])
	}
}

func (s *overlayState) selectedItem() controlruntime.SubagentSummary {
	if i := s.selectedIndex(); i >= 0 {
		return s.listPage.Items[i]
	}
	return controlruntime.SubagentSummary{}
}

func (m *Model) changeTaskGroup(group string) tea.Cmd {
	s := m.overlay
	s.directDetail = false
	s.singleRequest = 0
	if group != "" {
		s.parentRow, s.parentOffset = s.selected, s.listOffset
		item := s.selectedItem()
		s.parentTitle = components.SingleLine(item.GroupTitle)
		if item.GroupSize > 0 && s.parentTitle == "" {
			s.parentTitle = components.SingleLine(item.Title)
		}
		s.listOffset = 0
	} else {
		s.restoreRow, s.listOffset = s.parentRow, s.parentOffset
		s.parentRow, s.parentOffset = "", 0
		s.parentTitle = ""
	}
	s.groupID = group
	s.listError = ""
	return m.loadTasks()
}

type taskDeleter interface {
	DeleteSubagent(context.Context, string, string) error
}

func (m *Model) requestTaskDelete() tea.Cmd {
	rt, ok := m.Runtime.(taskDeleter)
	if !ok {
		return nil
	}
	s := m.overlay
	if s == nil {
		return nil
	}
	generation := s.generation
	for _, item := range s.listPage.Items {
		if item.GroupSize > 0 || s.selectionKey(item) != s.selected {
			continue
		}
		parent, id := item.SessionID, item.ID
		m.Confirm(m.language.Text("删除任务", "Delete task"), fmt.Sprintf(m.language.Text("删除 %s 的任务记录和专属输出？保留工作区修改，仅回收未改动且未应用过补丁的工作树。", "Delete the records and saved output for %s? Keep workspace edits and reclaim only unchanged worktrees with no prior application."), id), m.language.Text("删除", "Delete"), func(confirmed bool) {
			if !confirmed || m.overlay != s || !s.open || s.generation != generation {
				return
			}
			if err := rt.DeleteSubagent(context.Background(), parent, id); err != nil {
				s.listError = err.Error()
				return
			}
			deletedIndex, removed := 0, 0
			kept := s.listPage.Items[:0]
			for index, row := range s.listPage.Items {
				if row.ID == id && row.SessionID == parent {
					deletedIndex = index
					removed++
					continue
				}
				kept = append(kept, row)
			}
			clear(s.listPage.Items[len(kept):])
			s.listPage.Items = kept
			s.invalidateList()
			s.listError = ""
			s.listPage.Total = max(0, s.listPage.Total-removed)
			if len(kept) == 0 && s.listOffset > 0 {
				s.listOffset = max(0, s.listOffset-ListPageSize)
			}
			s.restoreSelection(deletedIndex)
			if s.savedDetail != nil && s.savedDetail.info.ID == id && s.savedDetail.info.SessionID == parent {
				s.savedDetail = nil
			}
			if s.detail != nil && s.detail.info.ID == id && s.detail.info.SessionID == parent {
				s.stopStream()
				s.detail.request++
				s.detail = nil
			}
		})

		return nil
	}
	return nil
}

func taskIdentity(item controlruntime.SubagentSummary) string {
	if item.GroupSize > 0 {
		return item.SessionID + "\x00group\x00" + item.GroupID
	}
	return item.SessionID + "\x00" + item.ID
}

func sameTask(left, right controlruntime.SubagentSummary) bool {
	return left.ID == right.ID && left.SessionID == right.SessionID
}

func (s *overlayState) selectionKey(item controlruntime.SubagentSummary) string {
	if s.allSessions || item.GroupSize > 0 {
		return taskIdentity(item)
	}
	return item.ID
}

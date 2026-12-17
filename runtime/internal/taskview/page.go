package taskview

import (
	"cmp"
	"slices"
	"strings"

	"nekocode/protocol"
	"nekocode/runtime/api"
)

const promptPreviewLimit = 1024

// Only the pointer slice is ours. Review and detail use the complete
// authorized selection, including tasks outside the requested page.
func selectTasks(filter api.SubagentFilter, items []*api.SubagentSummary) ([]*api.SubagentSummary, api.SubagentPage) {
	page := api.SubagentPage{SessionID: filter.SessionID}
	if filter.GroupID != "" {
		page.GroupReview = &protocol.GroupReview{GroupID: filter.GroupID}
	}
	follow := filter.DetailTaskID != "" && filter.DetailSessionID != "" && filter.DetailSessionID == filter.SessionID
	selected := items[:0]
	for _, item := range items {
		if !filter.RoleScope.Allows(item.Owner) || filter.GroupID != "" && item.GroupID != filter.GroupID {
			continue
		}
		if page.GroupReview != nil {
			page.GroupReview.AddTask(item.Status, item.Delivery, item.Isolation, item.CurrentReport().Evidence)
		}
		if filter.AttentionOnly && item.AttentionReason() == "" {
			if follow && item.SessionID == filter.DetailSessionID && item.ID == filter.DetailTaskID {
				detail := preview(*item)
				page.ResolvedDetail = &detail
			}
			continue
		}
		if filter.Status != "" && item.Status != filter.Status {
			continue
		}
		if filter.Query != "" && !strings.Contains(strings.ToLower(item.ID+" "+item.Profile+" "+protocol.SubagentTextPreview(item.Prompt, promptPreviewLimit)+" "+item.Title), filter.Query) {
			continue
		}
		selected = append(selected, item)
	}
	page.Total = len(selected)
	return selected, page
}

func paginate(filter api.SubagentFilter, items []*api.SubagentSummary) (api.SubagentPage, error) {
	filter.Query = strings.ToLower(strings.TrimSpace(filter.Query))
	selected, page := selectTasks(filter, items)

	// Cross-session queries can request a count after their page fills.
	// Request grouping changes the total, but only a visible row needs a position.
	withRows := filter.Limit > 0 && filter.Offset < page.Total
	if withRows {
		slices.SortFunc(selected, func(a, b *api.SubagentSummary) int {
			if filter.PrioritizeActive || filter.AttentionOnly {
				return cmp.Or(taskPriority(a.Status)-taskPriority(b.Status), b.UpdatedAt.Compare(a.UpdatedAt), strings.Compare(a.ID, b.ID))
			}
			return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
		})
	}
	var positions []int
	if filter.GroupRequests && !filter.AllSessions && filter.GroupID == "" && !filter.AttentionOnly && filter.Query == "" && filter.Status == "" {
		if withRows {
			positions = make([]int, len(selected))
		}
		page.Total = requestPositions(selected, positions)
	}
	if filter.Offset > page.Total {
		page.Items = []api.SubagentSummary{}
		page.NextOffset = page.Total
		return page, api.ErrTaskPagePastEnd
	}
	n := min(page.Total-filter.Offset, filter.Limit)
	page.NextOffset = filter.Offset + n
	page.HasMore = page.NextOffset < page.Total
	page.Items = make([]api.SubagentSummary, n)
	if positions != nil {
		fillRequests(page.Items, selected, positions, filter.Offset)
	} else {
		for i := range page.Items {
			page.Items[i] = preview(*selected[filter.Offset+i])
		}
	}
	return page, nil
}

// Only returned rows and the resolved detail need detached display fields.
func preview(item api.SubagentSummary) api.SubagentSummary {
	item.AttemptReport = item.CurrentReport()
	item.Attention = item.AttentionReason()
	item.Skills = slices.Clone(item.Skills)
	item.After = slices.Clone(item.After)
	item.ReportedFiles = slices.Clone(item.ReportedFiles)
	item.Prompt = protocol.SubagentTextPreview(item.Prompt, promptPreviewLimit)
	item.Phase = protocol.SubagentTextPreview(item.Phase, 1024)
	item.Result = protocol.SubagentTextPreview(item.Result, 4096)
	item.Error = protocol.SubagentTextPreview(item.Error, 1024)
	if item.LatestAttempt != nil {
		last := *item.LatestAttempt
		last.Prompt = protocol.SubagentTextPreview(last.Prompt, promptPreviewLimit)
		last.Result = protocol.SubagentTextPreview(last.Result, 4096)
		item.LatestAttempt = &last
	}
	return item
}

// A request occupies its first worker's position. Index before pagination
// so workers outside the displayed range still contribute to their row.
func requestPositions(items []*api.SubagentSummary, positions []int) int {
	type key struct{ session, group string }
	index := make(map[key]int)
	total := 0
	for i, item := range items {
		pos := total
		if item.Background && item.GroupID != "" {
			k := key{item.SessionID, item.GroupID}
			if prev, ok := index[k]; ok {
				pos = prev
			} else {
				index[k] = pos
			}
		}
		if pos == total {
			total++
		}
		if positions != nil {
			positions[i] = pos
		}
	}
	return total
}

func fillRequests(rows []api.SubagentSummary, items []*api.SubagentSummary, positions []int, offset int) {
	for i, pos := range positions {
		pos -= offset
		if pos < 0 || pos >= len(rows) {
			continue
		}
		item := items[i]
		row := &rows[pos]
		if !item.Background || item.GroupID == "" {
			*row = preview(*item)
			continue
		}
		if row.GroupSize == 0 {
			// A request is only a navigation target. Never copy child capabilities.
			row.SessionID, row.GroupID = item.SessionID, item.GroupID
			row.CreatedAt, row.Title, row.Status = item.CreatedAt, item.Title, item.Status
		}
		addRequestTask(row, item)
	}
	for i := range rows {
		row := &rows[i]
		if row.GroupSize == 0 {
			continue
		}
		if row.GroupDone > 0 && row.GroupDone < row.GroupSize && !protocol.TaskActive(row.Status) {
			row.Status = "partial"
		}
		if row.Status != "completed" {
			if row.Delivery != "failed" {
				row.Delivery = ""
			}
			row.Attention = ""
		}
	}
}

func addRequestTask(row, item *api.SubagentSummary) {
	// Keep the fallback title stable when active workers move to the front.
	if row.GroupTitle == "" {
		if item.Title != "" && (row.Title == "" || item.CreatedAt.Before(row.CreatedAt) || item.CreatedAt.Equal(row.CreatedAt) && item.Title < row.Title) {
			row.Title, row.CreatedAt = item.Title, item.CreatedAt
		}
		if strings.TrimSpace(item.GroupTitle) != "" {
			row.GroupTitle, row.Title = item.GroupTitle, item.GroupTitle
		}
	}
	row.GroupSize++
	if item.UpdatedAt.After(row.UpdatedAt) {
		row.UpdatedAt = item.UpdatedAt
	}
	if item.Status == "completed" {
		row.GroupDone++
		if attention := item.AttentionReason(); row.Attention == "" || attention == "check_failed" {
			row.Attention = attention
		}
	}
	// The list orders active workers by recency. A request with both
	// running and queued workers is already running, regardless of recency.
	if taskPriority(item.Status) < taskPriority(row.Status) || item.Status == "running" && protocol.TaskQueued(row.Status) {
		row.Status = item.Status
	}
	switch {
	case item.Delivery == "failed":
		row.Delivery = "failed"
	case item.Delivery == "stopped" && row.Delivery != "failed":
		row.Delivery = "stopped"
	case row.Delivery == "" && protocol.TaskReviewOpen(item.Delivery):
		row.Delivery = "pending"
	}
	if !protocol.TaskActive(row.Status) && (item.Delivery == "failed" || item.Status == "failed" || item.Status == "blocked" || item.Status == "unavailable") {
		row.Status = "failed"
	}
}

func taskPriority(status string) int {
	switch {
	case protocol.TaskAwaitingInteraction(status):
		return 0
	case protocol.TaskActive(status):
		return 1
	case status == "completed":
		return 3
	default:
		return 2
	}
}

package taskview

import (
	"sort"
	"strings"

	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/backgroundstate"
)

func paginate(filter api.SubagentFilter, items []api.SubagentSummary) (api.SubagentPage, error) {
	query := strings.ToLower(strings.TrimSpace(filter.Query))
	selected := make([]api.SubagentSummary, 0, len(items))
	for _, item := range items {
		if !filter.RoleScope.Allows(item.Owner) {
			continue
		}
		item.Prompt = protocol.SubagentTextPreview(item.Prompt, 1024)
		item.Phase = protocol.SubagentTextPreview(item.Phase, 1024)
		item.Result = protocol.SubagentTextPreview(item.Result, 4096)
		item.Error = protocol.SubagentTextPreview(item.Error, 1024)
		if item.LatestAttempt != nil {
			item.LatestAttempt.Prompt = protocol.SubagentTextPreview(item.LatestAttempt.Prompt, 1024)
			item.LatestAttempt.Result = protocol.SubagentTextPreview(item.LatestAttempt.Result, 4096)
		}
		if filter.Status != "" && item.Status != filter.Status {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(item.ID+" "+item.Profile+" "+item.Prompt+" "+item.Title), query) {
			continue
		}
		selected = append(selected, item)
	}
	sort.Slice(selected, func(i, j int) bool {
		if filter.PrioritizeActive {
			a, b := selected[i], selected[j]
			activeA, activeB := backgroundstate.Pending(a.Status), backgroundstate.Pending(b.Status)
			if activeA != activeB {
				return activeA
			}
			if (a.Status == "completed") != (b.Status == "completed") {
				return a.Status != "completed"
			}
			if !a.UpdatedAt.Equal(b.UpdatedAt) {
				return a.UpdatedAt.After(b.UpdatedAt)
			}
			return a.ID < b.ID
		}
		if !selected[i].CreatedAt.Equal(selected[j].CreatedAt) {
			return selected[i].CreatedAt.Before(selected[j].CreatedAt)
		}
		return selected[i].ID < selected[j].ID
	})
	if filter.Offset > len(selected) {
		return api.SubagentPage{SessionID: filter.SessionID, Items: []api.SubagentSummary{}, Total: len(selected), NextOffset: len(selected)}, api.ErrTaskPagePastEnd
	}
	end := min(len(selected), filter.Offset+filter.Limit)
	return api.SubagentPage{SessionID: filter.SessionID, Items: selected[filter.Offset:end], Total: len(selected), NextOffset: end, HasMore: end < len(selected)}, nil
}

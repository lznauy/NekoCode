package standard

import (
	"context"
	"time"

	"nekocode/protocol"
	"nekocode/provider/types"
	controlruntime "nekocode/runtime"
	"nekocode/runtime/standard/internal/viewmodel"
	"nekocode/session"
	"nekocode/tools/taskbridge"
)

func (a *adapter) wireTaskLister(rt *controlruntime.Runtime) {
	a.bot.WireTaskLister(func(ctx context.Context, filter taskbridge.TaskListFilter) (taskbridge.TaskPage, error) {
		if err := ctx.Err(); err != nil {
			return taskbridge.TaskPage{}, err
		}
		page, err := rt.Subagents(controlruntime.SubagentFilter{RoleScope: protocol.TaskRoleFromContext(ctx), SessionID: filter.SessionID, AttentionOnly: filter.AttentionOnly, GroupID: filter.GroupID, PrioritizeActive: filter.PrioritizeActive, Query: filter.Query, Status: filter.Status, Offset: filter.Offset, Limit: filter.Limit})
		if err != nil {
			return taskbridge.TaskPage{}, err
		}
		out := taskbridge.TaskPage{GroupReview: page.GroupReview, SessionID: page.SessionID, Total: page.Total, NextOffset: page.NextOffset, HasMore: page.HasMore, Items: make([]taskbridge.TaskSummary, 0, len(page.Items))}
		for _, item := range page.Items {
			out.Items = append(out.Items, taskListSummary(item))
		}
		return out, nil
	})
}

func taskListSummary(item controlruntime.SubagentSummary) taskbridge.TaskSummary {
	summary := taskbridge.TaskSummary{Attention: item.Attention, GroupID: item.GroupID, WorkspaceKind: item.WorkspaceKind, Isolation: item.Isolation, Recorded: item.Recorded, ID: item.ID, Title: item.Title, Profile: item.Profile, Status: item.Status, Prompt: item.Prompt, BeforeAttempt: item.AwaitingAttempt(), RunCount: item.RunCount}
	summary.AttemptReport = item.CurrentReport()
	summary.Result = item.Result
	summary.QueueReason, summary.SchedulingNote = item.QueueReason, item.SchedulingNote
	summary.Delivery = item.Delivery
	if attempt := item.LatestAttempt; attempt != nil {
		summary.LatestAttempt = &taskbridge.TaskAttemptSummary{ID: attempt.ID, Seq: attempt.Seq, Status: attempt.Status, Result: attempt.Result}
	}
	return summary
}

// Read with an explicit parent identity so delayed requests cannot switch
// conversations when the user navigates to another session.
func subagents(parentID string) ([]controlruntime.SubagentSummary, error) {
	return subagentSummaries(session.ListSubagents(parentID))
}

func subagentsForAuthorization(parentID string) ([]controlruntime.SubagentSummary, error) {
	return subagentSummaries(session.ListSubagentsForAuthorization(parentID))
}

func subagentSummaries(infos []session.SubagentInfo, err error) ([]controlruntime.SubagentSummary, error) {
	if err != nil {
		return nil, err
	}
	out := make([]controlruntime.SubagentSummary, 0, len(infos))
	for _, info := range infos {
		updated := subagentTime(info.UpdatedAt)
		if info.UpdatedAtNano > 0 {
			updated = time.Unix(0, info.UpdatedAtNano)
		}
		var owner protocol.RoleIdentity
		var latest *controlruntime.SubagentAttemptSummary
		if info.LatestAttempt != nil {
			owner = info.LatestAttempt.Delegator.RoleIdentity
			converted := convertSubagentAttempt(*info.LatestAttempt)
			latest = &converted
		}
		out = append(out, controlruntime.SubagentSummary{GroupID: info.GroupID, Background: info.LatestAttempt != nil && info.LatestAttempt.RuntimeResult, Owner: owner, WorkspaceKind: info.WorkspaceKind, Isolation: info.Isolation, Recorded: info.Status != "unavailable", ID: info.ID, SessionID: info.ParentSessionID, Title: info.Title, Profile: info.Profile, Skills: info.Skills, Prompt: info.Prompt, Status: info.Status, RunCount: info.RunCount, Result: info.Result, Error: info.Error, TranscriptSeq: info.TranscriptSeq, CreatedAt: subagentTime(info.CreatedAt), UpdatedAt: updated, LatestAttempt: latest})
	}
	return out, nil
}

func subagentTime(seconds int64) time.Time {
	if seconds <= 0 {
		return time.Time{}
	}
	return time.Unix(seconds, 0)
}

func convertSubagentAttempt(attempt session.SubagentAttempt) controlruntime.SubagentAttemptSummary {
	return controlruntime.SubagentAttemptSummary{
		Summary: attempt.Summary, ID: attempt.ID, Seq: attempt.Seq, Prompt: attempt.Prompt, Status: attempt.Status, Result: attempt.Result,
		StartedAt: subagentTime(attempt.StartedAt), EndedAt: subagentTime(attempt.EndedAt), TranscriptStart: attempt.TranscriptStart, TranscriptEnd: attempt.TranscriptEnd,
		TotalTokens: attempt.TotalTokens, CacheHitTokens: attempt.CacheHitTokens, CacheMissTokens: attempt.CacheMissTokens,
		ToolUseCount: attempt.ToolUseCount, DurationMs: attempt.DurationMs, ContextTokens: attempt.ContextTokens, ContextWindow: attempt.ContextWindow,
	}
}

func subagentAttempts(parentID, id string, before, limit int) (controlruntime.SubagentAttemptPage, error) {
	page, err := session.SubagentAttempts(parentID, id, before, limit)
	if err != nil {
		return controlruntime.SubagentAttemptPage{}, err
	}
	out := controlruntime.SubagentAttemptPage{SessionID: parentID, SubagentID: id, Before: page.Before, End: page.End, Total: page.Total, HasMore: page.HasMore, Attempts: make([]controlruntime.SubagentAttemptSummary, 0, len(page.Attempts))}
	for _, attempt := range page.Attempts {
		out.Attempts = append(out.Attempts, convertSubagentAttempt(attempt))
	}
	return out, nil
}

func subagentHistory(parentID, id string, before, limit int) (controlruntime.SubagentHistoryPage, error) {
	page, err := session.SubagentHistory(parentID, id, before, limit)
	if err != nil {
		return controlruntime.SubagentHistoryPage{}, err
	}
	out := controlruntime.SubagentHistoryPage{SessionID: parentID, SubagentID: id, Before: page.Before, End: page.End, Total: page.Total, ToolsBefore: page.ToolsBefore, HasMore: page.HasMore, Records: make([]controlruntime.SubagentRecord, 0, len(page.Messages))}
	contextHeader := len(page.Messages) > page.End-page.Before+1
	for i, msg := range page.Messages {
		record := controlruntime.SubagentRecord{Role: msg.Role, RuntimeEvent: msg.Source == types.MessageSourceRuntimeEvent, Content: msg.Content, Reasoning: msg.ReasoningContent, ToolCallID: msg.ToolCallID, IsError: msg.IsError, OutputPath: msg.ToolOutput.Path, OutputIncomplete: msg.ToolOutput.Incomplete}
		if msg.Role == "tool" {
			record.Content = viewmodel.ToolResultBody(msg)
		}
		if contextHeader && i == 0 {
			record.ContextOnly = true
		} else {
			record.Sequence = page.Before + i
			if contextHeader {
				record.Sequence--
			}
		}
		for _, call := range msg.ToolCalls {
			record.ToolCalls = append(record.ToolCalls, controlruntime.SubagentToolCall{ID: call.ID, Name: call.Function.Name, Arguments: call.Function.Arguments})
		}
		out.Records = append(out.Records, record)
	}
	return out, nil
}

func subagentToolOutput(parentID, id string, sequence int, offset int64) (controlruntime.SubagentOutputPage, error) {
	page, err := session.SubagentToolOutput(parentID, id, sequence, offset)
	return controlruntime.SubagentOutputPage(page), err
}

func searchSubagentOutputs(ctx context.Context, parent, id, query string, after, limit int) (controlruntime.TaskSearchPage, error) {
	page, err := session.SearchSubagentOutputs(ctx, parent, id, query, after, limit)
	if err != nil {
		return controlruntime.TaskSearchPage{}, err
	}
	out := controlruntime.TaskSearchPage{Next: page.Next, HasMore: page.HasMore, Total: page.Total, Hits: make([]controlruntime.TaskSearchHit, 0, len(page.Hits))}
	for _, hit := range page.Hits {
		out.Hits = append(out.Hits, controlruntime.TaskSearchHit{Sequence: hit.Sequence, Preview: hit.Preview})
	}
	return out, nil
}

func subagentUsage(parent, id string) (controlruntime.BackgroundUsage, error) {
	usage, err := session.SubagentUsage(parent, id)
	return controlruntime.BackgroundUsage(usage), err
}

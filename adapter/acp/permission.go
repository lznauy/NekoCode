package acp

import (
	"context"
	"strings"

	controlruntime "nekocode/runtime"
)

func (s *server) handlePermission(ctx context.Context, sessionID string, view controlruntime.ApprovalView) {
	var options []map[string]any
	offered := map[string]controlruntime.ApprovalDecision{}
	for _, option := range view.Approval.DecisionOptions() {
		id := "reject_once"
		if option.Allowed {
			id = "allow_once"
			if option.Remember {
				id = "allow_always"
			}
		}
		options = append(options, map[string]any{"optionId": id, "kind": id, "name": option.Label})
		offered[id] = controlruntime.ApprovalDecision{Allowed: option.Allowed, Remember: option.Remember}
	}
	toolCall := map[string]any{"toolCallId": view.CallID, "title": view.ToolName, "status": "pending", "rawInput": view.Args}
	if view.Approval != nil && view.Approval.WorkspaceTarget != "" {
		toolCall["_meta"] = map[string]any{"nekocode/workspace_target": view.Approval.WorkspaceTarget}
	}
	if summary := approvalSummary(view); summary != "" {
		toolCall["content"] = []any{map[string]any{
			"type": "content", "content": map[string]any{"type": "text", "text": summary},
		}}
	}
	var response permissionResponse
	err := s.conn.request(ctx, "session/request_permission", map[string]any{
		"sessionId": sessionID, "options": options, "toolCall": toolCall,
	}, &response)
	if ctx.Err() == nil {
		_ = s.backend.DecideApproval(ctx, view.ID, permissionDecision(response, err == nil, offered))
	}
}

func permissionDecision(response permissionResponse, valid bool, offered map[string]controlruntime.ApprovalDecision) controlruntime.ApprovalDecision {
	if valid && response.Outcome.Outcome == "selected" {
		if decision, ok := offered[response.Outcome.OptionID]; ok {
			return decision
		}
	}
	return controlruntime.ApprovalDecision{Cancelled: true}
}

func approvalSummary(view controlruntime.ApprovalView) string {
	if view.Approval == nil {
		return ""
	}
	details := make([]string, 0, 10)
	appendValue := func(label, value string) {
		if value != "" {
			details = append(details, label+": "+value)
		}
	}
	appendValue("Risk", view.Approval.Risk)
	appendValue("Reason", view.Approval.Reason)
	appendValue("Capabilities", strings.Join(view.Approval.Capabilities, ", "))
	appendValue("Operations", strings.Join(view.Approval.Structures, ", "))
	appendValue("Write paths", strings.Join(view.Approval.WritePaths, ", "))
	workspaceLabel := "Workspace"
	switch view.Approval.WorkspaceTarget {
	case "file":
		workspaceLabel = "Only this file"
	case "directory":
		workspaceLabel = "Directory and descendants"
	}
	appendValue(workspaceLabel, view.Approval.Workspace)
	appendValue("Sandbox", view.Approval.Sandbox)
	if view.Approval.OutboundDomains != nil {
		domains := strings.Join(view.Approval.OutboundDomains, ", ")
		if domains == "" {
			domains = "none (all outbound network access denied)"
		}
		appendValue("Outbound domains", domains)
	}
	appendValue("Persistence scope", string(view.Approval.Scope))
	if view.Approval.Combined {
		details = append(details, "This approval combines the operation and its required capabilities.")
	}
	return strings.Join(details, "\n")
}

package executor

import (
	"errors"
	"net/url"
	"strings"

	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/permission"
)

var errApprovalUnavailable = errors.New("no approval available in this runtime")

// promptConfirm builds and issues a confirm request for a tool call that the
// permission engine decided needs a prompt.
//
// Predicted capabilities are merged into this request so one decision covers
// the command and the exact capability scope shown to the user.
func (e *Executor) promptConfirm(tc core.ToolCallItem, confirmFn protocol.ConfirmFunc, predictedReq *core.PermissionRequest, dec permissionDecision) commandApprovalReply {
	var policy permissionSnapshot
	if dec.policy != nil {
		policy = *dec.policy
	} else {
		policy = e.permissionSnapshot()
	}
	if !policy.current(e) {
		return commandApprovalReply{err: errApprovalContextChanged}
	}
	toolName := dec.promptTool
	if toolName == "" {
		toolName = tc.Name
	}
	args := dec.promptArgs
	if args == nil {
		args = tc.Args
	}
	approval := dec.approval.Clone()
	if predictedReq != nil {
		predicted := approvalContextFromPermission(*predictedReq)
		if approval == nil {
			approval = predicted
		} else {
			if approval.Reason == "" {
				approval.Reason = predicted.Reason
			}
			approval.Capabilities = predicted.Capabilities
			if approval.Scope != protocol.ApprovalScopeOnce {
				approval.Scope = predicted.Scope
			}
			approval.Workspace = predicted.Workspace
			approval.Sandbox = predicted.Sandbox
			approval.WritePaths = predicted.WritePaths
			approval.OutboundDomains = predicted.OutboundDomains
			approval.DeniedDomains = predicted.DeniedDomains
		}
		approval.Combined = true
	}
	if approval == nil {
		approval = &protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}
	}
	canRemember := approval.CanRemember()
	var rememberRules []permission.Rule
	if canRemember {
		ws, home, engine := policy.workspace, policy.home, policy.engine
		approval.RememberWorkspace = ws
		if engine != nil && toolName == "shell" {
			command, _ := args["command"].(string)
			approval.ApprovedRules = nil
			for _, rule := range engine.ApprovedShellRules(toolName, command) {
				approval.ApprovedRules = append(approval.ApprovedRules, protocol.ApprovalRememberRule{Tool: rule.Tool, Specifier: rule.Specifier, Literal: rule.Literal})
			}
		}
		if strings.HasPrefix(toolName, "mcp__") {
			if dec.mcpBinding != "" {
				rememberRules = []permission.Rule{{Tool: toolName, Specifier: "=" + toolName, MCPBinding: dec.mcpBinding, Effect: permission.EffectAllow}}
			}
		} else {
			rememberRules = pendingRulesToRemember(engine, toolName, args, ws, home)
		}
		approval.RememberRules = nil
		for _, rule := range rememberRules {
			approval.RememberRules = append(approval.RememberRules, protocol.ApprovalRememberRule{Tool: rule.Tool, Specifier: rule.Specifier, Literal: rule.Literal, Lifetime: string(rule.Lifetime)})
		}
	}
	if len(rememberRules) == 0 && len(approval.Capabilities) == 0 {
		approval.Scope = protocol.ApprovalScopeOnce
		canRemember = false
	}
	req := protocol.NewApprovalRequest(toolName, protocol.ApprovalArgs(args), protocol.ConfirmKindPermission, approval)
	req.CallID = tc.ID
	reply := confirmFn(req)
	if !canRemember {
		reply.Remember = false
	}
	if reply.Allowed && !policy.current(e) {
		return commandApprovalReply{err: errApprovalContextChanged}
	}
	return commandApprovalReply{ConfirmReply: reply, policy: policy, rules: rememberRules}
}

func pendingRulesToRemember(engine *permission.Engine, toolName string, args map[string]any, ws, home string) []permission.Rule {
	if engine != nil && toolName == "shell" {
		if command, _ := args["command"].(string); command != "" {
			return engine.PendingShellRules(toolName, command)
		}
	}
	return rulesToRemember(toolName, args, ws, home)
}

func rulesToRemember(toolName string, args map[string]any, ws, home string) []permission.Rule {
	var spec string
	switch {
	case isWebFetchTool(toolName):
		if u, _ := args["url"].(string); u != "" {
			spec = "domain:" + urlHostForRemember(u)
		}
	default:
		switch toolName {
		case "read", "write", "edit", "list", "tree", "grep", "glob":
			if p, _ := args["path"].(string); p != "" {
				spec = pathRememberSpec(p, ws, home)
			}
		}
	}
	if spec == "" {
		return nil
	}
	return []permission.Rule{{Tool: toolName, Specifier: spec, Effect: permission.EffectAllow}}
}

// isWebFetchTool reports whether the tool is a URL-fetching builtin covered
// by the auto-mode web gate.
func isWebFetchTool(name string) bool {
	switch name {
	case "web_fetch", "web_extract":
		return true
	}
	return false
}

// urlHostForRemember extracts the hostname for a remembered domain rule.
func urlHostForRemember(raw string) string {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		if i := strings.IndexByte(raw, '/'); i > 0 {
			return raw[:i]
		}
		return raw
	}
	if u, err := url.Parse(raw); err == nil {
		return u.Hostname()
	}
	return raw
}

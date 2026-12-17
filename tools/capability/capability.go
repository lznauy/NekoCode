// Package capability implements the constant-schema proxy tool through which
// the model reaches MCP server tools. The provider-visible schema never
// changes when servers come and go — that keeps the prompt prefix
// byte-stable for the provider's prefix cache, which per-tool registration
// would break on every MCP add/remove.
package capability

import (
	"context"
	"fmt"
	"strings"

	"nekocode/extension/mcp"

	tools "nekocode/tools"
	"nekocode/tools/core"
)

// ToolName is the single, constant tool name through which the model
// reaches every MCP server tool.
const ToolName = "capability"

// Runtime is the MCP invocation contract; a captured snapshot implements the
// same contract without following later server replacement.
type Runtime interface {
	ListCapabilities() string
	InspectTool(string, string) (string, error)
	CallServerTool(context.Context, string, string, map[string]any) (string, error)
}

type tool struct{ mcp Runtime }

// New creates the capability proxy tool bound to the MCP runtime it adapts.
func New(manager Runtime) core.Tool {
	return &tool{mcp: manager}
}

// Only a role-bound, filtered snapshot offers its capability proxy inside compose.
type roleTool struct{ *tool }

func NewRole(snapshot *mcp.ToolSnapshot) core.Tool { return &roleTool{&tool{snapshot}} }
func (*roleTool) ComposePositional() []string      { return nil }
func (*tool) CheckCompose(args map[string]any) error {
	if args["action"] == "list" || args["action"] == "inspect" {
		return nil
	}
	return fmt.Errorf("compose requires a bound read-only MCP method")
}
func (c *methodCall) CheckCompose(args map[string]any) error {
	if c.digest != "" && c.snapshot.ReadOnlyMethod() {
		return nil
	}
	return fmt.Errorf("MCP method is not declared read-only for compose")
}

type methodCall struct {
	*tool
	snapshot *mcp.ToolSnapshot
	digest   string
}

// BindCall pins the implementation before permission evaluation. A configuration
// reload during the prompt must never redirect an already approved call.
func (t *tool) BindCall(args map[string]any) (core.Tool, string) {
	source, ok := t.mcp.(interface {
		CaptureMethod(string, string) *mcp.ToolSnapshot
	})
	if !ok || args["action"] != "call" {
		return t, ""
	}
	server, _ := args["server"].(string)
	method, _ := args["tool"].(string)
	snapshot := source.CaptureMethod(server, method)
	bound := &methodCall{tool: &tool{snapshot}, snapshot: snapshot}
	if len(snapshot.Identities()) > 0 {
		bound.digest = snapshot.ApprovalDigest()
	}
	return bound, bound.digest
}

func (c *methodCall) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	if c.digest != "" && c.snapshot.ApprovalDigest() != c.digest {
		return core.ToolOutput{}, fmt.Errorf("MCP binding changed since approval; review the current service")
	}
	return c.tool.Execute(ctx, args)
}

// ResolveTarget translates one delegated call to the concrete MCP tool name
// used by permission rules, audit records, and confirmation UI.
func ResolveTarget(args map[string]any) (tools.CallTarget, bool) {
	return resolveTarget(args, TargetName)
}

// ResolveRoleTarget is installed only on the role's filtered MCP snapshot.
func ResolveRoleTarget(args map[string]any) (tools.CallTarget, bool) {
	return resolveTarget(args, core.MCPRoleTargetName)
}

func resolveTarget(args map[string]any, name func(string, string) string) (tools.CallTarget, bool) {
	if action, _ := args["action"].(string); action != "call" {
		return tools.CallTarget{}, false
	}
	if _, supplied := args["query"]; supplied {
		return tools.CallTarget{}, false
	}
	server, _ := args["server"].(string)
	toolName, _ := args["tool"].(string)
	if server == "" || toolName == "" {
		return tools.CallTarget{}, false
	}
	callArgs, err := callArguments(args)
	if err != nil {
		return tools.CallTarget{}, false
	}
	return tools.CallTarget{Name: name(server, toolName), Args: callArgs}, true
}

func (t *tool) Name() string { return ToolName }

func (t *tool) Description() string {
	return "Access MCP (Model Context Protocol) server tools through one stable entry point. " +
		"When a task might involve external services, databases, internal systems, or any capability " +
		"beyond the built-in tools, start with action=list to discover what is available — do not " +
		"assume an integration is missing before listing. " +
		"A focused list query can return one tool and its input schema. action=inspect shows one tool's full description and parameter schema; action=call invokes a tool with args."
}

func (t *tool) Parameters() []core.Parameter {
	return []core.Parameter{
		{Name: "action", Type: "string", Required: true, Enum: []string{"list", "inspect", "call"},
			Description: "list: optional keyword query, omit for all servers and tools; inspect: show one tool's schema; call: invoke a tool."},
		{Name: "server", Type: "string", Required: false,
			Description: "Server name from the list output; required for inspect and call."},
		{Name: "tool", Type: "string", Required: false,
			Description: "Tool name from the list output; required for inspect and call."},
		{Name: "args", Type: "object", Required: false,
			Description: "Arguments for the tool being called (see inspect for its schema)."},
		{Name: "query", Type: "string", Description: "For list only: a method name, full MCP target name, or keywords from the method, server, description or top-level parameter names."},
	}
}

func (t *tool) ExecutionMode(args map[string]any) core.ExecutionMode {
	return core.ModeSequential
}

func (t *tool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	action, _ := args["action"].(string)
	server, _ := args["server"].(string)
	toolName, _ := args["tool"].(string)
	if _, supplied := args["query"]; supplied && action != "list" {
		return core.ToolOutput{}, fmt.Errorf("query is only valid with action=list")
	}
	switch action {
	case "list":
		for _, key := range []string{"server", "tool", "args"} {
			if _, supplied := args[key]; supplied {
				return core.ToolOutput{}, fmt.Errorf("omit %s to list all capabilities, or use inspect with server and tool", key)
			}
		}
		if raw, supplied := args["query"]; supplied {
			query, ok := raw.(string)
			if !ok || strings.TrimSpace(query) == "" || len(query) > 256 {
				return core.ToolOutput{}, fmt.Errorf("query must be a nonempty string of at most 256 bytes")
			}
			search, ok := t.mcp.(interface{ SearchCapabilities(string) string })
			if !ok {
				return core.ToolOutput{}, fmt.Errorf("this runtime supports only unfiltered listing; omit query")
			}
			return core.ToolOutput{Text: search.SearchCapabilities(query)}, nil
		}
		return core.ToolOutput{Text: t.mcp.ListCapabilities()}, nil
	case "inspect":
		if _, supplied := args["args"]; supplied {
			return core.ToolOutput{}, fmt.Errorf("inspect takes server and tool; omit args to view the schema. Supply args only with call")
		}
		if server == "" || toolName == "" {
			return core.ToolOutput{}, fmt.Errorf("inspect requires server and tool")
		}
		toolText, toolErr := t.mcp.InspectTool(server, toolName)
		return core.ToolOutput{Text: toolText}, toolErr
	case "call":
		if server == "" || toolName == "" {
			return core.ToolOutput{}, fmt.Errorf("call requires server and tool")
		}
		callArgs, err := callArguments(args)
		if err != nil {
			return core.ToolOutput{}, err
		}
		toolText, toolErr := t.mcp.CallServerTool(ctx, server, toolName, callArgs)
		return core.ToolOutput{Text: toolText}, toolErr
	}
	return core.ToolOutput{}, fmt.Errorf("unknown action %q: must be list, inspect, or call", action)
}

func callArguments(args map[string]any) (map[string]any, error) {
	raw, supplied := args["args"]
	if !supplied {
		return map[string]any{}, nil
	}
	value, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("args must be a JSON object, not a JSON-encoded string or array; use inspect for the tool schema. No tool was called")
	}
	// Native callers may use a typed nil map for omitted arguments. A JSON
	// null arrives as an untyped nil above and remains invalid.
	if value == nil {
		return map[string]any{}, nil
	}
	return value, nil
}

// TargetName is the canonical authorization identity, including escaping.
func TargetName(server, tool string) string {
	return core.MCPTargetName(server, tool)
}

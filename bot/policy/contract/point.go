package contract

import "slices"

// PointSpec defines a canonical event and the capabilities shared by adapters.
type PointSpec struct {
	Point              Point
	Name               string
	Description        string
	EnglishDescription string
	CanReject          bool
	CanStop            bool
	DefaultGuard       bool
	ToolMatcher        bool
	SessionScoped      bool
	Once               bool
}

// Declaration order is also plugin registration order. Keep it stable.
var pointSpecs = []PointSpec{
	{Point: SessionStart, Name: "SessionStart", Description: "当前会话首次运行", EnglishDescription: "First run in the session", SessionScoped: true, Once: true},
	{Point: SessionEnd, Name: "SessionEnd", Description: "活动会话结束", EnglishDescription: "Active session ends", SessionScoped: true},
	{Point: RunStart, Name: "RunStart", Description: "一次运行开始", EnglishDescription: "Run starts"},
	{Point: RunEnd, Name: "RunEnd", Description: "一次运行结束", EnglishDescription: "Run ends"},
	{Point: UserSubmit, Name: "UserPromptSubmit", Description: "用户输入进入本轮运行", EnglishDescription: "User input enters the run", CanReject: true, CanStop: true},
	{Point: PreModel, Name: "PreModel", Description: "向模型发送请求前", EnglishDescription: "Before sending a model request", CanReject: true, CanStop: true},
	{Point: PreToolUse, Name: "PreToolUse", Description: "单个工具执行前", EnglishDescription: "Before a tool runs", CanReject: true, CanStop: true, DefaultGuard: true, ToolMatcher: true},
	{Point: PostToolUse, Name: "PostToolUse", Description: "单个工具执行后，含失败过滤事件 PostToolUseFailure", EnglishDescription: "After a tool runs, including PostToolUseFailure", CanStop: true, ToolMatcher: true},
	{Point: PostToolBatch, Name: "PostToolBatch", Description: "一批工具调用处理完毕", EnglishDescription: "After a batch of tool calls", CanStop: true},
	{Point: PermissionRequest, Name: "PermissionRequest", Description: "向用户请求审批前", EnglishDescription: "Before requesting user approval", ToolMatcher: true},
	{Point: PermissionDenied, Name: "PermissionDenied", Description: "用户或规则明确拒绝权限", EnglishDescription: "User or rule denies permission", ToolMatcher: true},
	{Point: Stop, Name: "Stop", Description: "主 Agent 准备给出最终答复", EnglishDescription: "Main agent prepares its final response", CanReject: true, CanStop: true, DefaultGuard: true},
	{Point: PreCompact, Name: "PreCompact", Description: "开始压缩上下文", EnglishDescription: "Context compaction starts"},
	{Point: PostCompact, Name: "PostCompact", Description: "上下文压缩成功或失败", EnglishDescription: "Context compaction finishes or fails"},
	{Point: SubagentStart, Name: "SubagentStart", Description: "子 Agent 开始执行", EnglishDescription: "Subagent starts"},
	{Point: SubagentStop, Name: "SubagentStop", Description: "子 Agent 执行结束", EnglishDescription: "Subagent stops"},
	{Point: FileChanged, Name: "FileChanged", Description: "write 或 edit 创建文件或改动内容后", EnglishDescription: "After write or edit changes a file", ToolMatcher: true},
}

// Points returns a detached list of canonical events, excluding filtered aliases.
func Points() []PointSpec { return slices.Clone(pointSpecs) }

func (p Point) Spec() (PointSpec, bool) {
	for _, spec := range pointSpecs {
		if spec.Point == p {
			return spec, true
		}
	}
	return PointSpec{}, false
}

func KnownPoint(p Point) bool { _, ok := p.Spec(); return ok }

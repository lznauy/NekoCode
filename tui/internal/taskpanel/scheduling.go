package taskpanel

import "nekocode/internal/i18n"

func QueueReason(language i18n.Language, reason string) string {
	switch reason {
	case "waiting_dependencies":
		return language.Text("等待前置任务", "Waiting for dependencies")
	case "foreground_writer":
		return language.Text("等待主任务释放工作区", "Waiting for the foreground task to release the workspace")
	case "workspace_busy":
		return language.Text("等待同工作区任务", "Waiting for another workspace task")
	case "concurrency_limit":
		return language.Text("并发名额已满", "Concurrency limit reached")
	case "dispatch_pending":
		return language.Text("等待调度", "Waiting to start")
	}
	if reason != "" {
		return "等待调度（" + reason + "）"
	}
	return ""
}

func SchedulingNote(language i18n.Language, note string) string {
	switch note {
	case "uncommitted_changes":
		return language.Text("当前目录有未提交改动，使用共享工作区", "Using the shared workspace because it contains uncommitted changes")
	case "repository_unavailable":
		return language.Text("无法确认 Git 提交与工作区状态，使用共享工作区", "Using the shared workspace because the Git state is unavailable")
	case "working_directory_untracked":
		return language.Text("当前工作目录不在 Git 提交中，使用共享工作区", "Using the shared workspace because the directory is untracked")
	case "submodules":
		return language.Text("项目包含 Git 子模块，使用共享工作区", "Using the shared workspace because the project contains Git submodules")
	case "index_flags":
		return language.Text("Git 索引设置可能隐藏本地改动，使用共享工作区", "Using the shared workspace because index flags may hide changes")
	case "index_conflict":
		return language.Text("Git 索引存在未解决冲突，使用共享工作区", "Using the shared workspace because the Git index contains conflicts")
	case "workspace_snapshot":
		return language.Text("独立快照包含已暂存、未暂存及未忽略的新文件", "Snapshot includes staged, unstaged and new non-ignored files")
	case "explicit_shared":
		return language.Text("派发时明确选择了共享工作区", "Shared workspace selected at dispatch")
	case "mcp_requires_shared":
		return language.Text("所需 MCP 工具使用共享工作区", "The required MCP tools use the shared workspace")
	}
	if note != "" {
		return language.Text("工作区说明：", "Workspace note: ") + note
	}
	return ""
}

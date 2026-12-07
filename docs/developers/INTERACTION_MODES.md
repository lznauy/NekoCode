# 工作模式的执行边界

[English](INTERACTION_MODES.en.md)

`mode.Definition` 包含提示词和每轮固定的 `Snapshot`。Runtime 在受理时捕获 ID、Version、Role、Strategy 和 ToolPolicy，按内置完整定义校验，拒绝未知或被修改的快照。每轮的动态 `runtime_policy_state` 与基础 system prompt 分开。选择器、持久选择及一次性 `/plan` 的用法见[用户指南](../users/tasks/INTERACTION_MODES.md)。

| ID | Role | Strategy | ToolPolicy |
| --- | --- | --- | --- |
| `standard` | `general` | `direct` | `all` |
| `plan` | `planner` | `direct` | `read_only` |
| `super-agent` | `coordinator` | `delegated` | `coordination` |

工具注册表将实现、schema 与元数据作为一个 Entry 替换。模式检查发生在工具 Hook、预览和实际派发前。Plan 读取 `PlanAllowed`，Super Agent 只向协调者提供编排工具。工作区、沙箱和权限随后独立检查。新增模式需更新注册表、提示词、策略、宿主绑定和恢复验证；测试直接执行、预览、取消和清理路径。[模式定义](../../mode)

## 后台提交、依赖与结果

`task_submit` 固定使用 executor。在提交时捕获工具、工作区和 MCP 连接。`required_tools` 声明所需能力，`read_tools_only` 排除 shell、写入和 MCP。worktree 执行不绑定 MCP。恢复重用原绑定和能力上限，不能在降低审批权限后重放高权限私有历史。后台任务不再创建子任务。

`inputs` 显式分享固定版本的 `result_ref`。`after` 仅接受当前父会话已受理、不同且非自身的任务 ID，与 inputs 合计至多 8 个。等待依赖不占执行槽位。所有上游成功后下游获得终态结果；失败、partial 或取消使下游 blocked。恢复任务不能新增依赖。

通知按 `group_id` 归属需求，附 `group_tasks`、`pending_tasks`，报告正文总预算 64 KiB。`result_complete=false` 时用 `read_result` 调用 `task_result`，跟随 `next_call` 直到 `has_more=false`。验证检查保留入口、范围、方法、状态和限制；`workspace_base` 固定工作副本基线，`source_head` 标识原提交。[交接状态和持久化](AGENT_HARNESS.md)

## 调度与恢复

`delivery=pending` 等待协调者空闲，`claimed` 标记验收中。重试失败通知只重排验收。`background.json` 保存回执和用量；按 attempt 的差值累计背景消耗，保留已删除任务的消耗。记录原父会话，前台切换不改变归属。资源租约在受理失败、取消、阻塞和正常完成时各归还一次。重启保留中断及待处理状态，不能重放写入。[用户操作](../users/tasks/TASK_GUIDE.md)

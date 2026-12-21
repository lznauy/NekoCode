# 工作模式的执行边界

[English](INTERACTION_MODES.en.md)

`mode.Definition` 包含提示词和每轮固定的 `Snapshot`。Runtime 在受理时捕获 ID、Version、Role、Strategy 和 ToolPolicy，按内置完整定义校验，拒绝未知或被修改的快照。每轮的动态 `runtime_policy_state` 与基础 system prompt 分开。选择器、持久选择及一次性 `/plan` 的用法见[用户指南](../users/tasks/INTERACTION_MODES.md)。

| ID | Role | Strategy | ToolPolicy |
| --- | --- | --- | --- |
| `standard` | `general` | `direct` | `all` |
| `plan` | `planner` | `direct` | `read_only` |
| `super-agent` | `coordinator` | `delegated` | `coordination` |

工具注册表将实现、schema 与元数据作为一个 Entry 替换。模式检查发生在工具 Hook、预览和实际派发前。Plan 读取 `PlanAllowed`，Super Agent 通过 `CoordinatorAllowed` 提供编排工具、工作树工具和内置 `read`、`edit`、`write`。协调者可以批量读取当前工作区的已知文件。少量读取是提示策略，没有固定文件数上限。替换工具不会继承注册权限，角色限制仍然生效。协调者可以直接整合改动和修复冲突。协调者通过 `CoordinatorTool` 使用受限的 `shell` 实现和参数。命令在 Linux 原生沙箱中离线运行，工作区只读，默认提供临时目录和构建缓存，前台等待超时默认为 120 秒。协调者的验证 Shell 默认启用 `set -e`，并显示命令的退出状态。对预期非零的返回码应在脚本中显式处理。沙箱不可用时拒绝执行。实现、检索、独立验证及需要写工作区或联网的命令交给后台任务。写入共享工作区时选用 `isolation=shared` 和 `tool_scope=general`。恢复只读任务仍保留原权限。工作区、沙箱和权限随后独立检查。新增模式需更新注册表、提示词、策略、宿主绑定和恢复验证；测试直接执行、预览、取消和清理路径。[模式定义](../../agent/mode)

## 后台提交、依赖与结果

`task_submit` 固定使用 executor。在提交时捕获工具、工作区和 MCP 连接。可选的 `required_tools` 在派发前检查所需能力，省略时沿用现有权限和能力上限，`read_tools_only` 排除 shell、写入和 MCP。worktree 执行不绑定 MCP。恢复重用原绑定和能力上限，不能在降低审批权限后重放高权限私有历史。后台任务不再创建子任务。

只读 Git 调查使用 `tool_scope=inspect`，默认直接读取当前目录，保留本地文件读取和离线 Shell。Linux 原生沙箱在启动命令前将所有挂载递归设为只读，包括工作区、`.git` 和 `/tmp`。不提供持久临时目录、编辑工具、网页、语言服务或 MCP。内核不支持所需隔离时命令失败，不切换到主机。续接和派生任务继承限制。运行时仍会保存会话、执行记录和工具输出；显式选择快照时仍会创建 Git 元数据。仅读文件可选 `read_tools_only`。只读执行者可在单次 shell 调用中指定 `verify=true`，沙箱在只读冻结后为该命令单独挂载临时文件系统。用 `$TMPDIR` 存放验证文件，Go 临时目录、Go 构建缓存和 XDG 缓存均指向该区域。请在同一条命令中创建样例并执行验证，进程退出时自动清理。异步命令可以用 process 等待。需要写入项目目录的测试仍用 `general`。

`inputs` 显式分享固定版本的 `result_ref`。`after` 仅接受当前父会话已受理、不同且非自身的任务 ID，与 inputs 合计至多 8 个。等待依赖不占执行槽位。所有上游成功后下游获得终态结果；失败、partial 或取消使下游 blocked。恢复任务不能新增依赖。

通知按 `plan_id` 归属需求。`results` 包含本批交付，`group_tasks` 只列同组其他可见任务。两者共同构成任务清单。`pending_tasks` 和 `pending_reviews` 仍按整组统计。报告正文总预算为 64 KiB。完整报告包含 `review_complete` 或 `result_complete`。只有预览带 `read_result`，需要补读时将它作为参数调用 `task_result`，跟随 `next_call` 直到 `has_more=false`。验证检查保留入口、范围、方法、状态和限制；`workspace_base` 固定工作副本基线，`source_head` 标识原提交。[交接状态和持久化](AGENT_HARNESS.md)

## 调度与恢复

`delivery=pending` 等待协调者空闲，`claimed` 标记验收中。重试失败通知只重排验收。`background.json` 保存回执和用量；按 attempt 的差值累计背景消耗，保留已删除任务的消耗。记录原父会话，前台切换不改变归属。资源租约在受理失败、取消、阻塞和正常完成时各归还一次。重启保留中断及待处理状态，不能重放写入。[用户操作](../users/tasks/TASK_GUIDE.md)

# 子任务执行与交接

[English](AGENT_HARNESS.en.md)

## 1. 派发与步数预算

- **同步 `task`**：仅接受前台参数，拒绝 `tool_scope`、`inputs`、`after`、`fork_from`、`review_policy` 及旧参数 `read_only`。2–5 个独立子任务优先并发调用 `task`；5 个以上同质项再使用 `task_batch`。
- **后台 `task_submit`**：按独立工作提交；用 `resume_id` 续接时沿用原任务 ID、上下文、工作区与能力上限，省略标题时沿用原标题。同一工作线的后台任务按 `plan_id` 归组并公平共享并发槽。
- **进度检查与步数上限**：
  - 省略 `max_steps` 时，执行者每 12 个普通轮次核查新进展；无新进展且无运行中进程时进入 `progress_checkpoint` 交接。
  - 无调用/Token 预算时后台默认最多 60 步，有预算时最多 150 步；共享调用预算按剩余普通调用数进一步收敛（最低 12 步），且始终不借用协调者或交接预留额度。
  - 达到共享阈值后，若同预算下仍有其他未结束任务，执行者进入交接；单独执行且仍有进展时可继续至硬上限。
- **工具参数与重试**：所有工具调用参数必须为无重复键、嵌套不超过 64 层的 JSON 对象，否则整批在执行前被拒。连续两轮只返回纯文本时切入交付阶段；单轮交接中的漏交、字段校验失败与报告 JSON 错误共用最多 2 次重试。

## 2. 交接工具 `nekocode_submit_result`

| `outcome` | 含义与调度语义 |
| --- | --- |
| `complete` | 范围内已完成，`unfinished` 必须为空，可参与合批验收。 |
| `continue` | 列出可执行 `unfinished`；省略 `next_action` 仍按 partial 合批，由协调者决定是否续跑。 |
| `blocked` / `decision` | 必须同时给出 `unfinished` 与 `next_action`，按 partial 及时唤醒协调者。 |

- **按模式开放字段**：
  - 后台只读：`outcome`、`summary`、`unfinished`、`next_action`
  - 后台可写：额外开放 `files`、`verification_checks`
  - 前台同步：额外开放 `evidence`、`evidence_ids`（最多 16 个，宿主核对与 task/attempt 绑定）
- **文本与校验规则**：
  - 所有任务必须提供 `outcome` 与非空正文；后台任务可在同轮附带正文并省略 `summary`。
  - `verification_checks` 每项必填 `name`、`status`、`evidence`（未执行填 `not_run`），合并上限 32 项 / 32 KiB。
  - 局部纠错使用报错路径原样作 JSON 键（如 `{"verification_checks[1].status":"blocked"}`），禁止改写已通过校验的证据；包含未声明字段时整次提交被拒。
  - 共享工作区子任务结束后，运行时会根据执行器 `FileChanged` 证据自动追加 `[Workspace files modified: ...]` 供主代理核验。

## 3. 结果持久化与读取

- **不可变记录**：Runtime 在启动执行器前落盘 attempt 身份，每轮完整结果写入 `background-results/`（单份限 8 MiB），`background.json` 仅存引用与有界预览。重启只重建已提交结算，不重放未提交执行。
- **模型侧读取**：
  - 完整交接的 `results[].result_ref` 可直接传给下游 `inputs`。
  - 需要回查完整报告或翻页时，使用 `task_result` / `task_list` / `evidence` / `context_refs` 并原样传入 `next_call` 直到 `has_more=false`。
  - 模型侧统一使用 `plan_id`（`task_list` 仍兼容旧参数 `group_id`，冲突时拒绝）；HTTP/Headless 传输层使用 `group_id`。
  - `task_list(attention_only=true)` 与 `GET /tasks?attention_only=true` 在分页前筛选异常项，优先展示审批/提问与投递失败；连续 2 轮以上报告相同未通过检查项时展示 `same_issues_attempts` 提醒协调者核对新证据。
  - `group_review` 汇总 `active`、`incomplete`、`pending_delivery`、`failed_delivery`、`without_checks`、`files` 与 `isolated_file_tasks`；文件名与检查均来自执行者自报，隔离改动需经工作树审查确认。[协调与分页读取](INTERACTION_MODES.md)

## 4. Go 宿主接入约定

- **单次运行配置**：通过 `Agent.RunWithOptions` 传入 `RunOptions`（包含 `Delivery`、`Output`、`Interaction`、`ReviewGoal`、`OnGoalRetry`、`Preservation`）。回调仅作用于本次运行，子任务不会从 `context` 继承。
- **模式绑定**：直接操作执行器时调用 `restore, err := executor.BindInteractionMode(snapshot)` 并在校验成功后立即 `defer restore()`。
- **子任务权限继承**：提交子任务时设置 `cfg.ConfigurePermissions = parent.ChildPermissions()`，保证策略与判定回调沿用提交时状态，同时权限模式跟随原会话实时生效。

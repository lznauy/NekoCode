# 子任务执行与交接

[English](AGENT_HARNESS.en.md)

`task_submit` 接受独立工作。`resume_id` 沿用原任务、上下文、工作区和能力上限。`max_steps` 约束单次 attempt 的普通模型轮次，后台默认 12，同步任务沿用 profile；到完整工具批次边界才交接。由委托或技能定义任务质量标准。

| `outcome` | 交接含义与调度 |
| --- | --- |
| `complete` | 范围内已完成，`unfinished` 必须为空，可合批验收。 |
| `continue` | 保存剩余步骤及 `next_action`，按 partial 合批，由协调者决定是否恢复。 |
| `blocked`、`decision` | 记录缺少的前提或待决问题，按 partial 及时唤醒协调者。 |

宿主错误、取消优先。partial 无法满足 `after` 成功依赖。新任务默认批量验收，可显式设 immediate；恢复省略 `review_policy` 时沿用已保存策略。旧执行器未提供 outcome 时保留原行为。

## 结果与恢复

交接包含摘要、证据、文件、已做检查、风险和 `unfinished`。环境限制及未验证假设记入 `verification_gaps`。父宿主核对 `evidence_ids`（最多 16 个）与 task/attempt 的绑定；匹配只证明记录来源。

Runtime 启动执行器前保存 attempt 身份。`BackgroundWork.Run` 一次返回 `BackgroundResult` 和 `Review`。每轮不可变记录位于 `background-results/`，每份限 8 MiB；`background.json` 只存引用和有界预览。写入失败或超限按 failed 结算。记录已提交但通知保存失败时只重试投递。

重启核对同一身份的正式记录，重建已提交的结算，未提交的保持 interrupted，不重放执行。取消信号不等存储锁；以进入结算时的归属为界。测试覆盖准入失败、落盘与通知之间退出、旧格式、损坏记录及 partial 对依赖的影响。[协调与分页读取](INTERACTION_MODES.md)

# 按运行和子任务设置预算

[English](RUN_BUDGET.en.md)

拟给主 Agent 的一次 run 和子 Agent 的一次 attempt 各自分配常规步数与累计 token。恢复任务创建新 attempt，重新分配额度。连接级调用次数和单次请求上下文窗口继续独立计量。[连接预算](../developers/STREAM_JSON.md)

## 配置和记账

- 注入 `Limits{MaxSteps, MaxTokens}`。主任务默认 150 步，token 为 0 表示不限制。Profile 的 `max_steps` 范围 1–200，省略或为 0 时继承。`max_tokens` 省略时继承，显式 0 表示本 attempt 不限，负数无效。
- 按常规循环轮次计步，重试、压缩与收尾独立记录实际模型用量。每次调用前检查余量，调用后累计 prompt 与 completion token。缺失 usage 时保守估算并标记 estimated；真实值到达时替换估算。父级汇总不重复扣减。
- 最后一次获准调用可能超出上限，报告实际用量及超出值。逐轮提醒通过临时 `ExtraMessages` 注入，不修改稳定 system prompt 或持久历史。压缩不会减少累计消耗。

## 耗尽、实施与验收

步数耗尽时停止普通工具。仍有 token 则允许一次受控收尾：主 Agent 生成无工具总结，子任务只开放 `nekocode_submit_result`。token 耗尽后直接交付已有有效文本或 partial，列出未完成项和原因，不为摘要增加付费调用。区分 `step_limit` 和 `token_limit`，同时触及时保留实际阻止下一次调用的原因和完整快照。

先实现步数、提醒和已有收尾，再接入覆盖普通调用、重试、压缩和收尾的 token 账本，最后公开真实用量、预算来源和终态。测试边界步数、缺失用量、超额、取消、恢复和子任务独立记账；比对主 Agent 与子任务的提醒不会污染缓存或历史。

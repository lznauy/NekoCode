# Headless 协议剩余工作

[English](STREAM_JSON_GAPS.en.md)

`nekocode-headless/2` 的现有行为见[协议参考](../developers/STREAM_JSON.md)。以下项目尚未交付。

| 方向 | 待定契约 |
| --- | --- |
| 后台任务 | 统一 Shell 进程与子任务的 ID、视图、单项取消和轮次结束后的事件排空。 |
| 队列优先级 | 在 FIFO 基础上定义插队、防饥饿及与取消、关闭的交互。 |
| 工具范围 | 对每个连接声明允许或禁止工具，并对子任务和扩展一致执行。 |
| 单次运行预算 | 连接调用数已有上限，按 run/attempt 的步数与累计 token 收尾见[运行预算](RUN_BUDGET.md)。 |

暂缓项包括动态管理 MCP、文档及外部 tool_result 输入、只追加历史、定向子任务投递、长连接 Schema 输出及重试。保留独立版本和跨 provider 合成流；不模拟第三方原始事件或费用，不从宿主注入系统提示或扩展，也不允许审批改写参数或权限。

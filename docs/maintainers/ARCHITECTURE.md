# NekoCode 架构

[English](ARCHITECTURE.en.md)

一次请求从交互端进入 Runtime，经 Runner 调用 Agent。Agent 请求模型、执行工具并接收结果；Runtime 将事件交给各客户端，Bot 保存会话和工作区状态。

```text
TUI / IM / Headless / ACP / HTTP / A2A
                  |
           runtime.Runtime
                  |
        runtime/standard or agentrunner
                  |
       bot/core -> bot/agent
                     |-- contextmgr -> provider/llm
                     |-- policy
                     |-- extension/tool
                     +-- subagent
```

## 阅读源码的入口

| 入口 | 职责 |
| --- | --- |
| [protocol](../../protocol) | 跨层共享的事件、值与执行身份。 |
| [runtime](../../runtime) | 运行准入、取消、会话选择、审批队列、事件、录制和连接器生命周期。`standard` 负责装配完整 Bot，`agentrunner` 适配独立 Agent。 |
| [bot/core](../../bot/core) | 创建模型、上下文和受限工具集，连接配置、会话、扩展、子任务与生命周期。 |
| [bot/agent](../../bot/agent) | 主循环、推理流、工具反馈及最终交付。`internal/kernel` 管循环，`subagent` 接受已解析角色运行独立任务。 |
| [bot/contextmgr](../../bot/contextmgr)、[bot/session](../../bot/session) | 分别管理模型当前可见内容与持久化历史。 |
| [bot/extension](../../bot/extension)、[bot/policy](../../bot/policy/README.md) | 扩展管理器装配角色、技能、MCP 和工具。Policy 管理 Hook、决策与工具执行账本。 |

## 一轮如何执行

1. Runtime 绑定会话、来源、run ID 和模式快照。Runner 将增量、工具步骤、问题及审批交给本轮 RunHost。
2. Agent 消费追加输入，调用 BeforeModel，由 Context 准备请求并检查预算，再通过 provider 读取模型流。普通请求重试耗尽后返回错误。
3. 工具调用经过模式检查、Policy、权限、工作区及沙箱校验。执行器发布工具事件，账本记录结果，下一次模型调用读取反馈。[工作模式](../developers/INTERACTION_MODES.md) · [工具开发](../developers/TOOL_GUIDE.md)
4. BeforeStop 检查候选回答。主循环通常最多 150 步，连续纯文本提示最多 3 次，最终检查最多纠正 2 次。执行、结算和保存中发生的错误都传给调用方。

## 请求上下文与历史

请求按稳定顺序组装系统指令、记忆、压缩摘要、活动消息和运行状态。记忆及摘要编码为 `context_data`。环境、待办、模式变化时追加 `runtime_context` 快照；请求级提示只作用于紧邻响应。Provider 处理模型特定的流和缓存数据，真实用量以服务端回报为准。

压缩替换活动上下文，完整 transcript 继续按序追加。恢复、分叉、回退和异步任务各有不同的状态所有者。修改这些路径前先核对[状态与一致性约定](ARCHITECTURE_BOUNDARIES.md)。应用接入见 [Runtime 指南](../developers/RUNTIME_APP_GUIDE.md)，磁盘格式见[数据目录](../users/support/DATA_DIRECTORY.md)。

# NekoCode 架构

[English](ARCHITECTURE.en.md) · [架构维护基线](ARCHITECTURE_BASELINE.md)

一次请求从交互端进入 Runtime，经 Runner 调用 Agent。Agent 请求模型、执行工具并接收结果；Runtime 将事件交给各客户端，Bot 保存会话和工作区状态。

```text
TUI / IM / Headless / ACP / HTTP / A2A
                  |
           runtime.Runtime
                  |
        runtime/standard or agentrunner
                  |
       internal/app -> agent
                     |-- contextmgr -> provider/llm
                     |-- policy
                     |-- tools
                     +-- subagent
```

## 目录与迁移

| 现目录 | 维护范围 | 原目录 |
| --- | --- | --- |
| [cmd](../../cmd) | nekocode、daemon 和 headless 的启动入口 | cmd/tui 更名为 cmd/nekocode |
| [client/tui](../../client/tui) | 终端交互，任务面板和转录视图在各自的 internal 包 | interaction/tui |
| [adapter](../../adapter) | ACP、Headless、IM、HTTP、A2A 的传输适配 | acp、headless、interaction/connect、runtime/{httpapi,a2aapi} |
| [agent](../../agent) | 循环、子任务、上下文、策略、提示词、模式与预算 | bot/{agent,contextmgr,policy,decision,prompt}、mode、util/modelbudget |
| [tools](../../tools) | 注册表、执行、授权、沙箱与具体工具 | bot/extension/tool 下的 runtime 与 builtin |
| [provider](../../provider) | 模型接口、客户端、目录与推理参数 | bot/{provider,modelcatalog,reasoning} |
| [extension](../../extension) | 角色、技能、MCP 和 A2A 集成 | bot/extension 下的非工具模块 |
| [session](../../session) | 会话存储与检查点 | bot/{session,checkpoint} |
| [internal](../../internal) | 应用装配、配置、工程服务、日志、共享基础库 | bot/core、bot/config 等服务、logger、util |
| [website](../../website) | 网站源码与构建 | official |

旧版 `bot/*` 和顶层 `mode` 包已移除。外部项目请使用 `nekocode/runtime/standard` 创建运行时、加载配置，使用 `nekocode/agent/mode` 访问模式定义。Go 的 `internal` 包仅供仓库内部使用。运行 `go test ./internal/architecture` 检查依赖方向。

## 阅读源码的入口

| 入口 | 职责 |
| --- | --- |
| [protocol](../../protocol) | 跨层共享的事件、值与执行身份。 |
| [runtime](../../runtime) | 运行准入、取消、会话选择、审批队列、事件、录制和连接器生命周期。`standard` 负责装配完整 Bot，`agentrunner` 适配独立 Agent。 |
| [internal/app](../../internal/app) | 创建模型、上下文和受限工具集，连接配置、会话、扩展、子任务与生命周期。 |
| [agent](../../agent) | 主循环、推理流、工具反馈及最终交付。`internal/kernel` 管循环，`subagent` 接受已解析角色运行独立任务。 |
| [agent/contextmgr](../../agent/contextmgr)、[session](../../session) | 分别管理模型当前可见内容与持久化历史。 |
| [extension](../../extension)、[agent/policy](../../agent/policy/README.md) | 扩展管理器装配角色、技能、MCP 和工具。Policy 管理 Hook、决策与工具执行账本。 |

## Agent 文件组织

主 Agent 和子 Agent 的 `loop.go`、`model.go`、`tools.go` 分别负责执行循环、模型调用和工具执行。文件名使用小写单词，多词用下划线连接。目录已表明所属模块时，按职责命名，例如 `contextmgr/history.go`。同一功能有多个文件时，使用共同前缀，例如 `delivery_format.go` 和 `delivery_recovery.go`。

- [子任务入口](../../agent/subagent/engine.go)负责创建运行实例。[提交](../../agent/subagent/submission.go)处理交付纠正，[结果](../../agent/subagent/result.go)构建返回值，[检查点](../../agent/subagent/checkpoint.go)处理持久化和中断恢复。
- [上下文请求](../../agent/contextmgr/request.go)组装模型输入。[用量](../../agent/contextmgr/usage.go)记录令牌和缓存统计，[配置](../../agent/contextmgr/configuration.go)管理模型与提示词设置。
- 包内测试按职责命名为 `<主题>_test.go`。需要真实模型的测试使用 `<主题>_live_test.go` 和 `harness_live` 构建标签。仅通过公开接口验证跨模块行为的测试放在 [integration](../../agent/integration)。

## 修改一条执行路径时从哪里开始

| 问题 | 代码入口 |
| --- | --- |
| 当前轮次能否结束 | [reviewAnswer 和 closeAnswer](../../agent/turn.go) 集中处理候选回答和强制交付。[delivery](../../agent/delivery_format.go) 解析交互格式，[modelbudget](../../agent/budget/delivery.go) 计算交付预留。 |
| 宿主如何配置一次运行 | [RunOptions](../../agent/run_options.go) 在入口合并旧接口的默认值，显式传入的字段优先。 |
| 谁维护待办计划 | [todo](../../protocol/todo) 校验状态转换，[Context Manager](../../agent/contextmgr/todo.go) 提交变更，[Agent](../../agent/todo.go) 按计划限制纠正次数，并在继续工作前核对后台任务状态。 |
| 子任务需要填哪些字段 | [schema.go](../../agent/subagent/internal/handoff/schema.go) 定义本轮字段，[decode.go](../../agent/subagent/internal/handoff/decode.go) 和 [correction.go](../../agent/subagent/internal/handoff/correction.go) 依据同一份定义校验与纠错。[报告文本](../../protocol/handoff_text.go) 负责保存格式和摘要提取。 |
| 当前任务与历史轮次如何区分 | [taskview](../../runtime/internal/taskview) 合并存档、实时事件与调度记录。客户端用 `CurrentAttempt()` 读取本轮执行，历史导航用 `LatestAttempt`。 |
| 修改工具执行或可选功能 | [runner](../../tools/executor) 分开处理执行、授权、风险判断和确认。[Compose 表格处理](../../tools/compose/internal/table) 可独立于 JS 引擎测试。 |

## 一轮如何执行

1. Runtime 绑定会话、来源、run ID 和模式快照。Runner 将增量、工具步骤、问题及审批交给本轮 RunHost。
2. Agent 消费追加输入，调用 BeforeModel，由 Context 准备请求并检查预算，再通过 provider 读取模型流。普通请求重试耗尽后返回错误。
3. 工具调用经过模式检查、Policy、权限、工作区及沙箱校验。执行器发布工具事件，账本记录结果，下一次模型调用读取反馈。[工作模式](../developers/INTERACTION_MODES.md) · [工具开发](../developers/TOOL_GUIDE.md)
4. BeforeStop 检查候选回答。主循环通常最多 150 步，连续纯文本提示最多 3 次，最终检查最多纠正 2 次。执行、结算和保存中发生的错误都传给调用方。

## 请求上下文与历史

请求按稳定顺序组装系统指令、记忆、压缩摘要、活动消息和运行状态。记忆及摘要编码为 `context_data`。环境、待办、模式变化时追加 `runtime_context` 快照；请求级提示只作用于紧邻响应。Provider 处理模型特定的流和缓存数据，真实用量以服务端回报为准。

压缩替换活动上下文，完整 transcript 继续按序追加。恢复、分叉、回退和异步任务各有不同的状态所有者。修改这些路径前先核对[状态与一致性约定](ARCHITECTURE_BOUNDARIES.md)。应用接入见 [Runtime 指南](../developers/RUNTIME_APP_GUIDE.md)，磁盘格式见[数据目录](../users/support/DATA_DIRECTORY.md)。

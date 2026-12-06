# NekoCode 架构文档

> **主要读者：** NekoCode 项目开发者与维护者。理解和修改内部架构、模块职责及实现。

> **本文档职责**: 描述项目架构——目录结构、包依赖、模块实现、代码层面的机制。不包含 UI 设计、交互设计、设计原则等属于 DESIGN.md 的内容。

## 项目概述

NekoCode 是一个基于 Go 的终端 AI 助手，使用 Bubble Tea v2 构建 TUI，支持多 LLM provider（OpenAI 兼容 / Anthropic 兼容协议），具备 Agent 循环、Native Function Calling、工具执行、权限确认、Plan Mode、角色包、事件驱动 Hooks、MCP 客户端、子 Agent、上下文管理、项目 Memory、AI 文生图等机制。

## Bot 层目标结构

Bot 层按子系统组织，目录结构和依赖方向都应接近树状：`bot/core` 负责直接装配，下层负责能力实现；通过明确所有权和单向依赖避免横向穿透与反向依赖，不为绕过包关系额外制造窄接口。

目标分层：

```
bot/
├── core/                # Bot 对外 API + 生命周期组合根
│   ├── bot.go           # Bot 类型与初始化
│   ├── bot_run.go       # RunHost、运行与命令执行
│   ├── bot_services.go  # 模型、配置、上下文、指标领域查询
│   ├── bot_session.go   # 会话领域操作
│   ├── bot_extension.go # 扩展领域操作
│   └── bot_subagent.go  # 子 Agent 接线
├── agent/               # Agent 主循环：turn、LLM 调用、工具反馈、停止条件
├── agent/subagent/      # 子 Agent 执行引擎
├── contextmgr/          # 上下文、压缩、memory、token 统计
├── provider/            # LLM 协议、客户端工厂、stream/http 类型
├── policy/              # 确定性策略：Policy、Hook 引擎（Registry/builtin/plugin）、ledger
├── extension/           # roles、skill、mcp、a2a、tool 能力实现、执行内核与统一管理
├── command/             # slash command 注册和生命周期命令
├── session/             # 会话持久化
├── prompt/              # system/plan prompt 构建
└── config/
```

依赖规则：

- `bot/core` 是装配层，可以直接依赖各子系统；其他子系统不能反向依赖 `bot/core`。
- `bot/**` 不依赖 `runtime` 或展示层；Bot 只公开领域对象和
  `protocol` 中的中立运行契约。
- `runtime/standard` 是完整 Bot 到 runtime 协议的唯一适配边界，view DTO
  的投影集中在其 `internal/viewmodel`。
- `agent` 只依赖 LLM、context、tools、policy 等运行时接口，不关心 角色、Skill 和 MCP 的发现与装配。
- `tools` 只定义和执行工具，不反向依赖 agent 主循环或 `agent/subagent`；需要委托子 Agent 时通过既有 task runtime 接线，具体适配器放在 `bot/core`。
- `agent/subagent` 不依赖 `agent` 主循环；接收已解析的 `roles.Profile`，由宿主发现角色并解析绑定。`RunConfig.Policy` 只接收审计事件，写授权使用每次运行独立创建的 guard。
- `extension.Manager` 是扩展系统唯一的高层入口；`bot/core` 不直接持有 Skill 或 MCP 子 Manager。
- `roles` 发现用户与项目角色包，`bot/core` 按选中的角色解析依赖并绑定工具。
- `mcp.Manager` 同时拥有 server 和对应工具的生命周期，外层不手工同步工具切片。
- Skill 发现、上下文格式化和 loaded 状态归 `extension.Manager`；command 只接收动态命令注册数据。
- 主代理的任务连续性引用复用 TaskLister；Context 只接收有界请求值，不维护任务状态。采样、失效及预算边界见 [任务连续性引用](ARCHITECTURE_BOUNDARIES.md#任务连续性引用)。
- 工具物理调用凭证由 executor 生成，权威版本随既有 transcript 保存，当前执行者及父代理指定的子 attempt 通过只读 evidence 查询；工具完成事件、recording 及 headless/ACP 可选字段携带执行器交付快照；活动请求仅自动携带有界凭证引用，与技能/产物共享原有投影预算，见[工具执行凭证](ARCHITECTURE_BOUNDARIES.md#工具执行凭证)。
- 主、子代理的技能、产物引用及 `context_refs` 共用 refbridge 查询，复用历史索引和各自 OutputStore，位置解析重新检查当前权限，见 [产物引用与查询](ARCHITECTURE_BOUNDARIES.md#产物引用与查询)。
- 技能接纳以消息上的可选版本元数据记录，deferred 恢复只追加轻量历史事实；不将 ready 视为 provider 回执，见 [技能接纳与引用](ARCHITECTURE_BOUNDARIES.md#技能接纳与引用)。
- 无引用的 alias 包应删除；内部新代码应直接依赖真实实现包。

## 目录结构

### 项目配置的生命周期

`bot/project` 读取固定项目根目录的 `NEKOCODE.md` 和 `.nekocode/.mcp.json`，保存各文件最后一次有效结果及诊断，不修改进程目录，也不授予工具权限。`bot/core` 将项目 MCP 与全局配置按名称合并后交给扩展管理器；全局配置对象保持独立，设置保存不会写入项目定义。扩展管理器在创建时固定项目位置，刷新时重新发现角色和技能、更新共享 MCP，不重启未变更且正常运行的宿主 MCP。

用户设置、项目 MCP 文件和 Runtime 设置视图共用 `protocol.MCPServerConfig` 的字段定义。项目解析器负责工作目录和相对路径，客户端连接保存在 `mcp.ServerConfig` 中。

项目规范进入主 Agent 的稳定提示词，并作为已解析的指令传给子 Agent。会话恢复前校验目录归属，恢复后重新读取当前规范，防止历史快照覆盖当前项目指令。`/workspace reload` 和管理界面的刷新共用项目刷新流程，由现有运行时 mutation 边界安排在任务之间执行。

项目刷新按准备和发布两个阶段执行：短暂持有 Bot 状态锁取得配置副本与上一份完整扩展视图，随后在锁外读取项目文件、扫描扩展及处理 MCP 进程；完成后在锁内发布新的项目规范和配置。刷新期间管理视图返回旧快照，命令候选菜单直接提示刷新中，避免等待扩展管理器的锁。独立刷新锁串行化重复刷新请求；命令注册表使用读写锁，并一次性替换全部技能命令，回调在注册表锁外执行。

这里的项目根目录决定配置来源；`bot/extension/tool/runtime/workspace` 继续负责文件访问权限。配置、Shell 和 LSP 以启动目录为项目根，不向上搜索；代码索引会把启动目录向上归到项目标记文件所在目录。按启动目录运行的执行路径不提供同进程多项目执行或运行中切换项目，索引根也不作为配置来源。

```
nekocode/
├── main.go                         # Wails GUI 入口 + interaction/gui/web/dist embed
├── wails.json                      # Wails 构建配置
├── cmd/
│   ├── tui/
│   │   └── main.go                 # TUI 程序入口
│   └── daemon/
│       └── main.go                 # HTTP API daemon 入口
├── interaction/gui/app/            # Wails 后端桥接实现
│   ├── app.go                      #   App 结构体 + 事件推送
│   ├── appicon.icns                #   macOS 应用图标（多分辨率）
│   └── appicon.ico                 #   Windows 应用图标（多分辨率）
├── interaction/gui/web/            #   Wails 前端（React + Vite）
│   ├── index.html
│   ├── src/
│   │   └── components/
│   │       ├── chat/、run/、session/ #   对话、执行卡片、会话导航
│   │       ├── prompts/、tasks/、settings/ #   审批与提问、后台任务、设置
│   │       └── layout/、shared/     #   应用布局与跨模块展示组件
│   └── public/
│       └── logo/                   #   品牌资产源文件
│           ├── logo.svg             #     完整品牌版（含 NEKOCODE 字）
│           ├── logo-icon.svg        #     纯图标源
│           ├── logo-icon-app.svg    #     favicon
│           ├── appicon.icns         #     macOS 导出
│           ├── appicon.ico          #     Windows 导出
│           ├── icon_16..1024.png    #     中间产物
│           └── build_icns.js        #     任意平台生成 ICNS 的脚本
├── protocol/                       # Bot/runtime 共用的中立运行契约
├── acp/                            # ACP v1 stdio/JSON-RPC 适配与 runtime 事件投影
├── headless/                       # NekoCode 双向 NDJSON 基础协议，独立适配 runtime
├── logger/                         # 项目诊断日志
├── scripts/                        # 维护脚本、ACP 协议探针与 TUI 快照工具
├── util/                           # 通用工具包（duration / fs / http / registry / sse / text / url / yaml / version）
├── runtime/                        # 交互控制层（TUI/GUI/HTTP/connector 的统一入口）
│   ├── runtime.go                  #   公共入口 New、前后台装配
│   ├── api/                        #   Runner、RunHost、领域服务契约与应用 DTO
│   ├── services.go、protocol.go     #   对外服务类型、事件和错误码
│   ├── agentrunner/                #   通用 Agent 到 Runner 的适配
│   ├── standard/                   #   标准应用 runtime 组装
│   │   ├── adapter.go              #   Bot 领域对象 → runtime 协议
│   │   ├── internal/viewmodel/     #   Bot 领域对象 → runtime DTO
│   │   └── standard.go             #   New(): Bot + 事件录制 + connector
│   ├── httpapi/                    #   HTTP/SSE API server
│   ├── integration/                #   通过公开 API 验证运行生命周期、会话分页、投递与事件协议
│   └── internal/                   #   内部实现
│       ├── foreground/             #     前台运行、会话切换、取消和关闭
│       ├── background/             #     后台任务准入、执行、交付和恢复
│       ├── coordination/           #     前后台协作契约、共享准入门和协调结果
│       ├── scheduler/              #     并发名额、工作区写入排队、唤醒与批量审核选择
│       ├── observation/            #     基于只读运行快照生成监控视图和 Prometheus 指标
│       ├── history/                #     历史索引、录制回放和运行查询
│       ├── commands/               #     本地命令注册、查找和菜单
│       ├── runhost/                #     单次运行的输出、步骤事件和人工交互
│       ├── taskview/               #     将实时状态、排队状态与存档合成任务列表
│       ├── core/                   #     protocol/interaction/views 契约源
│       ├── runcontrol/             #     运行准入、回调排空与交互排队
│       ├── backgroundstate/        #     后台任务和排队请求的快照、恢复、用量及更新序号
│       ├── backgroundresult/       #     后台任务结果存储、引用校验、报告预览与通知组装
│       ├── sessionlease/           #     后台调度器的会话所有权与跨窗口快照读取
│       ├── broker/                 #     approval/question 同步交互
│       ├── eventbus/               #     事件总线
│       ├── runstore/               #     run 状态存储
│       ├── recording/              #     事件录制
│       └── connectors/             #     connector 注册表
├── bot/                            # 核心逻辑
│   ├── core/                       #   组合根与对外 Bot API
│   │   ├── bot.go                  #     Bot + New()
│   │   ├── bot_run.go              #     运行、命令与 RunHost 回调转发
│   │   ├── bot_services.go         #     配置、模型、指标、上下文与 Memory 服务
│   │   ├── bot_extension.go        #     extension 组装、生命周期与领域操作
│   │   ├── bot_session.go          #     session 状态编排与领域操作
│   │   ├── bot_subagent.go         #     task tool 到 subagent engine 接线
│   │   └── internal/delegation/    #     子任务配置、执行权限绑定、交接与结果共享
│   ├── agent/                      #   Agent 循环
│   │   ├── agent.go                #     入口：Agent + New(Config)
│   │   ├── loop.go                 #     Run 主循环
│   │   ├── agent_turn.go           #     单轮策略与结果处理
│   │   ├── model.go                #     LLM 调用、流回调与响应分类
│   │   ├── tools.go                #     工具过滤、执行、反馈与子代理回调
│   │   ├── agent_state.go          #     run、stream 与 token 状态
│   │   ├── slots.go                #     子代理槽位
│   │   ├── internal/kernel/        #     通用循环、生命周期与重试门
│   │   ├── internal/llmstream/     #     LLM 流式调用与工具调用解析
│   │   ├── subagent/               #     子 Agent 系统
│   │   │   ├── subagent.go         #       入口、运行循环与结果
│   │   │   ├── subagent_engine.go  #       上下文、推理与工具执行
│   │   │   ├── config.go           #       已解析 Profile、运行依赖与通用契约
│   │   │   └── prompts/            #       子 Agent prompt 模板
│   │   │       └── subagent.md     #         通用子 Agent prompt
│   ├── checkpoint/                 #   回合级文件快照与 rewind
│   │   ├── checkpoint.go           #     锚点、写前快照与索引
│   │   ├── rewind.go               #     回退计划和执行
│   │   ├── recovery.go             #     中断恢复与回退确认
│   │   ├── manifest.go             #     校验快照清单和回退日志
│   │   ├── authkey.go              #     签名密钥的创建与读取
│   │   ├── files.go                #     文件状态读取、比较与恢复
│   │   └── checkpoint_test.go      #     新增/修改/删除恢复验收
│   ├── config/                     #   配置管理
│   │   ├── config.go               #     主机设置与默认值
│   │   ├── storage.go              #     设置读写和跨窗口保存
│   │   └── mcp_file.go             #     读取用户与角色包的 .mcp.json
│   ├── command/                    #   斜杠命令系统
│   │   ├── command.go              #     Handler 入口
│   │   ├── parser.go               #     命令解析与注册
│   │   └── lifecycle.go            #     ForceCompact / ContextReport
│   ├── contextmgr/                 #   上下文管理
│   │   ├── contextmgr.go           #     入口：Manager + Config + New
│   │   ├── contextmgr_context.go   #     Build 管线、设置与 token 用量
│   │   ├── contextmgr_history.go   #     消息存取与截断
│   │   ├── contextmgr_compaction.go #    压缩控制
│   │   ├── integration/            #     通过 Manager 公共 API 验证请求投影、恢复与模型报文
│   │   ├── internal/compaction/    #     历史切分、摘要分批与压缩阈值
│   │   ├── internal/prefix/        #     请求前缀指纹、缓存归因与轮次统计
│   │   ├── contextmgr_snapshot.go  #     Snapshot / Restore
│   │   ├── contextmgr_report.go    #     上下文诊断报告
│   │   ├── content.go              #     私有上下文内容与分层构建
│   │   ├── memory/                 #     五段式项目 Memory 只读加载
│   │   └── token/                  #     Token 估算
│   │       ├── budget.go           #       请求预算与输出预留
│   │       ├── estimate.go         #       启发式估算
│   │       └── tracker.go          #       API 校准追踪
│   ├── provider/                   #   LLM 抽象层
│   │   ├── types/                  #     核心类型定义（Message/Response/ToolDef + HTTP 客户端）
│   │   ├── anthropic/              #     Anthropic Messages API 兼容实现
│   │   ├── openai/                 #     OpenAI Chat Completions 兼容实现（DeepSeek / MiniMax 等）
│   │   ├── provider.go             #     入口：LLM 接口、Config 与 New 工厂
│   │   └── retry.go                #     指数退避重试
│   ├── policy/                    #   确定性治理引擎
│   │   ├── policy.go              #     唯一入口：Policy 构造、生命周期、快照
│   │   ├── policy_tools.go        #     BeforeTool / RecordTool(s)
│   │   ├── events.go              #     ToolRequest / ToolResult / Facts
│   │   ├── hook.go                #     Hook / State / Result 对外类型
│   │   ├── hooks.go               #     Hook 注册、私有状态、评估
│   │   ├── audit.go               #     Hook 审计事件与输出格式化
│   │   ├── plugin.go              #     LoadPluginHooks（声明式 hooks）
│   │   ├── builtin/               #     内置 Hook 实现
│   │   │   └── all.go             #       注册、修改前强制读取、乱码响应熔断
│   │   ├── plugin/                #     声明式 Hook 实现
│   │   │   ├── types.go           #       Point / Event / Hint / Result / Hook 类型
│   │   │   ├── config.go          #       配置加载
│   │   │   ├── schema.go          #       JSON Schema
│   │   │   ├── hook.go            #       Hook 执行
│   │   │   ├── matcher.go         #       Tool name matcher
│   │   │   └── runner.go          #       命令执行 + 超时
│   │   ├── ledger/                #     工具执行账本
│   │   │   └── ledger.go          #       确定性事件、路径集合与快照
│   ├── extension/                  #   扩展系统
│   │   ├── extension.go            #     入口：Manager（角色目录、Skill、A2A 和 MCP）
│   │   ├── extension_commands.go   #     共享扩展命令与启停菜单
│   │   ├── mcp/                    #     MCP 客户端
│   │   │   ├── mcp.go              #       入口：Manager（server 生命周期 + 能力发现 + 健康状态）
│   │   │   ├── client.go           #       client：进程连接句柄（Start/Close/ListTools/CallTool）
│   │   │   ├── types.go            #       ServerConfig 等类型定义
│   │   ├── roles/           #     角色包发现、清单解析及工具范围
│   │   ├── role_binding.go         #     角色 Skill 和 MCP 方法绑定
│   │   ├── a2a/                    #     远端 Agent 连接与任务
│   │   ├── skill/                  #     Skill 系统
│   │   │   ├── skill.go            #       入口：Skill 核心类型 + Manager（加载、上下文刷新、skill tool 接线）
│   │   │   ├── registry.go         #       skill registry（包内）
│   │   │   ├── load.go             #       获取链：目录发现 → 读取 → 解析 → 内置技能（go:embed）
│   │   │   ├── format.go           #       格式化
│   │   │   ├── tool.go             #       技能工具适配
│   │   │   └── bundled/            #       内置技能文件
│   │   └── tool/                   #     工具能力与执行内核
│   │       ├── tools.go            #       Registry + 统一注册元数据
│   │       ├── builtin/            #       内置工具实现
│   │       │   ├── capability/     #         MCP constant-schema 代理工具
│   │       │   ├── catalog/        #         Toolbox 工具与生命周期
│   │       │   ├── filesystem/     #         read/write/edit/list/tree/glob/grep
│   │       │   ├── shell/          #         Bash 执行 + 危险分级
│   │       │   ├── web/            #         web_search / web_fetch / web_extract / html2md
│   │       │   ├── media/          #         image_gen、image_understand
│   │       │   ├── task/           #         子 Agent 任务工具
│   │       │   ├── todo/           #         todo_create / todo_update 工具
│   │       │   ├── question/       #         question 工具
│   │       │   ├── diff/           #         diff 工具
│   │       │   └── index/          #         代码索引工具（条件注册）
│   │       └── runtime/            #       工具执行编排
│   │           ├── core/           #         Tool 接口 + ToolCallItem/Result + Descriptor
│   │           ├── runner/         #         执行引擎（单工具/批量/预览/权限）
│   │           ├── execution/      #         执行状态 + 缓存 + 文件快照
│   │           ├── permission/     #         权限确认
│   │           ├── sandbox/        #         沙箱隔离
│   │           ├── workspace/      #         工作区访问控制
│   │           ├── taskbridge/     #         task 工具到 subagent 的桥接
│   │           └── toolutil/       #         路径/文本等通用工具
│   ├── prompt/                     #   System Prompt 构建
│   │   ├── prompt.go               #     入口：Builder + New
│   │   ├── system_zh.md            #     中文 System Prompt 模板
│   │   ├── env.go                  #     环境信息格式化
│   │   └── os_release.go           #     OS 检测
│   ├── session/                    #   Session 管理
│   │   ├── session.go              #     入口：Manager + New(cwd)
│   │   └── snapshot.go             #     Snapshot / Meta 持久化与 context 映射
├── interaction/connect/            # 外部 IM connector
│   ├── connect.go                  #   入口：connector 基座和事件分发
│   ├── pairing.go/store.go         #   配对状态与 connect.json 分段配置
│   ├── commands.go/stream.go       #   共享指令与流式节流
│   ├── telegram/                   #   Telegram connector（polling + pairing + taskview 渲染）
│   ├── feishu/                     #   飞书 connector（Lark SDK WS 长连接 + DM 配对，MVP）
│   ├── qqbot/                      #   QQ connector（腾讯官方机器人平台：Gateway WS + v2 消息 API，纯文本）
│   └── wecom/                      #   企业微信智能机器人（官方 WebSocket 长连接 + owner 配对）
├── interaction/interaction.go      # 多种交互端共享的工具参数展示格式
├── interaction/tui/                # TUI 交互界面
│   ├── tui.go                      #   package tui 入口（Run 函数）
│   ├── internal/clipboard/         #   剪贴板子进程、WSL 读取与大小限制
│   ├── model_agent.go              #   runtime 事件到 TUI 消息的投影
│   ├── model.go                    #   Model 结构体
│   ├── update.go                   #   Update() 消息分发
│   ├── view.go                     #   View() 视图布局组装
│   ├── handlers.go                 #   按键处理
│   ├── helpers.go                  #   token 统计文案
│   ├── types.go                    #   状态枚举 + 消息类型
│   ├── components/                 #   UI 组件
│   │   ├── block/                  #     内容块渲染
│   │   │   ├── block.go            #       Block 结构体 + Done 字段
│   │   │   ├── block_render.go     #       渲染逻辑
│   │   │   └── block_tool.go       #       工具块 + edit 预览渲染
│   │   ├── message/                #     消息项渲染
│   │   │   ├── message.go          #       Message 结构体
│   │   │   ├── message_assistant.go#       助手消息渲染
│   │   │   ├── message_user.go     #       用户消息渲染
│   │   │   ├── message_system.go   #       系统消息渲染
│   │   │   ├── message_error.go    #       错误消息渲染
│   │   │   ├── message_shared.go   #       共享 helper
│   │   │   └── markdown.go         #       Markdown 渲染（段落级分离）
│   │   ├── processing/             #     处理中状态渲染
│   │   │   ├── processing.go       #       Processing 结构体
│   │   │   ├── processing_render.go#       渲染逻辑
│   │   │   └── render_text.go      #       文本渲染
│   │   ├── messages.go             #     消息列表
│   │   ├── input.go                #     输入框
│   │   ├── header.go               #     顶部状态栏
│   │   ├── splash.go               #     启动页
│   │   ├── confirm_bar.go          #     确认栏
│   │   ├── list_widget.go          #     列表组件
│   │   ├── suggestions.go          #     一级命令补全 + 动态分级命令菜单
│   │   └── scrollbar.go            #     滚动指示器
│   └── styles/                     #   样式
│   │   ├── colors.go               #     色彩体系
│   │   └── charset.go              #     制表符字符集
```

## Runtime 控制契约

`runtime.New(runner, services)` 只要求 Runner 实现 `Run(context.Context, input, RunHost)`；可选应用能力由组合根通过 `runtime.ServiceGroups` 显式提供。流输出、工具/子 Agent 事件、phase、todo、approval 和 question 都经本次调用独占的 `RunHost` 传递；命令在一次同步生命周期中返回完整结果。

`Runtime` 是 UI/HTTP/connector 的唯一交互入口，核心方法为 `StartRun`、`SteerRun`、`CancelRun`、`Status`、`LookupRun`、`Events`、`DecideApproval` 和 `AnswerQuestion`。命令、Steering、Metrics、Model、Context、Extension、Configuration 和 Session 是 `runtime.ServiceGroups` 中的显式函数字段；UI 先读 `Capabilities()`，再直接调用同一个 Runtime 的只读方法。关闭统一使用 `Close() error`，connector、Runner 和 recorder 的错误不会被吞掉。

`runtime.New` 创建事件总线并装配前后台控制器与只读监控视图。前台持有当前运行与会话切换状态，后台持有任务队列、执行名额和持久化收据。需要同时影响两边的操作通过 `internal/coordination` 协作，例如前台切换会话时检查后台工作，后台停止整批任务时取消对应的前台协调运行。

前台以一次运行为单位持有取消函数、回调租约和完成通知。正常返回、取消、关闭通过同一状态转换认领终态事件。运行完成录制和会话恢复后才释放前台名额。删除任务历史和恢复排队请求的前台入口持有准入锁，后台在该边界内校验收据、取得会话存储租约并提交变更。

事件协议版本为 `2.0`，每个事件携带单调 `sequence`；订阅可用 `EventFilter.After` 续传。协议错误使用稳定 `ErrorCode`。标准应用由 `runtime/standard.New()` 装配完整 Bot、事件录制和 connector；`examples/web-assistant` 则展示只组合 web 工具的独立应用。

上层应用、第三套 UI 和自定义 connector 的实现教程见 [RUNTIME_APP_GUIDE.md](../developers/RUNTIME_APP_GUIDE.md)。

## Bot 应用层（bot/core）

`bot/core` 是核心依赖注入和生命周期编排层。`Bot` 结构体持有所有子系统引用，通过 `New()` 按顺序初始化：

```
New()
  ├── initConfig()        → config.Load() + prompt.New()
  ├── initCtxMgr()        → contextmgr.New() + index.Apply()
  ├── initSession()       → session.New(cwd) + checkpoint.New()
  └── rebuildRuntime()
      ├── initToolRegistry()     → catalog.NewToolbox() + 条件工具
      ├── initPolicy()           → policy.New() + builtin.Register()
      ├── initExtensions()       → extension.New(Config).Load() + config MCP
      ├── initAgent()            → provider.New(Config) + agent.New(Config)
      ├── ctxMgr.SetCompactionModel() → 配置摘要与归档合并模型
      └── initCommands()         → command.RegisterAll() + 会话、导出和扩展命令
```

## 核心架构：Agent 循环

`bot/agent/agent.go` 是 L2 Agent 核心入口，公开构造使用 `agent.New(ctx, agent.Config{...})`。

```
用户输入
  │
  ▼
Run() 主循环 → runTurn(state)
  │
  ├─ drainSteering() 排空中途输入
  │
  ├─ Reason(state) → ReasoningResult
  │   ├─ phase(PhaseThinking)
  │   ├─ Policy.BeforeModel() → tagged request-scoped hints
  │   ├─ ctxMgr.PrepareRequest() 组装请求，统一自动阈值和最终预算，至多压缩一次
  │   ├─ callLLMForTool() 流式调用
  │   └─ withRetry() 指数退避重试
  │
  ├─ [工具调用] executeAndFeedback(calls, reasoning, state)
  │   ├─ Policy.BeforeTool()：确定性 PreToolUse 决策
  │   ├─ 工具执行
  │   └─ Policy.RecordTools()：账本 + PostToolUse/PostToolBatch
  │
  ├─ [文本响应] handleText(reasoning, state)
  │   ├─ Emit garbled/chat Turn
  │   └─ Policy.BeforeStop() → 接受、阻止或要求修正最终回答
  │
  └─ synthesizeAndReturn() 兜底总结
```

Agent 循环硬限制：
- `maxAgentSteps = 150`：最大迭代步数
- `maxConsecutiveHints = 3`：连续纯文本提示上限
- 普通模型调用重试后仍失败时，当前运行返回该错误。
- `maxFinalCheckHints = 2`：最终检查重试上限

### Agent 相关包结构

| 路径 | 职责 |
|------|------|
| `bot/agent/agent.go` | Agent 入口、配置与生命周期 |
| `bot/agent/internal/kernel/` | Agent 循环核心控制流（Loop/RunLoop、Lifecycle、Gate），零业务依赖 |
| `bot/agent/internal/llmstream/` | LLM 流式调用 + 工具调用解析 + 重试 |
| `bot/agent/subagent/` | 子 Agent 引擎 + 运行契约 + 工具权限检查 |
| [`bot/policy/`](../../bot/policy/README.md) | Policy：组合确定性 hook 与 ledger 的唯一入口；治理原则与非目标见目录 README |
| `bot/policy/ledger/` | 工具执行账本：readFiles / modifiedFiles / blockedTools / toolErrors |

## 上下文管理

### 自动压缩阈值

上下文占用达到 `auto_compact_percent` 时执行一次全量摘要替换，默认值为 80%。阈值按当前
模型上下文窗口计算，不再维护没有独立行为的 Warning、MicroCompact、Compact、Blocking
状态。摘要完成后若上下文仍达到模型窗口上限，返回真实的 context full 错误。

### Build 管线

1. Layer 0: SystemPrompt + Skills + 固定历史数据解释规则（会话内静态 system 前缀）
2. Layer 1: Memory（项目记忆），以 `role=user` 的 JSON `context_data` 数据消息投影
3. Layer 2: Archive（压缩摘要），使用同一数据封装，放在活动历史之前
4. Layer 3: Messages（当前缓存 epoch 内严格只追加）
5. Runtime Context：Environment、Todo、Runtime Policy 按固定顺序组成
   `<runtime_context mode="replace">` 完整快照，内容变化时作为隐藏的 `role=user` 消息追加到
   Layer 3；空字段带显式状态，最新快照覆盖旧快照语义
6. Hints：turn hint 与 BeforeModel hint 各自格式化为 `<runtime_policy_hints>`，仅在存在时
   作为独立的隐藏 `role=user` 消息追加；hint 消息不重复携带其他 runtime 状态，清空 hint
   也不会追加空快照。每条 hint 明确只作用于紧邻的下一次模型响应，因此历史重放不会让
   已消费的 hint 重新生效
7. Runtime Events：checkpoint rewind 等已经发生且需要纠正模型认知的事件，作为独立隐藏
   `role=user` 消息永久追加；事件进入 Session 和后续摘要，但不在聊天界面显示

Memory/Archive 的正文按 JSON 字符串编码，保存的原文不被重写；其内容没有 system 权威，
也不提供文件操作授权。内部 `Source=context-data` 由投影器生成，不进入 provider wire，
不计作真实用户回合，也不写回 transcript。复制 JSON 标记的用户原文仍是用户消息，
回合分类只依据本地来源。`Message.IsConversationUser` 统一供回合边界、裁剪目标和报告计数使用。

请求发出前，`contextmgr` 从同一次完整投影中生成 prefix shape：system（Layer 0）、
tools 和 history（Layer 1-3），避免独立拼接请求与缓存身份。固定规则和 JSON 封装都计入预算；
memory/archive 变化归因为 history，固定 system 不随数据变更。动态变量不再以临时 system tail 重建：新快照进入历史后，
下一次请求会原样重放。旧消息被改写、删除、压缩或历史数据变化归因为 history 变化；压缩、新建空白
会话和模型切换视为新的缓存 epoch；`rewind` 不删除对话历史，而是在文件恢复成功后追加隐藏的
`<workspace_event type="checkpoint_rewind">`，列出每个文件的回滚动作和受影响父目录，因此仍保持
append-only。压缩时 runtime 快照不进入 Archive，活动历史只保留
最新一份完整快照。**恢复会话不是缓存 epoch**：Layer 0-3 全部按会话文件重放，其中 Layer 0
（system prompt + skills + 固定历史数据规则）必须独立于历史正文，不得携带"哪些 skill
已加载"之类的会话状态，否则恢复会改写前缀开头、令供应商重读整段历史；已加载状态只用于
skill 工具语义与会话持久化。恢复时同时写回上次请求的 head 摘要（system/tools），使重载后的
首次 miss 归因为 `system`/`tools` 或 `tail/provider`，而不是 `cold-start`。累计缓存命中/
未命中属会话级诊断，随会话恢复；provider 校准的 prompt token 不恢复，因为它依赖当前模型。
上一轮的轮统计（调用数、命中/未命中、Biggest miss 及归因）也随会话保存，只保留一个槽位：本次
进程跑完第一轮之前 `/context` 的 `Last turn` 呈现它，之后由本进程的轮取代，因此重载不会让
Cache 块只剩累计一行。`Last turn` 下先给最低命中率的一次，最后给 `Biggest miss`（未缓存最多
的一次，附原因）。调用数来自每次 `BuildRequest` 观察，而命中/未命中只在供应商上报缓存
明细时累加，所以"有调用数、无 token"表示这批调用未上报缓存，报告显示 `cache usage not
reported` 而不是把它记成 0% 命中。归档的累计计数（压缩次数、被裁剪消息数）同样随会话保存并
恢复，否则重载后会出现"有归档却 0 次压缩"；`/context` 的 `Archive` 行据此显示归档规模与压缩
次数，无归档时显示 `none (no compaction yet)`。Provider 上报 cache miss 后，最近一次
system/tools/history 变化会记录到 ContextReport、逐调用 calllog，并由 `/context` 展示。

`llm-calls.jsonl` 不保存 prompt、HTTP 请求正文或供应商错误正文，只记录每次调用的
session/model/source、脱敏 endpoint、延迟、system fingerprint 短哈希、prefix 诊断和
`total tok · in · cached · new · out` usage；`total = in + out`。`session` 取调用发生时
的当前会话 id，主模型、subagent 与 compaction 记录由各 Bot 实例显式携带，可据此归组同一次会话的
全部调用。
记录中的可选 `execution` 含 `run_id`、`task_id`、`attempt_id`，可关联 Runtime run 与持久子任务 attempt；
`call_id` 区分每次模型调用及重试。独立子代理引擎没有持久化 attempt 时省略 `attempt_id`，
不继承父 attempt 或生成替代值。身份只由执行边界传入，不进入模型正文或 provider 的共享状态。
主模型、合成和压缩调用共用 calllog 的字段归一化，脱敏和 usage 处理只有一处实现。供应商上报
reasoning token 明细且值大于 0 时，尾部追加 `reasoning`；它属于 out 的子集，不重复计入
total。供应商未上报缓存明细时，cached/new 显示为 `?`，
不会误记为零命中。Agent 同时按当前 run 汇总同口径 usage；Runtime 在 `RunDone` 前发布
最终 metrics，TUI 将其显示为 assistant 回合尾注：使用“输入 / 缓存 / 未缓存 / 输出 / 推理”
等中文语义标签，并在末尾显示本次命中率；窄终端切换为仍可辨识的中文短标签。主模型、
subagent 和 compaction 请求都进入同一统计口径；command-only run 不产生 turn telemetry。

Provider 层先用 `StreamUsage.Merge` 合并协议碎片，再通过单一 `OnUsage` 事件向上传递完整调用；
context cache tracker、run meter 和 calllog 不直接消费 SSE 分片。TUI 直接渲染中立协议层的
`Metrics`，不再维护第二套 telemetry DTO。模型能力注册表先将配置解析为 `ReasoningSettings`，
命令菜单、配置校验和 provider 共享这一结果：未知模型只有 Auto，Off 仅对明确支持关闭推理的
模型开放。Auto 不发送覆盖字段；`none` 与 compaction/subagent 的显式 disable 只有在能力表
定义了原生关闭方式时才映射为禁用，否则内部调用移除已配置 effort 并回退到模型默认行为。
各 provider 仅负责翻译解析后的 wire 设置。calllog 同时记录 requested/effective effort，便于
区分用户配置、实际生效值与内部调用覆盖。

模型相关默认值集中在 `config.modelProfile`：同一条 profile 同时定义上下文窗口和 reasoning
能力，型号匹配只针对去除 provider 前缀后的 model ID，避免独立 substring 表产生能力漂移。

推理原文与 provider 请求采用分离投影：session 始终保存模型返回的 reasoning，供 TUI、恢复和
审计使用；`ReasoningSettings.Replay` 决定 wire 是否回放。DeepSeek 只在 assistant 工具调用消息
上回放 `reasoning_content`，Anthropic 只回放带 provider signature 的 thinking block，普通历史
推理不会进入后续请求；隐藏正文但保留 signature 的 thinking block 仍按原 wire 形状回放。
ContextReport 与自动压缩门限使用同一 replay contract 估算实际输入，
切换模型时清除旧 provider 的 prompt 校准基线并按新模型重新计算。

压缩输入保留完整消息正文和工具调用关联，超窗时按源记录分批，旧 Archive 参与同一预算。最多 8 次实际摘要调用（含重试），全部成功且候选预算与 revision 检查通过后一次替换历史；失败保留旧状态。详见 [摘要压缩事务](ARCHITECTURE_BOUNDARIES.md#摘要压缩事务)。

### Runtime 关键方法

| 方法 | 说明 |
|------|------|
| `Build()` | 组装完整消息列表（含孤儿过滤） |
| `BuildRequest()` | 组装和观察请求形状，供只需投影的调用使用 |
| `PrepareRequest(ctx, request)` | 模型调用前统一阈值与准入预算，至多压缩一次并重建最终请求 |
| `New(Config)` | 使用同一配置协议创建主 Agent 或子 Agent 上下文 |
| `AutoCompactIfNeeded(ctx)` | 自动压缩看门狗 |
| `Summarize(ctx)` | 手动触发完整压缩 + Archive 合并 |
| `Snapshot() / Restore()` | 会话持久化 |
| `Reset()` | 清空当前上下文，用于创建不继承旧内容的新会话 |

### Session 持久化实现

保存链路（`bot/core/bot_run.go` `runAgent`）：

```
ag.Run()  →  ctxMgr.SetSystemPrompt()  →  ctxMgr.Summarize()（按需）  →  saveSession()
```

- `bot.saveSession()` 显式收集 Context、token、Skill 和 ledger，再交给
  `session.Manager.Save(snapshot)`。v4 的 `session.json` 保存元数据、transcript 水位和活动上下文描述符；
  活动正文位于 `messages.0.json` / `messages.1.json`，通过摘要选择未变化的消息文件，内容变化时先写
  非活动槽再原子提交描述符。完整的用户、助手和工具消息按序追加到 `transcript.jsonl`，压缩不会改写它。
  恢复后的 UI 和导出读取 transcript，LLM 只读取活动上下文。加载器只接受当前格式。压缩前会将当前清单和它引用的消息槽一起保存到
  `backups/pre-compact-*/`，备份失败时取消压缩。
  Session 包不通过回调访问 Agent、Extension 或 Policy。
- `Snapshot()`（`bot/contextmgr/contextmgr_snapshot.go`）**深拷贝** `Messages` 后再返回，避免后续 `append` 共享 backing array 导致已捕获内容被覆盖
- Bot 在 `bindSessionResources` 中集中绑定会话输出存储、Policy、工具会话及只读文件授权。同一会话重绑或重建 Agent 时复用输出存储；切换、清空会话时更新上下文和执行器。新建与删除会话共享 `clearConversationState` 重置对话状态。
- 触发时机：每次 agent run 结束自动保存；`/sessions`、`/export`、`/new` 等命令也会触发

Agent 结束时的文本处理（`bot/agent/loop.go` `finishRun`）：

- `finalText` 优先，为空时回退到 `lastText`
- 仅在真正无文本产出时才调 `Synthesize()`（追加的总结消息是最后手段）
- `applyFinalPolicyBlock`（`bot/agent/agent_turn.go`）会同步设 `finalText = lastText`，避免无谓的 `Synthesize` 追加

> **历史 bug**: `Snapshot()` 曾只拷贝 slice 头，叠加 `applyFinalPolicyBlock` 只设 `lastText` 不设 `finalText`，导致 `finishRun` 误走 `Synthesize` 路径，保存了一条用户没见过的假摘要覆盖真实最后内容。已通过深拷贝 + `finalText`/`lastText` 同步修复。

### Tool 接口

```go
type Tool interface {
    Name() string
    Description() string
    Parameters() []Parameter
    ExecutionMode(args map[string]any) ExecutionMode
    Execute(ctx context.Context, args map[string]any) (ToolOutput, error)
}
```

`ToolOutput` 包含原始文本或预览 `Text`，以及独立的 `Artifact`（文件路径和是否仅保留不完整前缀）。普通执行和提权重试使用同一返回契约；错误仍由 `error` 返回，失败时的已有输出不会丢弃。

执行器将结果限制为 16 KiB；需要保存时，原始内容只落盘一次，后续上下文限流复用同一文件。grep 流式捕获最多 8 MiB，超限停止生产者并标记不完整。模型和 UI 的文件引用提示由 `Render()` 生成，内部不解析提示文案来恢复路径或授予权限。

上下文不足时，消息以 `tool_output_deferred` 标记待交付，`ToolOutput` 元数据和不超过 16 KiB 的 `DeferredContent` 随活动会话保存。`/compact` 在空间足够时恢复原有预览，保留失败原因和捕获状态；原始文件仍作为独立证据保留。Provider 的请求编码不包含这些本地恢复字段。

### 工具注册

`bot/extension/tool/builtin/catalog/toolbox.go` 中的 `Toolbox` 注册内置工具（shell/process/read/write/list/tree/glob/edit/grep/web_search/web_fetch/web_extract/question/todo_create / todo_update/task/task_list/context_refs/evidence/diff/index）。`image_gen` 与 `image_understand` 按各自模型配置条件注册；Extension manager 统一注册 `skill` 和 constant-schema `capability` 工具。`bot/core/bot.go` 只负责 Extension、Agent 和 command parser 的顶层组装。

`Registry` 除了保存 `Tool`，还集中保存 preview 与 delegated-call target 等执行元数据。模型侧名称仍是固定的 `capability`，但解析后的 canonical identity 会随 `ToolCallItem` 贯穿权限、Pre/Post Hook、Ledger、audit、结果和 UI 回调。canonical identity 会转义 server/tool 名称中的 `%` 和 `__`，避免不同 server.tool 组合碰撞到同一条权限规则。Runner 和 Policy 都不通过 optional interface 或硬编码 MCP 参数来推断行为。

TUI 与 GUI 的图片粘贴统一使用 runtime `Input.Images` 附件字段。交互层通过中立的 `util/attachment` 将剪贴板图片写入 `~/.nekocode/tmp/images/<session-id>/`，输入框仅显示可原子删除的 `[Image #N]`；runtime 在送入 Agent 前追加模型可见、UI 不展示的附件路径元数据，引导 Agent 调用条件注册的 `image_understand`。未发送附件由输入组件清理，已发送附件在删除会话时清理。`image_understand` 默认采用 `fast` 模式（优先选择名为 `fast` 的配置、将大尺寸 PNG/JPEG 长边缩至 1280px、最大输出 1024 Token）；GIF/WebP 保持原文件，`accurate` 模式选择同名配置并保留原图。两种模式均默认最多输出 1024 Token，`max_tokens` 可调整至 1–4096；按模型能力关闭推理。工具支持 `path` 单图或 `paths` 一批 1–4 张图，整批原图合计上限 20 MiB；所有路径在授权规划前通过工作区检查，授权摘要绑定整批图片。OpenAI 兼容请求使用 SSE 流式聚合并兼容 JSON 返回。显式 `model` 参数可覆盖模式的模型选择。

### 内置工具

| 工具 | 模式 | 危险等级 | 位置 |
|------|------|----------|------|
| shell | Sequential | 智能分级（Safe～Forbidden），多层沙箱隔离 | `bot/extension/tool/builtin/shell/` |
| process | Sequential | Safe，管理既有托管进程 | `bot/extension/tool/builtin/shell/` |
| read | Parallel | Safe | `bot/extension/tool/builtin/filesystem/read/` |
| write | Sequential | Write | `bot/extension/tool/builtin/filesystem/write/` |
| edit | Sequential | Write（oldString/newString 内容锚定 + gofmt lint） | `bot/extension/tool/builtin/filesystem/edit/` |
| list | Parallel | Safe | `bot/extension/tool/builtin/filesystem/list/` |
| glob | Parallel | Safe | `bot/extension/tool/builtin/filesystem/search/` |
| grep | Parallel | Safe | `bot/extension/tool/builtin/filesystem/search/` |
| web_search | Parallel | Safe | `bot/extension/tool/builtin/web/` |
| web_fetch | Parallel | Safe | `bot/extension/tool/builtin/web/` |
| web_extract | Parallel | Safe | `bot/extension/tool/builtin/web/` |
| question | Sequential | Safe | `bot/extension/tool/builtin/question/` |
| diff | Parallel | Safe | `bot/extension/tool/builtin/diff/` |
| task | Parallel | Safe | `bot/extension/tool/builtin/task/` |
| todo_create / todo_update | Sequential | Safe | `bot/extension/tool/builtin/todo/` |
| tree | Parallel | Safe | `bot/extension/tool/builtin/filesystem/tree/` |
| index | Parallel | Safe（条件注册） | `bot/extension/tool/builtin/index/` |
| image_gen | Sequential | Safe（条件注册） | `bot/extension/tool/builtin/media/` |
| image_understand | Sequential | Ask（条件注册；向外部模型发送本地图片） | `bot/extension/tool/builtin/media/` |
| skill | Parallel | Safe（动态注册） | `bot/extension/skill/` |
| capability | Sequential | 按真实 MCP `mcp__server__tool` 目标执行权限匹配 | `bot/extension/tool/builtin/capability/` |

### 工具系统子包

| 子包 | 职责 |
|------|------|
| `builtin/catalog/` | Toolbox 工具组装与生命周期 |
| `builtin/filesystem/{read,write,edit,list,tree,search}/` | 文件系统工具 |
| `builtin/shell/` | Shell 执行、托管进程、事件式等待 + 危险分级 |
| `builtin/web/` | Web 搜索/直抓/正文抽取/HTML2MD |
| `builtin/media/` | 图片生成与图片理解 |
| `builtin/task/` | 子 Agent 任务工具 |
| `builtin/todo/` | Todo 管理工具 |
| `builtin/question/` | 用户提问工具 |
| `builtin/diff/` | Diff 工具 |
| `builtin/index/` | 代码索引工具（条件注册） |
| `builtin/capability/` | MCP constant-schema 能力发现、检查与调用代理 |
| `runtime/core/` | Tool 接口 + ToolCallItem/Result + Descriptor |
| `runtime/runner/` | 工具执行引擎（单工具/批量/预览/权限） |
| `runtime/execution/` | 执行状态 + 缓存 + 文件快照 |
| `runtime/permission/` | 权限确认 |
| `runtime/sandbox/` | 沙箱隔离 |
| `runtime/workspace/` | 工作区访问控制 |
| `agent/internal/llmstream/` | LLM 流式调用 + 工具调用解析 |
| `runtime/taskbridge/` | task 工具到 subagent 的桥接 |
| `runtime/toolutil/` | 参数、路径与文本等无状态工具函数 |

## Hook 系统（事件驱动）

### 生命周期触发点

触发点及能力统一定义在 [`contract/point.go`](../../bot/policy/contract/point.go)。声明式 Hook 支持 18 个配置事件名，`PostToolUseFailure` 是 `PostToolUse` 的失败过滤视图，不增加内部触发点。

| Point | 时机 | 典型作用 |
|-------|------|---------|
| SessionStart | 当前会话首个 run 开始时，每个注册条目一次 | 会话提示和私有状态初始化 |
| SessionEnd | 活动会话切换或正常关闭时 | 会话结束观测和清理 |
| RunStart | 每次运行开始 | 运行级提示和诊断 |
| RunEnd | 每次运行结束，包含取消和失败 | 记录结果和用量 |
| UserSubmit | 用户输入进入本次运行后 | 校验输入、注入运行级提示 |
| PreModel | 每次模型请求前，包含最终兜底合成 | 注入本次请求提示或拒绝模型请求 |
| PreToolUse | 单个工具执行前 | 允许或阻止该工具调用 |
| PostToolUse | 单个工具执行后 | 根据单次结果追加提示或停止 |
| FileChanged | 内置 write/edit 成功创建文件或改变文件内容 | 观察调用 ID、执行者和实际路径 |
| PermissionRequest | 真实审批回调前 | 观察待审批范围，不授予权限 |
| PermissionDenied | 用户或权限规则明确拒绝 | 记录拒绝来源和调用身份 |
| PostToolBatch | 一批工具全部执行后 | 根据整批活动和进度作出决策 |
| Stop | 模型准备返回最终文本时，包含兜底恢复路径 | 校验候选回答；终止恢复路径不再重试 |
| PreCompact | 实际上下文摘要尝试前 | 观察压缩开始 |
| PostCompact | 摘要尝试结束，包含失败 | 记录状态，不能直接当作摘要成功 |
| SubagentStart | 子 Agent 实际开始执行 | 观察任务身份及执行轮次 |
| SubagentStop | 子 Agent 执行结束 | 观察状态，不复用父插件工具门禁 |

### 事件与状态

工具和模型路径通过 `ToolRequest`、`ToolResult`、`TurnResult` 提交事实，应用组装层通过生命周期入口和 `Observe` 提交会话、压缩及子 Agent 事实。`Facts` 只包含结构化、可直接观测的数据。

Hook 的计数器和去重标记按 hook 名隔离；候选状态通过校验，且注册和会话版本仍有效时才提交。私有状态不能作为跨执行者授权依据。完整示例见 [Hook 指南](../developers/HOOK_GUIDE.md)。

### 默认内置 Hook（2 个）

默认规则只处理可机械确认的条件，不根据调用次数、命令名称、todo 或探索状态
推断任务是否完成、验证是否充分或模型下一步应该做什么。

| Hook | Point | 功能 |
|------|-------|------|
| read_before_write | PreToolUse | 主 Agent 的 edit/write 前检查当前 run 读取记录 |
| garbled_circuit_breaker | Stop | 累计 5 次 garbled 工具调用则强制停止 |

## 扩展装配

`extension.Manager.Load()` 发现当前用户和项目的角色包。默认会话还加载共享技能，注册 A2A、角色目录和 MCP 代理工具。用户和项目的 MCP 定义由 `bot/core` 合并，管理快照同时保留已停用服务的信息。

选中 v2 角色后，主用和受托入口按同一份清单绑定内置工具、Skill 和选定的 MCP 方法。包内 `.mcp.json` 只供引用其 `self/<id>` 的角色使用。宿主 Policy 独立管理生命周期 Hook。可运行的配置见[角色指南](../developers/AGENT_GUIDE.md)。

## 声明式 Hooks

`bot/policy/contract/` 定义 Go、JS 和命令共用的 v1 事件、结果和控制决定。
引擎负责串行评估、超时与取消、回调故障隔离、状态提交和决策汇总；agent 消费统一 Outcome。

- 内部 17 个触发点；配置支持 18 个事件名（PostToolUseFailure 是失败过滤视图）。
- Session、run、工具、子 Agent、压缩各生命周期有真实接入；SessionStart 在当前 session 首个 run 开始时执行一次。
- 控制决定为 continue / reject / stop；stop 优先，拒绝最终回答的重试耗尽后返回错误。
- 提示按注册顺序全部保留；拒绝事实独立于结束决定，无法被 completed 覆盖。状态通过 256 项 / 64 KiB 配额检查后提交，热替换与会话切换后旧回调结果和状态均丢弃。
- JS 与命令共用事件默认值；命令通过 stdin/stdout 通信，按配置版本或 output_format 明确选择文本/JSON，stderr 独立记录。JS 加载时编译并在独立 VM 中执行。
- 声明式 Hook 加载失败时向调用宿主返回错误；审计覆盖 no-op、discarded、状态提交和耗时，并始终限制为最近 64 条。
- `Policy.Inspect()` 提供注册信息、状态用量、执行中回调、计数及有界审计快照，使用 run_id/evaluation_id 关联诊断。
- 最终兜底合成同样执行 PreModel/Stop；严格 JSON、文件大小和配置条目上限在声明式 Hook 加载时校验。
- 配置和动作结果使用 v1 契约，详见 [Hook 插件协议](../../bot/policy/plugin/README.md)。

## MCP 客户端

`bot/extension/mcp/`：
- 唯一入口是 `Manager`（`mcp.go`）：`New()`；`Add`/`Remove`/`Close` 管理 server 生命周期与动态能力清单
- JSON-RPC 2.0 协议
- Server 生命周期管理（启动/初始化/tool 列举/关闭）
- MCP 工具不再逐个注册给 provider；`extension/tool/builtin/capability` 直接绑定 Manager，通过固定 schema 的单一工具完成 list / inspect / call
- capability 的真实目标由 Registry 注册元数据解析为 `mcp__server__tool`，并作为 effective identity 贯穿权限与治理链路；Runner 不感知 MCP 参数格式
- 默认会话中项目定义完整覆盖同名用户定义。v2 角色按声明来源绑定，包内连接身份包含所属角色。

## Skill 系统

`bot/extension/skill/`：
- 唯一入口是 `Manager`（`skill.go`）：`New(contextManager, toolRegistry, contextWindow)`；registry 与 tool 适配器均为包内实现
- YAML 格式技能定义
- 目录发现 + 加载
- 内置技能通过 `bundled/` go:embed
- `skill` 工具动态注册到 toolRegistry
- 默认会话通过 `Load()` / `Reload()` 按项目、用户、内置的优先级发现技能。角色包按显式来源绑定技能。
- 不依赖 Runtime DTO：GUI/API 管理快照由 `runtime/standard` 使用
  `Manager.Snapshot()` 投影
- 核心 system prompt 只保留全局授权、安全、信任与证据边界；诊断、设计和交付审查流程按需从 Skill 注入，避免每轮重复携带

### 内置技能

| Skill | 触发场景 | 工作流 |
|-------|---------|--------|
| `hunt` | 报错、失败测试、异常行为、根因排查 | 复现 → 可证伪假设 → 交叉证据 → 根因/修复 |
| `think` | 功能构思、架构、方案取舍、实施计划 | 现状调研 → 推荐方案 → 前提与风险 → 用户批准 |
| `check` | diff/PR/issue 审查、非平凡实现后的交付检查 | 范围核对 → 风险审查 → 独立复核 → 验证 |
| `skill-creator` | 创建、审查或更新技能 | 收集需求 → 编写 SKILL.md → 校验 |

Skill 默认 inline 加载，`context` 只能省略或设为 `inline`；`agent`、`allowed-tools`、`max_steps`、`context_window` 和 `context: fork` 会明确报加载错误，可通过 `/skills` 查看文件与原因。`disable-model-invocation: true` 保留用户手动入口，但禁止模型工具调用和委托预加载。委托任务通过 `task(profile, skills, prompt, title?, resume_id?)` 显式选择 profile 和 task-scoped skills，可用独立标题显示任务，并通过 `resume_id` 续跑当前父会话的已保存任务；只读 `task_list` 用于查找任务。skill 只提供工作流，不能扩展 profile 的工具权限。

## 子 Agent 系统

### 内置 Profile（2 种）

| Profile | 权限边界 | 工具 |
|---------|----------|------|
| coder | 工作区读写与命令执行 | read/write/edit/shell/process/grep/glob/list/web_search/web_fetch/web_extract/context_refs/evidence |
| explore | 严格只读，无任意命令执行 | read/grep/glob/list/web_search/web_fetch/web_extract/context_refs/evidence |

验证、调研、诊断和设计不是 Agent 类型，由 `check`、`learn`、`hunt`、`think` 等 skill 与具体 task prompt 组合表达。`extension/roles` 解析角色 YAML，每个 `extension.Manager` 保存当前项目可见的角色目录。

### Engine 特性

- 独立 ctxmgr（`New(Config)`），配置 merge model 时自动接入 Compactor
- FileCache 从主 Agent 种子预热（Seed/Merge）
- 工作模型默认跟随主 Agent，可由 Profile 的 `model` 引用已配置模型；上下文窗口和推理设置跟随所选模型，压缩模型独立
- profile 工具白名单同时用于模型工具过滤与执行前复核；代理工具需要同时列出代理名与允许的 effective target，不能借代理扩大权限
- 选定 skill 内容在每次模型请求时以 user 级 task-scoped workflow 重投影，不进入可压缩历史，也不授予额外工具
- 每次运行独立的确定性 Policy guard；不以关键词匹配代替权限检查
- Handoff 作为未验证证据留在 user task；选定的 skill workflow 保持 user 权限层级，并在自动压缩后继续逐轮重投影
- ConfirmFn 覆盖（edit 操作需用户确认）
- Partial result 恢复（中断/错误时返回部分结果）
- Metadata 追踪（totalTokens、toolUseCount、durationMs、cacheHitTokens、cacheMissTokens）
- Phase 回调（cfg.OnPhase 通知阶段变化）
- `slotManager` 只预留子任务身份和执行颜色槽；实际并发与进程内等待队列由工具批量执行器的独立 worker 池管理，默认 8，可由 `max_concurrent_subagents` 配置

### 角色 YAML 解析

`roles.Discover` 扫描用户和项目的 `roles/<id>/role.yaml`，分别记录有效清单与发现错误。`user/<id>` 和 `project/<id>` 指定来源，短名有歧义时须使用完整 ID。v2 清单校验未知字段、工具名和引用格式。显式文件与按 ID 启动使用相同的 v2 校验。

默认 Standard 主 Agent 通过 `agent_profiles` 查找可委托 ID，再调用 `task`。CLI 的 `role inspect <id> --as main|delegated` 检查本地依赖；MCP 连接与方法在激活时核对。

Engine 始终注入通用契约，再追加自定义 Profile 指令；v2 受托角色的技能以角色绑定为准。Profile 的 `max_steps` 默认 150 步，可在 1–200 之间调整，完成协议与禁止嵌套 task 的执行门禁保持独立。

## 治理系统

### Ledger（工具执行账本）

`bot/policy/ledger/ledger.go` 是账本入口，追踪所有工具执行事件，记录：
- `readFiles`：当前执行上下文内专用 `read` 成功读取，或 `write` 成功写入的文件集合
- `modifiedFiles`：专用 `write/edit` 工具成功修改的文件集合
- `blockedTools`：被阻止的工具调用
- `toolErrors`：工具执行错误

Ledger 不解析 shell 命令来推断读取、修改或验证；命令文本只能证明命令被执行，
不能证明其语义或充分性。读取证据不跨 run 恢复；并发 Agent 之间也不共享授权证据。
这条门禁证明“当前执行上下文调用过专用 read”，不声称对外部并发修改提供原子版本保证。

`PreToolUse` 生命周期由主 Agent 与可写子 Agent 执行。每个执行者使用独立授权 ledger，
任何 Agent 的 read 都不能授权另一个 Agent 修改；子 Agent 执行结果另行写入主 run 的共享审计 ledger，
但共享记录不会生成主 Agent 的读取授权。主 policy 的 hooks 不在子 Agent 上复用，避免主 actor
授权状态与子 actor 本地门禁相互污染；子 Agent 只执行每次 run 新建的本地确定性 policy。
失败或被阻断调用不会生成授权证据。

### ResponseGate（响应门控）

`bot/agent/internal/kernel/gate.go`：防止治理内部信号泄漏到模型可见输出。默认最多 2 次重试。

## TUI 组件树

```
Model
├── Header         — provider/model · tokens
├── Splash         — 启动页
├── Messages       — 消息列表 + Scrollbar
├── Suggestions    — 命令补全 + 分级选择（model/checkpoint/session/mcp/a2a/connector）
├── Input          — 消息输入框（3 行固定高度，SetPromptFunc 控制换行）
├── ConfirmBar     — 工具操作确认栏
├── QuestionBar    — 多选/文本问题栏
└── runtimeEvents  — runtime 事件订阅
```

命令菜单沿用命令注册链路：命令所属模块向 `command.Parser` 注册命令说明与动态有限候选，`protocol.CommandMenu` 经 standard adapter/runtime 投影给所有交互端。查询 `/` 或 `$` 得到根菜单，查询完整命令得到下一级菜单；`CommandCatalog` 仅由根菜单派生，用于旧 HTTP 客户端兼容，不再保存第二份命令列表。

TUI 和 GUI 直接渲染菜单；Telegram 渲染 inline keyboard 并同步平台原生命令列表，飞书渲染交互卡片，QQ 等文本渠道渲染编号选择。`interaction/connect.CommandMenus` 只保存有界、短期的回调 ID 映射，完整命令不会进入外部平台回调。所有叶子选择最终仍作为普通命令提交给 Runtime，不绕过命令解析、权限、session 或 checkpoint。自由文本参数不会强制菜单化；runtime 注册单个 `/im` 命令，`/im connect` 和 `/im disconnect` 根据渠道状态生成后续选项。

## 模块职责

| 模块 | 位置 | 职责 |
|------|------|------|
| Runtime 控制层 | `runtime/` | 交互层统一入口：Runtime + 核心 run 协议 + 可选能力 + HTTP API |
| 共享契约 | `protocol/` | Bot 与 runtime 共享的数据类型。模型提供方、图像模型、工作区和 Jev 的配置字段维护在 `protocol/settings.go` |
| Runtime DTO | `runtime/api/`、`runtime/protocol.go` | 前者定义交互层可读写的设置视图和派生模型信息，后者定义事件、上下文、会话和扩展数据 |
| 展示格式 | `interaction/interaction.go` | TUI、Connector 等交互端共享的工具摘要 |
| Bot 底座 | `bot/core/` | Agent 能力装配、领域操作与生命周期，不感知 UI/runtime |
| 标准适配 | `runtime/standard/` | Bot 领域协议 → runtime 能力与 UI DTO |
| Agent 循环 | `bot/agent/` | Reason→Execute→Feedback，中断，重试 |
| 治理系统 | `bot/policy/` | Policy：确定性 hook + ledger |
| 工具账本 | `bot/policy/ledger/` | 专用工具事实追踪（读/写/阻止/错误） |
| 推理格式 | `bot/agent/model.go` | LLM 响应分类 + GarbledToolCall 检测 |
| 工具策略 | `bot/policy/` | 确定性工具前后决策、事件收集、hook 注入 |
| 子 Agent | `bot/agent/subagent/` | 通用独立循环，coder/explore profile + task-scoped skills + 自定义角色 |
| 子槽位 | `bot/agent/slots.go` | 子任务身份预留与执行颜色槽位 |
| LLM 网关 | `bot/provider/` | OpenAI/Anthropic 双协议，统一接口 |
| 工具系统 | `bot/extension/tool/` | Registry + builtin 实现 + runtime 执行编排 |
| 工具注册 | `bot/extension/tool/builtin/catalog/` | Toolbox 内置工具组装与关闭 |
| 工具执行 | `bot/extension/tool/runtime/runner/` | 执行引擎（单工具/批量/预览/权限） |
| 文件系统工具 | `bot/extension/tool/builtin/filesystem/` | read/write/edit/list/tree/glob/grep |
| Shell/Process 工具 | `bot/extension/tool/builtin/shell/` | Shell 执行、托管进程与风险分级 |
| Web 工具 | `bot/extension/tool/builtin/web/` | web_search/web_fetch/web_extract/html2md |

`web_fetch` 只做直抓：本地校验目标 URL（拒绝私网/回环/非 http(s)）→ `fetchPageDirect` → `html2md`，
**不接触任何第三方**。它的客户端刻意忽略代理环境变量，并用加固 DialContext 逐 IP 校验、固定目标地址。

`web_extract` 才用托管抽取：对用户 URL 做同样的本地校验，再把包含 scheme 的完整 URL 追加到 `defuddleBaseURL`
（默认 `defuddle.md`，12s 超时、1MB 上限）取回正文 Markdown；非 200、空正文、返回 HTML 或传输错误都
回退到与 `web_fetch` 相同的自抓链路。抽取跳的目的地是常量 host（用户 URL 只作为已校验的 path），因此
允许走环境代理（`HTTPS_PROXY`/`http_proxy` 等），加固 DialContext 仅对用户配置的那个代理地址放行；
回退那一跳与 `web_fetch` 一致：忽略代理、拒绝私网。是否把 URL 交给第三方由 Agent 选择工具决定，
不再有全局开关。
| 媒体工具 | `bot/extension/tool/builtin/media/` | image_gen、image_understand |
| 任务工具 | `bot/extension/tool/builtin/task/`, `bot/extension/tool/builtin/todo/` | sub-agent task 与 todo_create / todo_update |
| 代码索引工具 | `bot/extension/tool/builtin/index/` | 代码索引（条件注册） |
| 上下文管理 | `bot/contextmgr/` | Build 管线 + 可配置摘要压缩 + token 估算 |
| Project Memory | `bot/contextmgr/memory/` | 项目 Memory 文件加载与 prompt 注入 |
| 角色包 | `bot/extension/roles/` | 用户与项目发现、v2 清单解析 |
| MCP 客户端 | `bot/extension/mcp/` | JSON-RPC 2.0 |
| Skill 系统 | `bot/extension/skill/` | manager + 管理快照 + YAML 技能加载 |
| Hook 系统 | `bot/policy/` | 事件驱动（17 种触发点）+ 声明式（plugin/） |
| 内置 Hook | `bot/policy/builtin/` | 修改前强制读取 + 乱码熔断 |
| 声明式 Hook | `bot/policy/plugin/` | JSON 配置驱动 Hook |
| 命令系统 | `bot/command/` | 斜杠命令解析 |
| 文件回滚 | `bot/checkpoint/` | 用户消息锚点、write/edit 写前快照、最近 100 个消息恢复点与 `/rewind` |
| 诊断日志 | `logger/` | 项目文件日志（时间戳 + subagent 标签） |
| Session 持久化 | `bot/session/` | Manager、Snapshot 与 JSON 存取 |
| TUI | `interaction/tui/` | Bubble Tea v2 组件化 |
| Connector | `interaction/connect/` | Telegram 等外部 IM 接入 |

### 索引维护命令

`bot/command/index.go` 注册 `/index [status|rebuild]`，从工具注册表取得工作区已有的 `IndexTool`，复用其生命周期。命令不允许在任务执行中运行。IndexTool 的操作锁使维护、查询和关闭互斥；重建先停止 watcher 并关闭数据库，备份旧库及 WAL/SHM 后创建新的 Manager。每个 Manager 持有操作系统共享锁，重建必须获得跨进程独占锁；独占锁覆盖备份与新库初始化，成功后转为共享锁。额外的重建门锁保护 Windows 上不能原子完成的锁降级；锁文件不删除。其他实例仍使用旧库时重建明确报忙，禁止移动活跃数据库。初始化或锁降级失败时，在独占锁保护下隔离失败的新库并恢复旧库；资源关闭失败则不移动数据库，也不提前释放租约。状态统计来自 SQLite，最近成功同步时间通过 `index_metadata` 持久化，在初始化同步和成功增量同步后更新。无项目根目录、初始化失败与 watcher 不可用分别报告，不将不可用伪装成空索引。Watcher 状态区分 running、degraded 和 stopped，并保留最近错误。

### 子 Agent 模型装配

Profile 的可选 `model` 引用 完整模型引用（`服务名/模型名或别名`）；`agent_profiles` 展示显式覆盖值。`bot/core/bot_subagent.go` 使用主 Agent 装配时的配置快照，在创建执行记录前严格解析模型名称，为每次任务创建独立客户端，并设置对应的上下文窗口和推理契约。省略时使用主对话模型；`compaction_model` 仅用于独立的压缩客户端，其窗口通过 `RunConfig.CompactionWindow` 传入上下文管理器。任务恢复重新解析当前 Profile；历史快照不覆盖当前模型限制。Profile 工具边界不受模型选择影响。

### Shell 域名受限出口

Shell 的可选 `outbound_domains` 从 config、权限声明、工具参数、预审批到持久化 grant 全链路保留 nil/空集合区别。命中多个域声明时取交集。原生后端以独立网络命名空间、逐调用 Unix 出口代理及 seccomp 约束强制执行；空集合也要求原生隔离。`NetworkIsolationError` 不触发 Landlock/host 降级。协议审批上下文和各端审批卡展示域集合；v3 权限文件使用 `net.outbound` 和显式的 `outbound_domains` 记录授权范围。实现边界、资源清理和验收命令见 [Shell 网络域名限制](../developers/NETWORK_EGRESS.md)。

### 审批事实观察

runner 的 `SetPermissionObserver` 只输出独立 JSON 快照，不返回权限决定。实际审批回调统一在 executeOne 中包装，覆盖工作区、命令和能力升级；规则拒绝在决定发生处单独记录。`agent/internal/toolpolicy.ObservePermissions` 将通知投影到 PermissionRequest/PermissionDenied，主 Agent 和子 Agent 各自装配 Actor ID；子 Agent 使用父级 Policy 观察，保持本地 guard 与执行器授权边界。协议点能力不允许 reject/stop，Observe 丢弃控制输出，观察者异常不改变审批结果。

### 一次性命令执行

`cmd/tui` 和 `cmd/headless` 共用 `headless.ParseArgs` 与 `RunStdio`。`-p`/`--print`/`exec` 的 text/json 输出由 `headless/once.go` 适配，内部复用同一个 `Serve` 生命周期和可靠事件归并，只保留最终 result。显式 stream-json 仍走原双向协议；一次性运行遇到人工交互时拒绝并终止。可选输出 Schema 在建立 Runtime 前编译，提示模型后本地验证最终 JSON；使用 `santhosh-tekuri/jsonschema/v6`，禁止外部引用，开启 format 断言，不使用供应商原生响应约束。CLI 把执行、配置和取消错误映射到稳定退出码，所有诊断走 stderr。

### 子 Agent 文件隔离

`bot/worktree` 管理显式开启的 worktree 生命周期，`bot/core/bot_subagent.go` 负责与 durable task、独立 toolbox 和权限配置接线。session 只持久化 isolation；工作副本身份由独立 manifest 保存，恢复及管理操作校验当前仓库归属和固定路径。创建前写 manifest，失败现场可通过显式 discard 回收。每个任务持有跨进程锁，清理保留锁文件和 removed 标记；同一 Git common directory 的结果应用另有跨进程互斥锁。

工作副本从 HEAD 创建，管理 Git 禁用 hooks/filters/外部协议，先 no-checkout 再在目标配置上下文内 checkout，避免条件 include 激活宿主命令。isolated RunConfig 不继承或回并父级文件缓存、快照及 rewind，只共享按 actor 命名的输出存储。Shell、LSP、索引和进程实例独立，实时审批模式继承父级，权限路径锚点重绑子目录。结果需显式 diff/apply/remove，冲突不自动解决。

### 会话分支

`/fork` 经既有 idle 命令生命周期执行。`bot/core/bot_session_fork.go` 先保存活动上下文，再调用 `session.Manager.Fork` 建立独立快照，最后复用恢复流程切换；运行时沿用 session-changed 事件刷新历史。分支用 `forked_from` 和 `forked_at_seq` 记录来源，不依赖源会话生存。

`bot/session/fork.go` 为新 ID 预留目录，复制完整 transcript 和压缩后的活动上下文，清除源 history handle、检查点、ledger 和累计调用用量。图片及工具输出只从对应会话拥有的目录通过 `os.Root` 读取普通文件，独立复制后同步替换结构化路径与摘要、记忆、消息中的引用；外部文件引用沿用其原生命周期。复制或落盘失败时不激活分支并清理半成品；切换失败时保留已保存分支并明确报告 ID。

不复制子任务、worktree、后台进程或临时 workspace roots；切换成功后清空工具文件缓存和内容快照。项目配置及审批规则仍按当前配置恢复，工作区文件共享，文件 rewind 从新分支的新检查点开始。

# 架构边界与状态所有权

[English](ARCHITECTURE_BOUNDARIES.en.md)

`protocol` 只定义中立的值和事件。Bot 与 Agent 不依赖 Runtime 或交互端。Runtime 核心只依赖 Runner 和显式服务组，由 `runtime/standard` 和 `runtime/agentrunner` 接入领域实现。传输层负责校验输入和投影事件。`go test ./internal/architecture` 检查本地导入链及非当前平台文件。[模块入口](ARCHITECTURE.md)

## 运行、会话与配置

- 一个应用的交互端共用一个 Runtime。运行锁覆盖回调绑定与恢复，模型和工具继承构造者与调用者中较早的截止时间。steer 只替换当前尝试，取消后不能启动后续尝试。`ExecutionIdentity` 用于观测；run、task、attempt 各自由所属层分配，不能从身份推导权限。
- `ApplySessionSettings` 在同一 mutation 锁内拍快照、应用设置，失败则回滚；回滚错误与原错误一并返回。配置保存先克隆调用方数据，写同目录私有临时文件、同步并关闭后 rename；持久切模型先保存，再替换内存配置和 Agent。
- 会话管理器返回并接收快照副本。v4 在跨进程锁内比对 revision、追加 transcript 并提交清单，冲突返回 `session.ErrSessionConflict`。`MutationCommitted()` 区分提交前失败和提交后收尾失败；已提交时发布真实绑定和错误。恢复用量替换累计值并重置轮次基线。
- IM 配置通过 `connect.FileStore` 在文件锁内比较渠道 `_revision`。同一渠道的旧快照必须重读，其他渠道可独立写入。后台任务单独保存执行、通知和验收状态。[子任务交接](../developers/AGENT_HARNESS.md) · [A2A 生命周期](A2A.md)

## 模型上下文、采样与压缩

共享 provider 通过单次 `RequestOptions` 覆盖输出或推理参数，每次物理请求分配独立 call ID。主、子 Agent 与压缩共用 `llm.ReadStream`。迟到的正常结束不能覆盖截断或拒答。文本 delta 属于预览，确认消息按 ID 替换，撤回后仍需交付真实终态。

`PrepareRequest` 和自动压缩共用压力门限。有压力时先尝试无需模型的产物检查点，再尝试摘要及最终预算预检。无压力时保持前缀。延迟结果按整批净增量验证后提交。摘要提交前保存清单和活动槽；失败保留原活动上下文。取消后的尾部用量最多再等 250 ms。

压缩保留当前用户轮次和工具配对。旧 Archive、旧消息依时序装箱；超大记录按字符边界拆分并标记原文摘要。最多 8 批、8 次物理模型调用（含空回复重试）。各批都须返回完整非空的 `<summary>`，全部通过后在锁内核对 revision 与候选上下文预算。取消、并发输入、超窗或格式错误均不提交，但实际调用仍计量。

## 文件与进程

读写依据按执行者、工作区、文件版本隔离。改现有文件前须有本执行者的有效读取；已删除文件须重读确认缺失后才能重建。回退先核对全批目标及所在目录，失败报告实际修改。Shell、外部编辑器和 MCP 有独立副作用。目录观察、产物路径或其他 Agent 的读取不能授权写入。

托管进程由注册表持有。wait/watch 等待输出或退出事件，调用取消只结束等待。已知退出码、等待超时、观察失败和进程状态未知分别记录。关闭与显式 stop 由进程所有者处理。

## 执行凭证与引用

执行器为实际物理调用创建凭证。权限、模式或预派发取消另记 non-execution。预览、拒绝、终止补齐不能制造成功凭证。传输事件携带交付快照，原始 transcript 持有正式记录。运行完成时分别报告执行、历史保存和录制的结果；`evidence_incomplete` 表示记录缺口，不能据此重放操作。

任务、技能、产物与近期凭证只向模型投影有界引用。`evidence` 查执行记录，`context_refs` 按原始序号查已接纳技能和 OutputStore 产物。查询时重验作用域和当前读取权限。技能 ready 表示宿主完整接纳正文，deferred、failed、incomplete 或缺失元数据不得当作 ready。查询结果不证明模型读懂内容、测试通过或文件未变。[工具查询](../developers/TOOL_GUIDE.md)

检查 Policy、Profile 和 Skill 加载失败时，保留来源、字段及原因，区分有效、可选缺失与无效条目。回归测试通过真实入口覆盖并发、旧记录、取消、存储失败和部分提交；适配器使用既有事件与公开 DTO。

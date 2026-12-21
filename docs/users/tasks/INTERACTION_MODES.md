# 选择工作模式

[English](INTERACTION_MODES.en.md)

| 模式 | 适用场景 | 谁执行 |
| --- | --- | --- |
| Standard | 日常开发、排查、实现。 | 主 Agent 可直接使用工具，也可委派任务。 |
| Plan | 调查现状、比较方案、拟定验收步骤。 | 主 Agent 使用允许的只读工具，不能运行 shell、修改文件或委派。 |
| Super Agent | 协调后台工作，也可直接回答已知文件中的问题。 | 主 Agent 可用 `read`、`edit` 和 `write` 在当前工作区整合改动、解决冲突。在支持原生沙箱的 Linux 上，主 Agent 可用 `shell` 在当前工作区直接跑离线只读测试。实现、搜索、独立验证和需要写文件或联网的命令交给执行者。明确要求委派时按要求委派。 |

在 TUI 空闲时按 Ctrl+O 或输入 `/mode`，也可直接输入 `/mode standard`、`/mode plan` 或 `/mode super-agent`。新会话默认 Standard，恢复和分叉会话沿用原模式。`/plan <任务>` 仅影响一轮；持久 Plan 模式下，确认方案后仍需显式切换才能实现。

模式与模型、审批分别设置。Full 仍遵守模式的工具限制和显式拒绝规则。前台运行或等待交互时不能切换；后台执行时可在前台空闲后切换，任务仍归原会话和角色。回到原角色和 Super Agent 模式即可验收。旧会话模式无法识别时，先选择受支持的模式。

Super Agent 将新输入作为独立需求。Esc 只停止前台轮次。追加指示、查看结果、重试验收和停止后台任务见[任务指南](TASK_GUIDE.md)。工具绑定、依赖与交接协议见[工作模式实现](../../developers/INTERACTION_MODES.md)。

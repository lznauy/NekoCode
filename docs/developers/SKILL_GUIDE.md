# 编写技能

[English](SKILL_GUIDE.en.md)

在 `.nekocode/skills/change-review/SKILL.md` 中写入触发条件和工作步骤。一个技能占一个目录，`name` 用作调用标识，`description` 供模型判断是否需要加载正文。

```markdown
---
name: change-review
description: 用户要求审查一组代码改动时使用。
---

阅读改动和直接调用方。每项发现列出位置、触发条件和影响。记录已做的验证与尚未核实的结论。
```

运行 `/workspace reload`，在新会话输入 `$change-review` 和审查范围，再用 `/skills` 查看生效路径和错误。刷新后，已进入历史的旧正文仍会保留。共享技能可复制到用户技能目录；包内技能在角色清单引用 `self/change-review`。[安装与覆盖顺序](../users/configuration/EXTENSIONS_GUIDE.md)

## 加载与权限

- `context` 可省略或设 `inline`。`disable-model-invocation: true` 只允许用户手动加载；模型目录、`task.skills` 和角色预加载会排除它。`context: fork`、`allowed-tools`、`agent`、`max_steps`、`context_window` 会导致加载失败，即使值为空。
- 将长清单、模板放进 `references/`、`templates/`，在正文说明何时读取。运行时提供辅助文件路径，脚本不会自行执行。输出写入工作区。超出加载预算会报错，缩短正文或文件列表后重试。
- 角色清单中 `use: project/change-review` 可配 `load: always` 或 `on_demand`。执行权限、步数和工具由[角色](AGENT_GUIDE.md)控制；确定性的事件检查用 [Hook](HOOK_GUIDE.md)。

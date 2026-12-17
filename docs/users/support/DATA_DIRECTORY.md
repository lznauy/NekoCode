# 本机数据目录

[English](DATA_DIRECTORY.en.md)

用户数据位于 `~/.nekocode/`。项目配置读取启动目录中的 `NEKOCODE.md` 和 `.nekocode/`。索引会向上查找项目标记，从子目录启动时，两者可能使用不同的根。路径函数见 [internal/fs](../../../internal/fs/fs.go)。

## 用户级目录

| 路径 | 内容与清理影响 |
| --- | --- |
| `config.json`、`.mcp.json`、`.a2a.json`、`connect.json` | 模型与权限配置、共享 MCP、远端 Agent、聊天平台连接。`skills/`、`roles/` 和 `memory.md` 保存个人扩展及长期记忆。 |
| `sessions/<id>/` | `session.json` 引用当前 `messages.0.json` 或 `messages.1.json`。`transcript.jsonl` 保存完整对话，`transcript.idx` 可重建。清理清单、消息槽或历史会丢失会话数据。 |
| `sessions/<id>/runs/` | 每轮的事件、耗时、工具统计和 token 用量。记录有保留期限，删除后无法从对话重建。 |
| `role-results/`、`a2a/`、`background.json` | 位于所属会话内，分别保存角色工具输出、远端引用和结果、后台任务与验收状态。 |
| `checkpoints/` | 各轮文件快照及 `.auth-key` 签名密钥，恢复时必须成套保留。 |
| `tmp/images/`、`worktrees/` | 原图可能仍被历史引用；工作树可能含未应用的修改。清理前检查。 |
| `credentials/mcp/`、`permissions/` | 删除凭据后要重新登录。持久授权按项目绝对路径哈希存放。`locks/` 还保存待恢复的配置写入。 |
| `exports/`、`logs/`、`sandbox/` | 对话可重新导出；删除日志会失去诊断历史；沙箱目录可重建。 |

## 项目级目录

项目的 `.nekocode/` 保存 `roles/`、`skills/`、`.mcp.json` 和自动生成的 `index.db`。团队可共享角色与技能。MCP 环境变量可能含凭据，共享时提交脱敏示例，由使用者复制为 `.mcp.json`。索引通过 `/index rebuild` 重建。

## 子任务会话

`sessions/<parent-id>/subagents/<task-id>/` 保存子任务清单、消息槽、对话、每轮 attempt 及结果。`observation.json` 是可重建的摘要缓存，`.active.lock` 防止重复执行。工具输出只能按已提交的引用读取。恢复或备份见[会话指南](../daily/SESSION_GUIDE.md)。

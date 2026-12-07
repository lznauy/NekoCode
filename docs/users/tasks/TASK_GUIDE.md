# 待办、子任务与工作树

[English](TASK_GUIDE.en.md)

## 用待办清单跟踪进度

按 Alt+P 或输入 `/todos` 查看当前角色的清单。完成项记录结果，受阻或取消项记录原因。按顺序执行的清单一次推进当前项；建表时设 `sequential: false` 可一起更新独立项。切换模式或重启后，可用原 `plan_id` 继续。

例如，请 Agent「把修改和测试列成清单」。工具调用先用 `todo_create` 建表，再用 `todo_update` 按步骤编号提交结果：

```json
{"titles":["Update configuration","Verify installation"],"sequential":true}
```

```json
{"updates":[{"step":1,"status":"completed","result":"Configuration validated"}]}
```

## 查看子任务

按 Ctrl+G 或输入 `/tasks`。用方向键选任务，Enter 查看概览，`[` / `]` 切换轮次，p 查看工具调用，/ 搜索输出，e 导出到新文件。a 切换当前或全部会话，d 确认删除。活动任务、正在验收或仍被下游使用的记录不能删除。删除记录保留文件改动、工作树和已消耗的用量。

Tab 切换到 Shell 进程，Enter 查看最近输出，End 跟随，s 请求停止，p 跳到发起轮次。缺少退出记录显示「状态未知」。`/background [id]` 显示状态、未读指示、验收次数和用量。

| 操作 | 命令 |
| --- | --- |
| 排队追加指示（下一轮模型请求前接收）或停止单项 | `/task-add <id> <text>`、`/task-stop <id>`；浮层中按 + 或 x。 |
| 重试失败的验收，保留原执行结果 | `/task-review <id>` 或概览中的 v。 |
| 搜索或导出各轮工具输出 | `/task-find <id> [--after=N] <text>`、`/task-export <id> <new-file>`。 |
| 查排队需求、恢复未开始的需求或丢弃记录 | `/inbox`、`/demand-resume <id>`、`/demand-discard <id>`。 |
| 停止会话的协调、后台任务、队列和后续自动验收 | `/tasks-stop`，确认前核对列表。已完成的修改保留。 |

## 批量派发与继续任务

Standard 每批支持 1–100 个独立项，输出路径各不相同。默认并发 8 项，可设 `max_concurrent_subagents`。批次取消后已写文件保留。重启后重提尚未启动的 Standard 项；Super Agent 中断的任务先检查实际改动再继续。用任务 ID 和原角色恢复；`attempt_id` 只标识一轮执行。

## 工作树

用 `/worktree list --all` 查任务归属，在原会话运行 `/worktree diff <id>` 审查修改，再用 `/worktree apply <id>` 应用。冲突会保留工作副本。共享工作区里遇到版本冲突时，重新读取文件再编辑。

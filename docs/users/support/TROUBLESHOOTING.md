# 按现象排查

[English](TROUBLESHOOTING.en.md)

先记录版本、入口、项目目录、会话或运行 ID，以及第一条错误。用同一目录中的最小输入复现，再逐项启用模型、工具或扩展。分享日志前删除密钥、授权头和私人对话。

| 现象 | 下一步 |
| --- | --- |
| 模型调用失败 | 先发纯文本，检查当前模型、`base_url`、协议、凭据、额度和服务端错误。手改主配置后重启。[模型配置](../configuration/CONFIGURATION_GUIDE.md) |
| 找不到扩展 | `/skills` 查解析错误，`/mcp` 查服务连接，`/workspace reload` 重载。用 `role inspect <id> --as main` 或 `--as delegated` 核对角色。改主角色清单后重启。[扩展](../configuration/EXTENSIONS_GUIDE.md) |
| 工具被拒或等待 | 检查模式、审批卡和 Hook。修改前由当前执行者重读文件。Headless 宿主保持 stdin 打开并回复控制请求。用 `/tasks` 区分排队和执行中，重试前检查已产生的副作用。 |
| Shell 域名限制下断网 | 核对精确域名及重定向目标。`required network isolation unavailable` 表示所需隔离未建立。[出站限制与支持范围](../../developers/NETWORK_EGRESS.md) |
| 历史或回退失败 | 核对 v4 会话、同一备份的活动槽和清单、原 `checkpoints/.auth-key`。先备份现场，再恢复。[会话恢复](../daily/SESSION_GUIDE.md) |

用 `run_id` 关联工具开始、完成、取消或失败记录。Hook 诊断可运行 `rg 'hook_audit|hook_command|hook_resolved' ~/.nekocode/logs/`。提交问题时附上预期与实际结果、最短复现和已尝试的步骤。[支持渠道](../../policy/SUPPORT.zh-CN.md) · [私下报告安全问题](../../policy/SECURITY.zh-CN.md)

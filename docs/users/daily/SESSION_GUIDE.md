# 会话恢复、回退与备份

[English](SESSION_GUIDE.en.md)

## 恢复或分叉会话

从原项目目录运行 `/sessions [id]`。若会话属于其他项目，顶部提示栏会显示目标目录，按 `Ctrl+Y` 可直接复制 `cd` 命令。在列表按 r 编辑标签（最多 80 个字符），按 d 确认删除。`/new` 新建会话。v4 会话按保存的绝对 `cwd` 恢复；迁移项目时先在副本上核对路径与版本。v3 会话可用离线导出读取公开对话。

空闲时用 `/fork` 分叉非空会话。新会话复制对话、活动上下文、技能及会话自有的图片和输出，用量重新计数。两边共享项目文件。子任务、进程、临时授权、工作树和文件检查点各自独立。

## 查看用量与压缩上下文

`/context` 显示用量及缓存命中率，`/compact` 将模型当前上下文替换为摘要，保留完整历史。压缩前先备份当前清单和活动消息槽；恢复时从同一备份还原这两份文件，保留原 `transcript.jsonl`。

## 回退检查点

停止正在写入的任务，保留仍需使用的当前改动，再从菜单选择目标或输入 `/rewind <checkpoint-id>`。直接发送无参数命令可能应用默认目标。回退校验 v2 签名、文件摘要及目标版本；外部修改或无法核实的旧记录需要人工核对。要恢复同一已删除目录中的多轮改动，首次就选最终目标。

回退只覆盖已记录的文件操作。Shell、远端请求、数据库等可能已产生副作用。对话追加回退事件，后续编辑需重新读取。若报告部分成功，核对文件后再操作。

## 导出与备份

用 `/export` 导出对话，默认路径为 `~/.nekocode/exports/nekocode-context.json`。多次导出请分别命名。离线读取用 `nekocode-headless session export SESSION_ID > conversation.json`。要能恢复，请先关闭应用，私下备份整个用户目录，并另存项目工作区（包括未跟踪文件）。在 Linux 或 macOS 上可运行：

```bash
set -eu
umask 077
backup_dir="$HOME/nekocode-backups"
mkdir -p "$backup_dir"
backup_file="$backup_dir/nekocode-$(date +%Y%m%d-%H%M%S).tar.gz"
tar -czf "$backup_file" -C "$HOME" .nekocode
tar -tzf "$backup_file" > /dev/null
printf 'Backup: %s\n' "$backup_file"
```

离线导出只读 v3/v4 已提交的用户和助手正文，保留序号，不包含原始工具输出或内部推理。若命令非零退出，应将该次导出视为不完整。

恢复时先在临时目录解压并检查可信归档。保留现有用户目录，再将备份放回原路径。用兼容版本检查会话、角色、凭据和授权后再清理旧目录。[目录与删除影响](../support/DATA_DIRECTORY.md)

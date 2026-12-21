# 对话与快捷键

[English](CONVERSATION_GUIDE.en.md)

## 输入与队列

| 按键 | 操作 |
| --- | --- |
| Enter、Ctrl+J / Alt+Enter | 发送、换行。Standard 运行中发送会补充当前任务，Super Agent 会接收为新需求。 |
| Tab、Shift+Tab | 运行中将草稿加入后续队列，或暂停派发并管理队列。空闲时正向或反向选择候选。 |
| Esc、Ctrl+C | Esc 停止前台任务或返回上级菜单。Ctrl+C 清空输入，输入为空时退出。 |
| ↑ / ↓、空格、Enter | 浏览历史或菜单，勾选答案并提交。审批时用 y / n 确认或拒绝。 |
| PgUp / PgDown、End | 滚动记录或回到最新消息。面板按 c 复制。 |
| Alt+T、Ctrl+G、Alt+P、Ctrl+O | 打开轮次历史、子任务面板、待办清单、工作模式选择。 |
| Ctrl+Y | 复制顶部提示栏中的路径、授权链接或跨项目会话的 `cd` 命令。 |

队列管理中按 Enter 编辑、Ctrl+S 保存、Delete 移除，Ctrl+Z 撤销移除。Esc 恢复派发。切换会话或退出会清空 TUI 队列。权限、模式、语言切换及轻量控制命令（如 `/sessions`、`/model`、`/effort`）的单行反馈直接显示在输入框顶部分隔线提示位。输入 `/help` 查看命令，输入前缀筛选。常用入口有 `/model`、`/effort`、`/permission`、`/context` 和 `/workspace`。[任务与后台操作](../tasks/TASK_GUIDE.md)

## 图片与公式

粘贴截图的按键和限制见[图片指南](IMAGES.md)。行内公式用 `$…$` 或 `\(…\)`，独立公式用 `$$…$$` 或 `\[…\]`。在 Markdown 代码中保留 LaTeX 原文。

## 查找和读取网页

`web_search` 默认使用 Exa 公共 MCP。配置 `EXA_API_KEY` 或 `TAVILY_API_KEY` 可用 `domains` 限定 1–20 个域名及其子域名。`provider=auto` 可在服务不可用或限流时切换，并说明来源。指定服务或域名时会保留相应约束。

用 `web_fetch` 读来源页。公开页面需要正文提取时用 `web_extract`，它依次尝试 Jina Reader、Defuddle 和直接抓取。请勿提交私密或带凭证的链接。`keywords` 按空格分隔，忽略大小写，匹配任一字面关键词。`maxChars` 默认 12000，可设 256–30000。筛选或截断时可用 `read` 按行查看会话中保存的全文。

## 核对输入文件是否保持原样

在首条消息中单独写一行 `Preserve files: a.json, b.json`，也可写「保留原件：a.json、b.json」。主 Agent 在开始和交付前比较文件摘要。路径相对于主工作区，每个普通文件限 16 MiB。需要审批、禁止读取或为符号链接的路径会标为无法校验。校验失败时允许修正一次，仍有差异会列出路径。恢复原件需要备份。

# NekoCode

<p align="center">
  <b>你的猫娘 AI 编程助手 &nbsp;·&nbsp; MIT 开源 &nbsp;·&nbsp; 一个文件就能跑</b>
</p>

<p align="center">
  <sub>顺手的终端交互 · 缓存复用省成本 · 并行子任务 · 长会话恢复 · 按需扩展</sub>
</p>

<p align="center">
  <a href="README.md">English</a> · <b>简体中文</b>
</p>

<p align="center">
  <img src="docs/images/demo.gif" width="90%" alt="NekoCode 演示">
</p>

<details>
<summary>查看更多界面截图（6 张）</summary>
<br>
<table width="100%" align="center">
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/tui-conversation.png" width="480" alt="TUI 对话与工具执行界面"><br>
      <sub>对话与工具执行</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/tui-subtasks.png" width="480" alt="TUI 子任务进程界面"><br>
      <sub>子任务中心与进程</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/tui-history.png" width="480" alt="TUI 轮次历史界面"><br>
      <sub>轮次历史（Alt+T）</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/tui-approval.png" width="480" alt="TUI 命令审批界面"><br>
      <sub>命令与权限审批</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/tui-question.png" width="480" alt="TUI 交互式提问界面"><br>
      <sub>交互式提问</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/nekocode-tui.png" width="480" alt="TUI 欢迎界面"><br>
      <sub>欢迎界面</sub>
    </td>
  </tr>
</table>
</details>

---

NekoCode 是一个开源的 **AI 编程工作台**：单个可执行文件开箱即用，支持在终端、编辑器、IM 或自有应用中阅读代码、修改文件、运行验证，并将大任务拆分给多个子 Agent 并行推进。

## 核心特性

- **清晰克制的终端交互**：流式回答、Markdown 与 LaTeX 渲染、命令补全、就地审批与提问；回复后自动折叠连续 Shell / 常规失败工具与子任务汇总，按 `Alt+T` 看轮次详情、`Ctrl+G` 看子任务与进程、`Alt+P` 看待办。
- **并行子 Agent 与隔离工作树**：支持独立工具范围与上下文的并发子任务、排队、续跑与工作树三方合并，过程、用量和补丁差异均可审阅。
- **围绕高缓存命中设计**：稳定指令、冻结技能目录与固定 MCP 代理工具保持请求前缀稳定，易变状态放在尾部；`/context` 展示整场与最近一轮的缓存命中率与异常归因。
- **内置代码索引与长会话控制**：内置 tree-sitter + SQLite 索引（Go / JS / TS / Python / Rust），增量更新符号与调用关系；历史按索引分页落盘，大工具输出走文件引用，支持 `/compact`、`/sessions`、`/fork` 和检查点 `/rewind`。
- **内置沙箱与权限控制**：Shell 默认在 `workspace-write` 沙箱运行（Linux 优先内置 user namespace + 挂载隔离，不可用时降级 Landlock 并兼容 `/nix/store`），网络访问与额外写目录按命令审批授予。
- **开放扩展与统一底座**：通过 `NEKOCODE.md`、Skill、MCP、`role.yaml` 角色包与 Go Hook 按需扩展；支持 OpenAI / Anthropic 协议模型、网页调研、图片理解/生成与 A2A 协作。

## 使用方式

| 场景 | 入口 | 说明 |
| --- | --- | --- |
| 终端开发 | `nekocode-tui` | 完整键盘交互、流式输出、任务中心与审批 |
| 编辑器集成 | `nekocode-tui --acp` | ACP v1（stdio），见 [ACP 指南](docs/developers/ACP.md) |
| 脚本与子进程 | `nekocode-tui --headless` / `-p ... --output-format stream-json` | `nekocode-headless/2` NDJSON 协议，见 [Headless](adapter/headless/README.md) · [协议契约](docs/developers/STREAM_JSON.md) |
| IM 远程协作 | Telegram / 飞书 / QQ / 企业微信 | 审批、提问、任务进度与 `deliver` 文件回传，见 [接入指南](docs/users/integrations/CONNECTION_GUIDE.md) |
| 自有应用 / A2A | Runtime Go API / `cmd/daemon`（`-a2a`） | HTTP/SSE 与 A2A 1.0，见 [Runtime](docs/developers/RUNTIME_APP_GUIDE.md) · [HTTP API](docs/developers/RUNTIME_HTTP_API.zh-CN.md) · [A2A](docs/users/integrations/A2A_GUIDE.md) |
| 桌面端 | `nekocode-desktop` | 独立项目，通过 Headless 协议接入 |

## 快速开始

### 1. 安装

```bash
curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/lznauy/NekoCode/master/scripts/install.sh | sh
```

> 自动识别 Linux / macOS 与架构安装到 `~/.local/bin`，并使用 `SHA256SUMS` 校验。Windows 请通过 [WSL](https://learn.microsoft.com/windows/wsl/install) 运行。

<details>
<summary>手动下载或源码编译（Go 1.26.12+，推荐 Go 1.27.5）</summary>

从 [Releases 页面](https://github.com/lznauy/NekoCode/releases) 下载二进制，或从源码编译：

```bash
git clone https://github.com/lznauy/NekoCode.git
cd NekoCode
go build -o nekocode-tui ./cmd/nekocode
```

</details>

### 2. 配置模型

```bash
mkdir -p ~/.nekocode
cat > ~/.nekocode/config.json << 'EOF'
{
  "active": "deepseek/deepseek-v4-flash",
  "providers": [
    {
      "name": "deepseek",
      "base_url": "https://api.deepseek.com/v1",
      "api_key": "sk-你的Key写这里",
      "protocol": "openai",
      "models": ["deepseek-v4-flash"]
    }
  ]
}
EOF
```

### 3. 启动

```bash
nekocode-tui
```

首次启动默认英文，输入 `/language zh` 切换简体中文。常用命令：`/plan` 先审方案、`/goal` 设定会话目标与自动验收、`/tasks` 查看子任务、`/sessions` 恢复会话、`/compact` 压缩上下文、`/rewind` 回退文件改动、`/context` 查看用量与缓存。

在仓库根目录运行 `nekocode-tui --role examples/subagent-demo/reviewer/role.yaml` 可体验只读审查角色示例（见 [审查员示例](examples/subagent-demo/README.md)）。

## 文档导航

完整入口见 [文档目录](docs/README.md)：

| 读者 | 推荐阅读 |
| --- | --- |
| 使用者 | [快速上手](docs/users/USER_GUIDE.md) · [对话与快捷键](docs/users/daily/CONVERSATION_GUIDE.md) · [会话与回退](docs/users/daily/SESSION_GUIDE.md) · [任务与工作树](docs/users/tasks/TASK_GUIDE.md) · [故障排查](docs/users/support/TROUBLESHOOTING.md) · [更新日志](docs/users/releases/CHANGELOG.md) |
| 扩展作者 | [技能](docs/developers/SKILL_GUIDE.md) · [角色包](docs/developers/AGENT_GUIDE.md) · [Hook](docs/developers/HOOK_GUIDE.md) |
| 二次开发者 | [工具开发](docs/developers/TOOL_GUIDE.md) · [Runtime 应用](docs/developers/RUNTIME_APP_GUIDE.md) · [HTTP API](docs/developers/RUNTIME_HTTP_API.zh-CN.md) · [Headless 接入](adapter/headless/README.md) |
| 维护者 | [架构总览](docs/maintainers/ARCHITECTURE.md) · [架构边界](docs/maintainers/ARCHITECTURE_BOUNDARIES.md) · [CI/CD](docs/maintainers/CI_CD.md) · [发布清单](docs/maintainers/RELEASING.zh-CN.md) |

## 当前边界

- Release 提供 Linux / macOS 的 amd64 与 arm64 二进制；项目持续迭代中，尚未经过大规模生产验证。
- 检查点仅覆盖受支持写入链路记录的文件，不包含 Shell 副作用或外部服务回滚；数据位置见 [数据目录](docs/users/support/DATA_DIRECTORY.md)，图片能力见 [图片支持](docs/users/daily/IMAGES.md)。

## 开源与社区

[贡献指南](docs/policy/CONTRIBUTING.md) · [行为准则](docs/policy/CODE_OF_CONDUCT.zh-CN.md) · [项目治理](docs/policy/GOVERNANCE.zh-CN.md) · [安全策略](docs/policy/SECURITY.zh-CN.md) · [支持范围](docs/policy/SUPPORT.zh-CN.md) · [MIT License](LICENSE)

## Star 趋势

<a href="https://www.star-history.com/?repos=lznauy%2FNekoCode&type=date&legend=top-left">
 <picture>
   <source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/lznauy/NekoCode/star-history/assets/star-history/star-history-dark.svg" />
   <source media="(prefers-color-scheme: light)" srcset="https://raw.githubusercontent.com/lznauy/NekoCode/star-history/assets/star-history/star-history-light.svg" />
   <img alt="NekoCode Star 趋势图" src="https://raw.githubusercontent.com/lznauy/NekoCode/star-history/assets/star-history/star-history-light.svg" />
 </picture>
</a>

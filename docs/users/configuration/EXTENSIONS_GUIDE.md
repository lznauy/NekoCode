# 技能、角色与 MCP 服务

[返回用户指南](../USER_GUIDE.md#按模块查功能)

选用扩展时，先确定要改变什么。

| 需求 | 选择 | 入口 |
| --- | --- | --- |
| 反复执行一套步骤，例如按团队格式写提交说明 | 技能（Skill） | [使用和安装技能](#技能) |
| 让只读审查者接手对话，或限定受托任务的工具 | 角色 | [选择角色与续聊](#角色) |
| 从外部服务获取数据或调用工具 | MCP 服务 | [配置与授权](#mcp-服务) |

## 技能

### 使用技能

输入 `$技能名` 可手动调用，例如 `$commit 修复登录问题`。允许自动调用的技能也可以由 Agent 根据描述选择。

NekoCode 内置以下工程工作流，平时可自动触发，也可以手动指定：

| 技能 | 用途 |
|---|---|
| `$hunt` | 先复现和验证假设，再定位或修复报错、失败测试与异常行为 |
| `$think` | 在编码前调研架构、明确取舍并提交方案等待确认 |
| `$check` | 对照目标审查实际 diff、运行验证，并复核较大或高风险改动 |
| `$skill-creator` | 创建、检查或更新自定义技能 |

### 安装技能

编写、调试和分享自己的技能，见 [自定义 Skill 指南](../../developers/SKILL_GUIDE.md)。

技能就是一个包含 `SKILL.md` 文件的目录，放在以下任一位置即可被发现：

- 项目级：`<项目目录>/.nekocode/skills/<技能名>/SKILL.md`（只在这个项目生效）
- 用户级：`~/.nekocode/skills/<技能名>/SKILL.md`（所有项目生效）

同名技能按「项目 → 用户 → 内置」的顺序选择，优先级最高的完整定义生效。技能列表在启动时加载，正文按需注入对话。修改后执行 `/workspace reload` 刷新。

`SKILL.md` 的写法：

```markdown
---
name: commit
description: 按团队规范生成提交信息。当用户要求提交代码、写 commit 时使用。
---

你是一个提交信息助手。请遵循以下规范：
1. 第一行不超过 50 字……
2. ……
```

`name` 和 `description` 必填。在描述里写清触发条件。要创建新技能，可以输入 `$skill-creator`。

### 查看加载状态

输入 `/skills` 查看可用技能与加载错误。标记 `manual-only` 的技能需要用户通过 `$技能名` 或技能选择入口手动加载；模型不能自行调用，也不能给子 Agent 预加载。配置不支持的执行字段时，该技能不会生效，列表会显示文件路径和原因。

## 角色

用 `nekocode-tui role list` 查看内置、用户和项目角色。用 `nekocode-tui --role coder` 启动编码会话，用 `nekocode-tui --role explore` 启动只读探索会话。有同名自定义角色时，用 `builtin/coder` 或 `builtin/explore` 指定内置角色。

用户角色放在 `~/.nekocode/roles/<id>/role.yaml`，项目角色放在 `.nekocode/roles/<id>/role.yaml`。角色通过 YAML 选择工具、Skill 和 MCP 方法。主 Agent 可以用 `nekocode-tui --role project/<id>` 启动；默认 Standard 模式的主 Agent 可将任务委托给同一个角色 ID。角色可用能力、依赖检查和换角色恢复会话的例子见[角色指南](../../developers/AGENT_GUIDE.md)。

### 换角色续聊

要用只读角色接着审查已有对话，可在原项目目录依次运行：

```sh
nekocode-tui role inspect builtin/explore --as main
nekocode-tui --role builtin/explore
```

启动后输入 `/sessions`，选中原会话。新角色可以接续公开问答，使用自己的指令、Skill 和工具。先前角色的原始工具输出、历史图片和私有工作流留在原记录中。待办按角色及配置版本分别保存，切回原角色及版本可继续原计划。要在派发前检查某个角色是否适合委托，可将 `role inspect` 的参数改为 `--as delegated`。检查在本机完成，MCP 方法在实际启用角色时核验。

### 给角色绑定服务

以 `dev-tools` 为例，先决定哪些会话需要这项服务，再选择配置位置。

| 谁需要这个 MCP | 服务定义的位置 | 角色中的引用 |
| --- | --- | --- |
| 只有携带它的角色 | 与该角色的 `role.yaml` 同目录的 `.mcp.json` | `self/dev-tools` |
| 本项目的默认会话，以及显式选用它的角色 | `<项目>/.nekocode/.mcp.json` | `project/dev-tools` |
| 多个项目的默认会话，以及显式选用它的角色 | `~/.nekocode/.mcp.json` | `user/dev-tools` |

角色使用项目或包内的 stdio 服务时，交互委托可在首次启动时确认程序与参数。作为主角色启动前，用 `role mcp-approve` 查看并核对启动指纹，再保存授权。角色声明的 HTTP 服务需要 OAuth 时，用 `role mcp-login` 和完整服务来源登录。用户服务与项目服务分别保存账号。[授权命令示例](../../developers/AGENT_GUIDE.md)

如果三个角色各自携带 `dev-tools`，每份角色清单都可以写 `use: self/dev-tools`，再用 `tools` 列出自己需要的方法。包内可执行文件可用 `./bin/<文件名>` 引用。当同名服务只在角色包内定义时，默认会话的 `/mcp` 里不会出现它。[完整配置示例](../../developers/AGENT_GUIDE.md)

## MCP 服务

MCP（Model Context Protocol）可以为 AI 接入外部工具和数据源。跨项目使用的服务配置在 `~/.nekocode/.mcp.json` 中，顶层字段为 `mcpServers`。例如，下面的配置提供一个本地文件服务。

```json
{
  "mcpServers": {
    "filesystem": {
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-filesystem", "/tmp"],
      "enabled": true
    }
  }
}
```

- 本地服务使用启动命令 `command`，可以带 `args`（参数）和 `env`（环境变量）；远程服务使用 `url`，两者不能同时指定
- `enabled` 设为 `false` 可临时停用而不删除配置
- 支持 stdio（本地进程）和 Streamable HTTP（远程服务）；远程服务支持通用 OAuth 授权
- 默认会话可在任务间执行 `/workspace reload` 刷新定义。在 TUI 的 `/mcp` 菜单中选中一行，按 Enter 执行启停，状态在当前行更新，也可输入 `/mcp enable <服务名>` 或 `/mcp disable <服务名>`。若其他窗口更换了同名服务或配置来源，请重载后重新打开菜单
- 模型通过统一的 `capability` 工具使用 MCP 服务（先 `list` 看可用工具，再 `call` 调用）；服务上下线不会改变模型的工具列表，缓存更稳定
- 权限规则按真实工具名书写（如 `mcp__fs__read_file`)，裸工具名即可，不需要 `(...)` 修饰符

### 在项目中定义或覆盖服务

项目 MCP 文件使用 `mcpServers` 字段，例如：

```json
{
  "mcpServers": {
    "project-tools": {
      "command": "node",
      "args": ["tools/mcp-server.js"],
      "env": { "MODE": "development" }
    },
    "global-server-to-disable": {
      "enabled": false
    }
  }
}
```

项目 MCP 与 `~/.nekocode/.mcp.json` 中的全局 MCP 按名称合并。同名时使用完整的项目定义。两级独立文件中省略 `enabled` 表示启用，项目条目的 `enabled: false` 会屏蔽同名全局服务。

MCP 子进程默认以项目根目录为工作目录；可用 `cwd` 指定绝对路径或相对项目根目录的路径。带路径的相对 `command` 基于该子进程工作目录解析，裸命令名使用 `PATH`，`args` 原样传递。远程 MCP 可配置 `headers`（如 `{"Authorization": "Bearer <token>"}`），每个发往该 MCP 端点的请求都会携带；Hop-by-hop 头（`Host`、`Content-Length`、`Connection` 等）不可手动设置。用户级和项目级 MCP 清单均限 1 MiB，空列表写作 `{"mcpServers": {}}`。

项目 MCP 覆盖连接提供的同名 MCP 时保留原定义，删除覆盖项并刷新后会恢复原服务；连接已撤销的定义不会恢复。管理界面将被其他来源覆盖的 MCP 标记为 `shadowed`，不会将实际运行服务的状态或工具数量归给被覆盖项。

每次项目重载会重试处于错误状态的 MCP，包括显式刷新、新建和恢复会话。正常运行或正在启动的配置 MCP 会保留；单纯打开管理界面或读取状态不会触发重试，也没有后台循环重试。

### 远程 MCP 与 OAuth

在 GUI 的「MCP 服务」中选择「远程 URL」，填写 MCP 地址，点击「保存并授权」。需要授权时会打开本机浏览器；完成登录和授权后，NekoCode 接收回调、保存凭据并自动连接、加载工具。不需要授权的远程服务可以直接连接。

全局和项目的 `.mcp.json` 都可以用下面的格式声明远程服务。

```json
{
  "mcpServers": {
    "documents": {
      "url": "https://example.com/mcp",
      "enabled": true
    }
  }
}
```

TUI 中使用 `/mcp-login documents` 启动后台授权，命令立即返回，授权链接生成后通过系统消息送达；`/mcp` 查看状态和浏览器未打开时的备用链接；`/mcp-cancel documents` 取消等待，`/mcp-logout documents` 删除本机登录凭据。GUI 提供对应操作。手动编辑配置后可执行 `/workspace reload`，GUI 保存时会应用配置。

OAuth 使用授权服务器发现、Authorization Code + PKCE（S256）和一次性 state 校验。支持动态客户端注册；高级设置也可填写 `oauth_client_id`（预注册客户端）、`oauth_client_secret`（机密客户端，如 GitHub 这类不支持动态注册的服务商要求在 token 端点出示 secret）或 `oauth_client_metadata_url`（已发布的 HTTPS 客户端元数据文档）。NekoCode 不替服务商创建预注册应用，也不代为托管客户端元数据文档。

回调默认监听随机的本机端口，路径为 `/oauth/callback`。若预注册客户端要求固定回调地址，设置 `oauth_callback_port`，并在服务商登记 `http://127.0.0.1:端口/oauth/callback`。浏览器与 NekoCode 必须在同一台机器；本版不提供远程部署的公网回调或 Device Code 登录。授权等待最多 5 分钟。

凭据保存在 `~/.nekocode/credentials/mcp/`，按服务名、工作目录、服务 URL 和客户端配置隔离，不写入项目配置或发送给模型。凭据文件以 `0600` 权限写入私有目录（普通文件存储，并非系统钥匙串加密）。应用重启后会恢复凭据，在请求需要时自动刷新并保存轮换后的 refresh token。服务未签发 refresh token、撤销授权或刷新凭据失效时，需要重新授权；临时网络错误可重试。后台连接不会自行打开浏览器。

远程 MCP 默认使用 HTTPS，本机回环 IP（如 `127.0.0.1`）也可使用 HTTP。连接 `http://mcp.lan:3000/mcp` 等地址时，在该服务的 `url` 旁添加 `"allow_insecure_http": true`，或在 GUI 勾选「允许此服务使用明文 HTTP」。此设置也适用于公网地址。工具参数、结果和自定义请求头会以明文传输。OAuth 仍要求 HTTPS 或本机回环 IP。

退出登录会清除本机凭据。要撤销账号侧的应用授权，请到服务商处操作。

# 使用技能、角色与 MCP

[English](EXTENSIONS_GUIDE.en.md)

## 技能

用 `$技能名` 调用工作流，`/skills` 查看可用技能和加载错误。内置 `hunt` 用于排错，`think` 用于设计，`check` 用于审查，`skill-creator` 用于编写技能。将技能目录放进项目或用户的 `.nekocode/skills/`，再运行 `/workspace reload`。同名时项目优先于用户，用户优先于内置。`manual-only` 需要用户显式调用。[编写 SKILL.md](../../developers/SKILL_GUIDE.md)

## 角色

`nekocode-tui role list` 列出完整 ID。用 `nekocode-tui --role builtin/explore` 启动只读探索，或用 `builtin/coder` 编码。换角色续聊时，在原项目以新角色启动，再用 `/sessions` 打开原会话。新角色接收公开问答，使用自己的工具和技能。原始工具输出、历史图片及角色待办按角色和版本隔离。[编写角色与检查依赖](../../developers/AGENT_GUIDE.md)

## MCP 服务

将下面的定义写入 `~/.nekocode/.mcp.json`（用户）或项目的 `.nekocode/.mcp.json`。同名时完整项目定义优先，`enabled: false` 屏蔽同名用户服务。角色包旁的 `.mcp.json` 只供显式选用该服务的角色使用。

```json
{"mcpServers":{"documents":{"url":"https://example.com/mcp"}}}
```

本地 stdio 服务用 `command`、`args`、`env` 和可选 `cwd`，默认从项目根目录启动。远程 Streamable HTTP 服务用 `url` 和可选 `headers`。配置文件最多 1 MiB，空配置写 `{"mcpServers":{}}`。远程默认 HTTPS，非回环 HTTP 需显式 `allow_insecure_http`，流量将以明文传输。

模型可用 `capability(action=list, query="关键词")` 搜索当前可见且就绪的工具。多个词必须全部命中服务名、工具名或描述，最多返回 12 项。唯一命中时会在大小预算内附带参数 schema；缺少 schema 时仍可用 `inspect` 获取。省略 `query` 可列出完整目录。

### 远程 MCP 与 OAuth

在 `/mcp` 中查看、启停服务，重载后重试连接错误。用 `/mcp-login documents` 授权，`/mcp-cancel documents` 取消等待，`/mcp-logout documents` 删除本机凭据。OAuth 使用 PKCE，浏览器须与 NekoCode 同机，回调路径为 `/oauth/callback`，等待限 5 分钟。预注册客户端可设 `oauth_client_id`、`oauth_client_secret`、`oauth_callback_port` 或 `oauth_client_metadata_url`。凭据按服务和来源隔离，存于用户私有目录。

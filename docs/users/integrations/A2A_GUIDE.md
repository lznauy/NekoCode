# 通过 A2A 与远端 Agent 协作

[English](A2A_GUIDE.en.md)

## 调用外部 Agent

默认角色在 `~/.nekocode/.a2a.json` 中按别名配置远端。`base_url` 与完整 `card_url` 二选一。v2 具名角色的 `a2a.skills` 用于公布入站能力，尚不能出站派单。

```json
{"agents":{"reviewer":{"base_url":"https://review.example.com","bearer_token_env":"REVIEW_TOKEN"}}}
```

1. 在 TUI 输入 `/a2a reload`，再用 `/a2a check reviewer` 检查名片、接口和认证。`/a2a setup` 显示配置位置和示例。无效或重名配置会停用外部 Agent，修正后重载。用 `/a2a enable reviewer` 或 `/a2a disable reviewer` 保存启停设置。
2. 在 Standard 中要求 reviewer 审查指定内容。远端有自己的工作区，派单时附上必要上下文。用 `a2a_agents` 查看技能和输入格式。`a2a_task` 接受 `text`、`data` 对象或 `data_json`、以及 `file`（URL 或 Base64），合计限 1 MiB。`wait_for_completion` 可请求等待结果。
3. 用返回的 `ref` 查状态、回复或取消。带 `context_ref` 可在同一远端对话派新任务。`/a2a tasks` 列出当前会话和角色最近 20 个引用，`/a2a status <ref>` 可读取已存终态（每份最多 8 MiB）。等待授权时走远端指定渠道，再由用户确认；发送后断线先用消息 ID 核对，避免重复执行。

客户端按名片顺序选择兼容的 HTTP+JSON、JSON-RPC 或 gRPC 接口。发现默认匿名，受保护的名片使用单独的 `card_auth`。任务凭据仅发往同源端点。可用 `api_key_env` 和 `api_key_header`，也可在 `tls` 和 `card_auth.tls` 分别设置 `ca_file`、成对的 `cert_file` / `key_file`。相对路径基于配置目录。引用绑定地址与凭据配置；在同一环境变量中轮换令牌可继续使用旧引用。

`bearer_token`、`api_key` 可直接填密钥，配置文件会以明文保存。使用对应 `_env` 字段时，在进程启动前设置环境变量，JSON 里只填变量名。停用别名会阻止新远端请求，已受理任务仍可执行。配置地址或凭据来源变更后，先核对目标再用新引用。

## 本地启用接收端

先[配置模型](../USER_GUIDE.md)。从源码仓库运行以下命令。服务使用启动目录作为工作区，`-role` 可指定角色清单。

```sh
export NEKOCODE_DAEMON_TOKEN='replace-with-a-strong-token'
go run ./cmd/daemon -a2a -addr 127.0.0.1:8765
```

从另一终端访问 `http://127.0.0.1:8765/.well-known/agent-card.json` 验证服务。反向代理时用 `-a2a-url https://agent.example.com/a2a` 指定公布地址，转发名片及 `/a2a/`，保留认证头、版本头和请求正文，关闭 SSE 缓冲。非回环监听必须配置 token。daemon 重启后旧 Task 和 Context 映射失效。[请求与交互协议](../../developers/A2A.md)

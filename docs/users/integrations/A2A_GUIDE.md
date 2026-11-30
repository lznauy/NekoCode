# 通过 A2A 与其他 Agent 协作

> **主要读者：** 启动和部署 NekoCode 的使用者。编写客户端见 [A2A 接入协议](../../developers/A2A.md)，修改服务实现见 [A2A 维护说明](../../maintainers/A2A.md)。

NekoCode daemon 可以作为 A2A 1.0 HTTP+JSON 服务，接收其他 Agent 发来的编码或研究任务。A2A 默认关闭，启动时传入 `-a2a` 才会开放协议端点和 Agent Card。

## 让 NekoCode 调用外部 Agent

在调用方的 `~/.nekocode/.a2a.json` 定义远端 Agent。正常启动 NekoCode 即可派单，启动参数 `-a2a` 用于开放接收端。默认会话在各项目间共享这份用户配置。v2 角色尚未开放出站 A2A；角色的 `a2a.skills` 用于接收端公开名片。

```json
{
  "agents": {
    "reviewer": {
      "description": "审查代码变更，返回问题清单",
      "enabled": true,
      "base_url": "http://reviewer.intra:8080",
      "allow_insecure_http": true
    },
    "research": {
      "card_url": "https://research.example.com/.well-known/agent-card.json",
      "bearer_token": "replace-with-your-token"
    }
  }
}
```

**如果服务商给了你一串密钥，并要求使用 `Authorization: Bearer …`，就把上例中 `bearer_token` 的值换成实际密钥。** NekoCode 会自动加上 `Bearer ` 前缀。保存后运行 `/a2a reload`，无需设置环境变量或执行 `export`。

| 服务商要求的请求头 | 直接填实际密钥 | 从环境变量读取时，只填变量名 |
| --- | --- | --- |
| `Authorization: Bearer …` | `"bearer_token": "replace-with-your-token"` | `"bearer_token_env": "RESEARCH_A2A_TOKEN"` |
| `X-API-Key` 等 API Key 请求头 | `"api_key": "replace-with-your-key"` | `"api_key_env": "RESEARCH_API_KEY"` |

每组凭证只选表中的一个字段。直接填写的密钥会以明文保存在 `~/.nekocode/.a2a.json`。使用 `_env` 字段时，请在启动客户端前设置对应的环境变量，JSON 里只写变量名，省略 `$`。

每个 Agent 的 `enabled` 默认为 `true`。打开 `/a2a` 后，每个 Agent 占一行。已启用行的第一个操作是「停用」，第二个是「检查」。已停用的行提供「启用」。终端用 ↑↓ 选 Agent、←→ 选操作、Enter 执行。启停成功后，菜单在当前行更新状态，可继续操作下一项。图形界面可直接点击按钮。用键盘时，刚输入 `/a2a` 并看到 Agent 行后，按 Enter 聚焦第一个操作，用方向键选择，按 Enter 执行，按 Esc 返回输入框。

在聊天客户端，点击行内按钮，或回复该操作前的序号。序号对应你在这个聊天里最后打开的菜单和当前页。翻页后请使用新卡片。切换 NekoCode 会话后，请在新会话重新打开 `/a2a`，查看该会话的任务。手输的 A2A 命令也绑定接收时的会话。如果提交前另一个客户端切换了会话，确认目标会话后再发送一次。

菜单按钮绑定打开时看到的 Agent。重载配置后，如果同一别名改指其他服务或换了凭证配置，点击旧按钮或执行先前排队的菜单操作会提示重新打开 `/a2a`。修改描述或其他 Agent 的配置后，原按钮仍可用。

每个对象中的配置字段只能出现一次，同一别名也只能定义一次。重载发现重复项会指出键名，启停操作会保留原文件，方便手动修正。

新的任务和对话引用保存发现地址的摘要，恢复时会校验包括查询参数在内的完整地址。旧引用保留原先记录的地址。任务和对话引用也会校验派单时使用的凭据配置。在同一环境变量中轮换令牌后，原引用仍可使用。直接填写密钥时，更换密钥会使原引用无法继续用于远端请求。如果改用另一个凭据变量，需恢复原配置才能继续使用该引用。缺少凭据绑定字段（`credential_binding`）或该字段为空的旧引用无法恢复。`/a2a tasks` 会跳过这类任务记录，直接使用旧引用查询任务或续接对话会返回错误。

也可以运行 `/a2a disable reviewer` 或 `/a2a enable reviewer`。启停设置会保存并立即生效。手动编辑 JSON 后运行 `/a2a reload`，其他已启动的客户端也需重载。如果配置文件的软链接改指另一个文件，或同名 Agent 的地址、凭证配置已更换，请按提示重载，再打开菜单核对目标。停用后，模型的可用列表会隐藏它，新的连接检查、派单、查询、回复和取消请求也会被阻止。远端已接收的任务可继续执行，本地引用保留，重新启用后即可查询。

1. 标准部署只需填写服务根地址 `base_url`，例如 `https://review.example.com`，客户端自动读取 `/.well-known/agent-card.json`。自定义路径使用完整的 `card_url`。每个 Agent 只填其中一个字段。免认证服务只需地址。OAuth2 服务可使用已取得且具备所需权限的 Bearer 访问令牌。客户端识别 `X-API-Key`、`Api-Key`、`Apikey`、`X-Goog-Api-Key`、`Ocp-Apim-Subscription-Key` 和 `X-Auth-Token`；需要指定其他请求头或在多个候选中选择时，填写与 Card 一致的 `api_key_header`。
2. 在 TUI 或 GUI 中输入 `/a2a` 打开菜单，选择「配置示例」「重新加载配置」，或在目标 Agent 的行内选择「检查」。在文本客户端也可输入 `/a2a setup` 查看路径和示例、`/a2a reload` 读取配置。`/a2a check reviewer` 检查 Card、协议接口和本地认证配置，不发送任务。对端公布认证扩展卡且配置了任务凭证时，检查会先用该凭证读取扩展卡。配置无效时，菜单会显示错误，所有外部 Agent 暂停使用。修正文件后运行 `/a2a reload` 恢复。删除文件并重载可停用所有外部 Agent。
3. 在 Standard 模式的对话中输入「把当前 git diff 发给 reviewer 审查，汇总它返回的问题」。主 Agent 用 `a2a_agents()` 查看本机已启用的别名，使用 `a2a_agents(agent="reviewer")` 读取远端技能 ID、示例和输入输出格式，再通过 `a2a_task` 派单。对端有独立的工作区，需要的上下文应包含在派发文本里。
4. 对端可以直接返回消息，也可以返回任务。工具返回本地 `ref` 后，用 `status` 查询、`cancel` 申请取消。`reply` 获取当前待答问题或审批，在原会话向用户询问并发送实际答案。同一会话的多个本地客户端同时回复同一任务时，仅第一个客户端会打开答复表单。远端 NekoCode 的结构化审批和问题携带其原始 interactionId；普通第三方文本追问使用标准的任务和上下文 ID。
5. 恢复会话后，输入 `/a2a tasks` 查看最近保存的 20 个任务，按时间从新到旧排列。选择一项或输入 `/a2a status <ref>` 获取远端状态、文本和结构化 JSON 结果摘要。模型也可以通过 `a2a_task(action=list)` 找回引用。打开列表只读取本机记录。遇到损坏记录时，菜单会显示跳过的数量，其他任务仍可查看。TUI 内查询远端状态需等待当前本地运行结束。A2A 任务和对话引用绑定发起角色及其配置版本。换角色后，列表、查询、回复、取消和续接对话都只接受当前角色的记录。任务引用保存在所属会话目录的 `a2a/`，包含远端身份和任务 ID，可在客户端重启后使用。客户端会在会话目录保存已收到的终态、状态消息、产物和历史末尾属于该任务的 Agent 答复，每条结果上限为 8 MiB。后续查询会标明「本地已保存的终态」，即使对端只实现派单也能查看。运行中的任务和无法读取的本地结果仍会查询远端。若终态结果保存失败，工具会提示保留本次返回内容。若远端已受理但本机保存引用失败，错误信息会给出消息 ID 和可显示的远端标识，供在服务端核对。发送后断线可能表示任务已经被接收，客户端不会自动重新派发。

出站支持 **A2A 1.0** 的 HTTP+JSON、JSON-RPC 和 gRPC，可派发文本、JSON 对象和文件并轮询结果。gRPC 使用 Card 公布的服务地址；仅有 `host:port` 时沿用 Card 的 HTTP 或 HTTPS 设置。新任务按 Agent Card 的顺序选取第一个符合连接策略的兼容接口，已有任务继续使用派发时的接口。`/a2a check <别名>` 显示选中的协议和端点。客户端只会向与配置的 Card 同源的任务端点发送凭证。默认匿名读取 Card。若发现地址本身需要凭证，在该 Agent 下配置 `"card_auth": {"bearer_token_env": "RESEARCH_CARD_TOKEN"}`。在 `card_auth` 里同样可以直接填写 `bearer_token` 或 `api_key`，也支持 `api_key_env`。使用 API Key 时可配置 `api_key_header`（默认 `X-API-Key`）。这组凭证只用于读取指定的 Card URL，任务凭证仍由外层字段配置。服务重定向不会自动跟随。

技能查询结果中的 `source` 表示卡片来源。首次发现的卡片标为 `discovery`。如果对端声明支持认证扩展卡，且已配置任务凭证或客户端证书，NekoCode 会通过所选协议读取扩展卡，结果标为 `extended`。派单用扩展卡校验输入格式，并重新检查任务端点和鉴权要求。凭证被拒时，技能查询会返回初始卡片和原因，派单会在发送任务前报错。对端明确回复未提供扩展卡时，仍可使用初始卡片派单。

外部任务进入 `AUTH_REQUIRED` 时，用 `status` 查看远端的授权说明，并在服务约定的渠道完成授权。部分 Agent 会自动继续，可用原 `ref` 查询进度。如果需要向原任务确认或拒绝授权，调用 `a2a_task(action="reply", ref="…")` 后由用户选择。客户端只发送选择对应的文字，令牌和密码留在授权渠道。用户操作期间若任务已恢复或结束，工具直接返回最新状态。

### 客户端证书与私有 CA

使用双向 TLS（mTLS）的服务可分别指定发现和任务连接的证书。下面的 Card 使用私有 CA 验证服务端，任务接口还要求 NekoCode 提供客户端证书。

```json
{
  "agents": {
    "research": {
      "base_url": "https://research.example.com",
      "card_auth": { "tls": { "ca_file": "certs/org-ca.pem" } },
      "tls": {
        "ca_file": "certs/org-ca.pem",
        "cert_file": "certs/client-chain.pem",
        "key_file": "certs/client-key.pem"
      }
    }
  }
}
```

如果读取 Card 也需要客户端证书，在 `card_auth.tls` 中填写对应的 `cert_file` 和 `key_file`。这两个字段成对使用，文件为 PEM 格式。相对路径从 `.a2a.json` 所在的数据目录解析。省略 `ca_file` 时使用系统信任库；填写时，该连接只信任指定的 CA 集合。任务证书仅用于与 Card 同源的 TLS 端点，可与 Bearer 或 API Key 组合。使用客户端证书的 HTTP 连接支持直接连接或 HTTP CONNECT 代理；当前无法为 HTTPS 代理单独指定 TLS 身份。

### 在同一对话里继续提问

当远端返回带有 `contextId` 的直接消息或任务时，`a2a_task` 会返回本地 `context_ref`。下一次向同一别名派单时传入该引用，就可以沿用对端的对话上下文。已有任务的 `ref` 也可用作 `context_ref`，此时新消息会通过 `referenceTaskIds` 关联原任务。两种引用均可在恢复原本地会话后使用。

```json
{"action":"send","agent":"research","context_ref":"<上次返回的引用>","text":"根据刚才的结果，解释第二项。"}
```

如果追问时对方返回了另一个 `contextId`，说明它已经应答，并可能已经执行请求。NekoCode 会报告这次发送的消息 ID，保留原会话引用，并阻止主 Agent 在本轮继续向该别名派单，即使去掉 `context_ref` 也一样。仍可查询已有任务。若你确认要另开对话，可在下一轮明确要求重新派单。

如果发送后断线、回执无法识别，或已受理任务的本地引用保存失败，本轮也会停止向该别名派单，以免重复执行。可用发送消息 ID 向对端核实。对端明确拒绝输入时，可在同一轮修正后再发。

若远端任务正在等待用户回答，则调用 `{"action":"reply","ref":"<任务引用>"}`。客户端优先展示状态消息中的问题；当问题只在历史中出现时，读取最近一条消息并在提交答案前再次核对。

### 等待远端任务完成

在 Agent 配置中设置 `"wait_for_completion": true`，客户端会在首次派单或回复时请求等待结果。对端返回运行中的任务时，可继续用原 `ref` 查询。

等待结果仍受请求超时限制。已经受理的任务若随后返回 `Task not found`，客户端会保留本地引用，并提示最终结果未知。

需要结构化输入的 Agent 可使用 `a2a_task` 的 `data` 参数。它接受一个 JSON 对象，字段由目标 Agent 定义。下面使用 A-du 的 `get_adu_rules` 技能，假设已将 `https://a-du.homes` 配置为别名 `adu`。

```json
{
  "action": "send",
  "agent": "adu",
  "data": {"skill": "get_adu_rules", "arguments": {"jurisdiction": "Long Beach"}}
}
```

A2A 1.0 的结构化数据也可以是数组、数值、布尔值、字符串或 `null`。在工具参数里用 `data_json` 提供序列化后的 JSON，例如 `"data_json": "[1,2,3]"` 或 `"data_json": "null"`。客户端会解析后发送相应的 JSON 值。它与 `data` 二选一。

派单至少提供文本、结构化数据或文件中的一项，可同时发送。文件可填写 HTTP(S) 引用，例如 `"file": {"url": "https://example.org/map.png", "media_type": "image/png", "filename": "map.png"}`，也可用 `base64` 替换 `url` 直接发送内容。客户端将 URL 原样转交给对端。文本、序列化后的 JSON、文件内容（或 URL）及文件名和媒体类型合计上限为 1 MiB。任务状态会显示返回文件的 URL 或内嵌文件的名称和字节数。

首次派单会核对 Agent Card 的 `defaultInputModes` 和各技能的 `inputModes`。在文本与结构化输入之间选择时，如果所有技能都只声明 `text/plain`，用 `text`；如果都只声明 `application/json`，用 `data`。显式设置的文件媒体类型也要符合该声明。格式冲突时，工具在本地提示应使用哪个参数。卡片未声明输入格式或各技能的声明不一致时，按目标技能的说明选择。

要做公网回显测试，可在 `agents` 中添加 `"echo": {"base_url": "https://tasks.a2a-testbed.com"}`，执行 `/a2a reload` 和 `/a2a check echo`，然后在 Standard 模式输入「请让 echo 回显 hello A2A，并查询任务直到完成」。[Task Runner](https://github.com/ravikiran438/a2a-testbed/tree/main/examples/hosted-agents/cloudflare-task-runner) 是第三方公开测试服务。

生产使用 HTTPS。上例的内网 HTTP 适合开发联调，`allow_insecure_http` 按 Agent 生效。默认也允许字面量回环 IP 使用 HTTP，如 `http://127.0.0.1:8765/.well-known/agent-card.json`。如果对端是另一套 NekoCode，按下一节启动接收方，在调用方使用它的 Card 地址和所需 Token。

## 本地启用

先按 [用户指南](../USER_GUIDE.md#接入第一个模型) 配置模型。daemon 读取与 TUI 相同的 `~/.nekocode/config.json`，工作区由启动目录决定。

从源码仓库根目录启动：

```bash
export NEKOCODE_DAEMON_TOKEN='replace-with-a-strong-token'
go run ./cmd/daemon -a2a -addr 127.0.0.1:8765
```

要以专用角色提供服务，在启动命令中加 `-role examples/subagent-demo/reviewer/role.yaml`。名片和实际执行使用同一份角色清单。

需要操作其他项目时，可以先在源码仓库构建 `go build -o nekocode-daemon ./cmd/daemon`，再进入目标项目目录，通过该二进制的绝对路径启动。

在另一个终端验证 Agent Card：

```bash
curl http://127.0.0.1:8765/.well-known/agent-card.json
```

Agent Card 公开，用于描述能力、协议地址和鉴权要求。客户端调用 `/a2a` 下的任务接口时，需要使用配置的 daemon token。完成一次请求的示例见 [发送文本任务](../../developers/A2A.md#发送文本任务)。

如果使用 A2A CLI，先从 Agent Card 发现服务，再按所装版本的帮助配置认证和发送任务。CLI 的参数不由 NekoCode 定义，以该工具的 `help` 输出为准。

## 通过反向代理提供服务

假设客户端访问 `https://agent.example.com`，代理把请求转发到本机 `127.0.0.1:8765`：

```bash
export NEKOCODE_DAEMON_TOKEN='replace-with-a-strong-token'
go run ./cmd/daemon -a2a \
  -addr 127.0.0.1:8765 \
  -a2a-url https://agent.example.com/a2a
```

`-addr` 是监听地址，`-a2a-url` 是写入 Agent Card 的客户端访问地址。未指定后者时，daemon 使用首个本地访问地址加 `/a2a`；通过代理访问时应显式设置。

代理需要转发 `/.well-known/agent-card.json` 和 `/a2a/`，保留 `Authorization`、`A2A-Version` 和请求正文。流式输出及订阅使用 SSE，应关闭响应缓冲，并为长任务设置合适的连接超时。对外服务使用 HTTPS，token 通过请求头传递，不写进 Agent Card 或 URL。

需要直接监听网卡时可改用 `-addr 0.0.0.0:8765`。启用 A2A 后，任何非 loopback 监听地址都必须配置 token；未启用 A2A 时保留原 daemon 的监听行为。

## 任务等待输入时怎么办

任务状态为 `TASK_STATE_INPUT_REQUIRED` 时，查看状态消息中的工具审批或问题，完成回复后任务才会继续。A2A 客户端应使用原 Task ID 和 `interactionId` 回复，避免迟到回复作用于另一个请求，具体格式见 [处理审批和问题](../../developers/A2A.md#处理审批和问题)。

也可以通过 daemon 原有的审批、回答和取消接口处理同一个运行。A2A 会同步后续状态和结果，客户端可以查询或重新订阅任务。

一个 daemon 共享一个 Runtime。A2A 执行期间，其他入口可能因 Runtime 忙而无法启动新运行；任务结束后恢复原活动会话，包括尚未保存为历史的空会话及其工作模式。A2A 暂不支持 Super Agent 模式，已有后台任务时也会拒绝切换到 A2A 会话。任务结束后若有会话清理或恢复告警，客户端仍应展示终态说明。

## 重新对话与重启服务

客户端通过 `contextId` 选择对话上下文。同一 Context 可以继续对话，新对话使用新的 Context；A2A 会拒绝 `/new`、`/fork` 和带参数的 `/sessions`，避免命令改变会话后仍沿用旧映射。普通 TUI、HTTP 等入口的命令行为保留。

daemon 重启后，内存中的 A2A Task 和 Context 映射不会恢复。即使磁盘上仍有 NekoCode 会话，也不能用旧 Task ID 继续审批或订阅；应发起新任务。会话数据的保存和清理见 [数据目录](../support/DATA_DIRECTORY.md) 与 [会话指南](../daily/SESSION_GUIDE.md)。

## 按现象排查

| 现象 | 检查方式 |
| --- | --- |
| Agent Card 或 `/a2a` 返回 404 | 确认启动命令包含 `-a2a`，代理转发了对应路径 |
| Card 能访问，任务请求返回 401 | Card 本来就是公开的；核对调用请求的 Bearer token |
| 启动时报拒绝未认证监听 | 设置 token，或使用字面量 loopback 地址，如 `127.0.0.1:8765` |
| 客户端发现了无法访问的地址 | 核对 Card 中的 URL，设置客户端可访问的 `-a2a-url` |
| 任务没有继续，但连接已经结束 | 检查是否为 `INPUT_REQUIRED`，回复原 Task 后重新查询或订阅 |
| SSE 直到最后才显示结果 | 检查代理缓冲和连接超时；协议错误也可能在 SSE 内容中返回 |
| 提示忙或后台任务活跃 | 等待、完成交互或取消现有运行；A2A 不会绕过共享 Runtime 的运行限制 |
| Super Agent Context 无法继续 | 发送 `/mode standard` 或 `/mode plan` 恢复；A2A 拒绝切换到 Super Agent |
| 重启后旧 Task 查不到 | 使用新任务和新 Context；A2A 映射不跨进程恢复 |

模型、权限和扩展相关问题继续按 [故障排查指南](../support/TROUBLESHOOTING.md) 定位。完整支持范围和请求限制见 [A2A 接入协议](../../developers/A2A.md)。

# IM、脚本与编辑器接入

[返回用户指南](../USER_GUIDE.md#按模块查功能)

在手机上派任务，选择对应聊天平台完成连接。在脚本里运行单次任务、从管道读取输入或在编辑器中对话，直接看[脚本与编辑器接入](#脚本与编辑器接入)。要让两个 Agent 互相派单，见 [A2A 使用指南](A2A_GUIDE.md)。

## 连接 IM 平台

连接后，你可以不在电脑前，通过手机上的 Telegram / 飞书 / QQ / 企业微信给 NekoCode 派任务、收结果、批审批。各平台的凭证都保存在 `~/.nekocode/connect.json`（由命令自动管理，无需手改）。

在 TUI 输入 `/im`，选择「连接或配置渠道」后选平台，可以配对、配置或连接账号。要断开时，在 `/im` 选择「断开渠道」，再选择已初始化的平台。

在任一已连接渠道发送 `/help` 会打开统一命令菜单；发送 `/model`、`/rewind`、`/sessions` 等有限候选命令会继续打开下一级。Telegram 和飞书显示按钮，QQ、企业微信等文本交互显示编号并接受数字回复。菜单 5 分钟未操作会失效。翻页、换会话或在群聊里换人操作时，请由发起人在目标会话重新打开菜单。

如果部署的是 daemon，启动时用 `NEKOCODE_CONNECTORS` 选择渠道，例如 `NEKOCODE_CONNECTORS=telegram,feishu`。可选值为 `telegram`、`feishu`、`qqbot`、`wecom`。即使已有凭据，重启也需明确选择。只运行 HTTP 或 A2A 服务时可设为 `none`。[daemon 配置示例](../../developers/RUNTIME_HTTP_API.md)

### Telegram

1. 在 Telegram 里找 **@BotFather**，发送 `/newbot` 创建一个机器人，得到一串 token（形如 `123456:ABC-DEF...`)
2. 在 NekoCode 里执行：

   ```
   /im connect telegram add <你的token>
   ```

3. 执行 `/im connect telegram pair`，终端会显示一个配对链接和二维码
4. 用手机点开链接（或扫码），自动跳转到你的机器人，点击「开始」即完成绑定

之后直接在 Telegram 里给机器人发消息就能用。Telegram 的 `/` 原生命令列表会从 Runtime 自动同步；动态候选和审批请求以按钮展示。

其他常用命令：

- `/im connect telegram profiles` — 查看已添加的机器人（支持多个）
- `/im connect telegram use <名字>` — 切换当前使用的机器人
- `/im connect telegram unpair` — 解除绑定
- `/im connect telegram status` — 查看连接状态

Telegram 聊天内额外支持：`/status`（查看任务状态）、`/last`（最近一次任务结果）、`/diff`（查看代码改动）。

### 飞书

1. 登录 [飞书开放平台](https://open.feishu.cn)，创建一个企业自建应用，记录 **App ID** 和 **App Secret**
2. 在应用后台启用「机器人」能力，订阅 `im.message.receive_v1` 事件，并开启长连接模式
3. 在 NekoCode 里执行：

   ```
   /im connect feishu add <App ID> <App Secret>
   ```

4. 执行 `/im connect feishu pair`，得到一串配对码
5. 在飞书里**私聊你的机器人**，把配对码发给它，即完成绑定

之后私聊机器人即可派任务。命令候选和审批都会以交互卡片出现，点按钮即可处理；卡片发送失败时自动降级为编号文本。

### QQ 机器人

1. 登录 [QQ 机器人开放平台](https://q.qq.com)，创建机器人，记录 **AppID** 和 **AppSecret**
2. 在 NekoCode 里执行：

   ```
   /im connect qqbot add <AppID> <AppSecret>
   ```

   保存后会自动连接，无需配对。

3. 群聊中 @机器人 或私聊机器人即可使用

如果读取旧配置时提示缺少 `_revision`，可执行 `/im connect qqbot reset` 清除 QQ 渠道的旧凭据和设置，再用 `/im connect qqbot add` 录入凭据。其他渠道的配置会保留。

注意：QQ 机器人的访问控制由平台侧管理（沙箱环境用 `/im connect qqbot sandbox on` 切换），请通过平台后台控制谁能触达你的机器人。

### 企业微信智能机器人

这里使用企业微信的“智能机器人”API 长连接模式，而不是只能推送通知的群机器人 Webhook：

1. 在企业微信管理后台进入「智能机器人」，创建机器人并选择 **API 模式**
2. 连接方式选择 **使用长连接**，记录 **Bot ID** 和 **Secret**
3. 在 NekoCode 里执行：

   ```
   /im connect wecom add <Bot ID> <Secret>
   ```

4. 执行 `/im connect wecom pair`，得到一串配对码
5. 在企业微信中私聊机器人，或在内部群中 @机器人并发送配对码

配对成功后可以发送文本、图片、语音转写文本和通用命令。机器人用 Markdown 或纯文本返回结果、审批和提问。图片结果显示为主机上的文件路径。文件投递和模板卡片暂不支持。[各入口怎样收发图片](../daily/IMAGES.md#各入口怎样收发图片)

长回复会按每条 20 KiB 的上限分条发送，跨条的代码块会自动闭合并续接。企业微信同一个智能机器人同时只能维持一个长连接实例，不要用同一组凭证启动多个 NekoCode 进程。

### IM 聊天内通用命令

各平台在聊天里都支持：

| 命令 | 作用 |
|---|---|
| `/stop` | 停止当前任务 |
| `/approve <id>` | 批准一次操作 |
| `/always <id>` | 批准并永久允许 |
| `/reject <id>` | 拒绝操作 |
| `/answer <内容>` | 回答 AI 的提问 |
| `/dismiss` | 忽略 AI 的提问 |
| `/help` | 显示帮助 |

除命令外，发送的任何文字都会作为任务提交给当前会话。

### 连接与配对问题

先用 `/im connect <平台> status` 查看状态和错误提示；Telegram 确认 token 没复制错，飞书确认已开启长连接模式并订阅了消息事件，企业微信确认创建的是 API 模式智能机器人并选择了长连接。

Telegram、飞书和企业微信的配对码过期时，重新运行 `/im connect <平台> pair`。配对码有效期为 5 分钟。

## 脚本与编辑器接入

配置完成后，可以在项目目录中使用无界面入口：

```bash
# 单次任务，只输出最终答案，完成后退出
nekocode-tui -p "解释这个项目"

# 从管道读取任务，输出一个 JSON 结果对象
printf '解释这个项目' | nekocode-tui exec - --output-format json

# 要求最终答案符合本地 JSON Schema
nekocode-tui exec "汇总代码问题" --output-schema result.schema.json --output-format json

# 宿主通过 stdin/stdout 进行多轮交互
nekocode-tui --headless

# 支持 ACP 的编辑器
nekocode-tui --acp
```

一次性入口 `-p` / `--print` / `exec` 默认输出文本；`--output-format json` 输出单个结果对象，其中 `result` 是最终答案，`session_id` 可用于 `--resume SESSION_ID` 续跑。`nekocode-headless` 独立二进制支持相同参数，无参数时仍启动双向协议。

`--output-schema` 先提示模型按格式回答，再在本地校验最终 JSON；通过后，JSON 结果对象增加 `structured_output`。最终答案不是合法 JSON、包含额外 JSON 值或尾随内容、以及不符合 Schema 时，JSON `result.subtype` 为 `error_output_validation`，退出码为 `1`，不自动重试；运行取消优先报告 `error_cancelled` 和退出码 `130`。启动前的 Schema 文件或编译错误退出码为 `2`，不会启动运行。校验失败不会撤销已经完成的文件修改。Schema 最大 1 MiB，只允许同一文档内引用，输入任务最大 8 MiB。需要人工审批或回答问题时，一次性入口拒绝该请求并终止，沿用已有权限配置；可改用交互模式或配置所需的权限规则。

退出码：成功 `0`，执行失败、步数上限、需要交互或最终格式校验失败 `1`，参数、输入或 Schema 配置错误 `2`，取消 `130`。文本模式失败不输出部分答案，诊断写 stderr；JSON 模式在任务终止后尽可能输出带 `is_error` 和 `errors` 的结果对象，启动前的错误及输出管道不可用时仅以 stderr 和退出码报告。

Headless 使用自有 `nekocode-headless/2` 协议，支持工具审批、提问、会话管理和运行控制。
需要审批或回答问题时，宿主必须保持 stdin 打开并回复控制请求；stdin 关闭后交互自动拒绝。
接入示例见 [Headless 开发指南](../../../headless/README.md)，消息格式见
[Stream JSON 协议](../../developers/STREAM_JSON.md)；编辑器能力与限制见 [ACP 文档](../../developers/ACP.md)。

脚本恢复长连接会话时，使用 `nekocode-tui --headless --resume "$SESSION_ID"`。宿主应先读取 `system/session_bound` 确认会话 ID，再发送第一条任务。如果允许在会话缺失时新建，可加 `--new-if-missing`。版本不兼容、数据损坏或存储暂不可用时，宿主会收到具体错误。[流式恢复示例](../../../headless/README.md#恢复确认)

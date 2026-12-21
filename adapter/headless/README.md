# headless

`headless` 是 NekoCode 的**无界面接入层**：把 NekoCode 的运行时能力（多轮对话、工具执行、
审批、提问、取消）通过一条标准的 **NDJSON over stdio** 双向协议暴露给宿主程序，例如
编辑器插件、CI 脚本、IM/机器人后端或自研客户端。

- 协议版本：`nekocode-headless/2`（NekoCode 自有的双向 NDJSON 协议）。
- 完整线协议契约见 [`docs/developers/STREAM_JSON.md`](../../docs/developers/STREAM_JSON.md)。
- 本 README 面向**接入开发**：怎么起、怎么发、怎么收、怎么处理审批与错误。

> 本包当前是仓库内部包（`module nekocode`），第三方主要应通过**子进程**方式接入；
> Go 侧 `Serve` 接口面向仓库内/嵌入式宿主（见 [Go 嵌入](#go-嵌入)）。

---

## 离线目录

`nekocode-headless role list --json` 输出 `roles` 和按来源或包 ID 索引的 `errors`。每个包提供 `id`、`source`、`description`、`main`、`delegated` 和可选的委托来源限制 `required_role`。宿主只应向用户提供支持相应入口的角色。

`nekocode-headless model list --json` 读取配置，返回 `models` 和默认配置名 `active`。这两个命令均可用 `nekocode-tui` 调用，执行期间无需打开会话。

## 一次性脚本入口

无需实现双向协议即可运行一个任务：

```bash
nekocode-headless exec "解释这个项目"
printf '解释这个项目' | nekocode-headless -p --output-format json
nekocode-headless exec "汇总代码问题" --output-schema result.schema.json --output-format json
nekocode-headless exec --resume SESSION_ID "继续检查"
```

`nekocode-tui` 支持相同参数。参数中没有任务，或任务为 `-` 时，读取 stdin 到 EOF；已有参数任务时不等待 stdin 关闭。`exec` 接受一个完整任务参数，包含空格时需加引号；以 `-` 开头的任务可写成 `exec -- "-任务"`。

默认文本模式输出最终答案并补末尾换行。对于直接处理的斜杠命令（例如 `-p "/hooks active"`），输出命令的回复；`--output-format json` 输出一个 JSON 对象，沿用下文 `result` 帧中的 `result`、`is_error`、`subtype`、`session_id`、`run_id`、`stop_reason` 等字段。单次执行只订阅运行控制、用量和结果事件。工具正文、思考和逐字预览不会作为中间帧写入输出队列，也不会进入 stdout。失败时文本 stdout 为空，诊断写 stderr。JSON 模式任务终止后尽可能返回错误对象；参数、输入、Schema 或运行时初始化错误，以及不可写的输出管道，不保证有 JSON 对象。

`--output-schema PATH` 使用 JSON Schema 校验**最终答案**，而不是结果封装。使用本地 Schema 提示模型，然后本地校验；不使用供应商原生强约束、不自动重试。成功时 JSON 结果增加 `structured_output`（保留数字精度），文本模式输出原始 JSON 答案。禁止 Markdown 代码围栏、额外文本及多个 JSON 值。最终答案 JSON 解析失败、包含额外 JSON 值或尾随内容、以及 Schema 校验失败时，JSON `result.subtype` 均为 `error_output_validation`，退出码为 `1`；运行取消优先报告 `error_cancelled` 和退出码 `130`。启动前的 Schema 文件或编译错误仍为退出码 `2`，不会启动运行或输出结果对象。校验失败不会撤销工具执行或文件改动。

Schema 必须是普通文件、最大 1 MiB，默认 Draft 2020-12，也可显式指定验证库支持的标准 Draft；启用 `format` 断言，外部 `$ref` 和自定义远程 meta-schema 均禁用，同一文档中的 `$defs` 引用可用。任务最大 8 MiB，追加 Schema 提示后的总输入同样受限。

一次性入口不提供人工交互：出现审批或提问时拒绝请求并终止运行，不自动增加权限。退出码为成功 `0`、执行/交互/步数/答案校验失败 `1`、参数/输入/Schema 配置错误 `2`、取消 `130`。在原有配置下使用已有模型，无需额外服务或 API key。

需要自行处理审批、多轮输入或增量事件时，使用 `--headless` 或显式 `--output-format stream-json`；这些原有协议入口行为保持不变，不能与 `--output-schema` 混用。

---

## 两种接入方式

| 方式 | 适用 | 入口 |
|------|------|------|
| 子进程（推荐） | 任意语言的第三方宿主 | `nekocode-tui --headless` 等 CLI 参数，走 stdin/stdout |
| Go 嵌入 | 仓库内或可编译进同一二进制的宿主 | `headless.Serve` / `headless.RunStdio` + 实现 `Backend` |

---

## 快速开始（子进程）

### 启动

批量运行时可构建独立入口，避免加载 TUI 的渲染依赖。无参数启动即为双向长连接，
也支持下文的 headless 参数：

```bash
go build -o nekocode-headless ./cmd/headless
./nekocode-headless
```

使用指定角色启动双向长连接：

```bash
./nekocode-headless --role examples/subagent-demo/reviewer/role.yaml
```

原有 TUI 二进制也支持 headless 模式：

```bash
# 单次 prompt：产出 result 后进程自行退出
nekocode-tui -p "解释这个项目" --output-format stream-json

# 单次 prompt，prompt 从 stdin 读（EOF 后执行）
printf '解释这个项目' | nekocode-tui -p --output-format stream-json

# 双向多轮长连接：stdin 保持打开即可持续对话
nekocode-tui --headless

# 开启增量预览（stream_event）与显式格式参数
nekocode-tui -p --input-format stream-json --output-format stream-json \
  --include-partial-messages

# 恢复已有会话
nekocode-tui --headless --resume SESSION_ID
```

支持的参数：

| 参数 | 含义 |
|------|------|
| `--headless` | 同时选择 stream-json 输入与输出（不能与 prompt 参数同用） |
| `-p` / `--print [PROMPT]` | 单次 prompt；省略值时从 stdin 读一段文本 |
| `--input-format text\|stream-json` | 输入格式，默认 `text` |
| `--output-format stream-json` | 输出格式，headless 模式**必须**为 `stream-json` |
| `--resume SESSION_ID` | 在开始读取消息前恢复会话 |
| `--new-if-missing` | 配合流式 `--resume`，仅在确认目标不存在时创建新会话 |
| `--include-partial-messages` | 额外输出合成的 `stream_event` 增量块 |

说明：

- 进入 headless 模式后只解析上述参数；出现其他参数会直接报错，不会静默忽略。未传 headless
  相关参数时 `nekocode-tui` 仍进入原 TUI（此时不解析这些参数），`--acp` 仍走独立的 ACP 实现。
- **stdout 只输出协议 JSON**；诊断错误走 stderr。每个 JSON 对象占一行（NDJSON），
  支持任意输入分块，最后一行可以没有换行符。
- 需要交互（审批/提问）的宿主必须保持 stdin 打开；stdin EOF 后未回答的交互会被自动拒绝。

### 最小会话

一次 turn 的典型帧序列（节选，省略部分字段与能力，`user_message_uuid` 用于把输出帧关联回触发它的输入）：

```
→ {"type":"control_request","request_id":"init-1","request":{"subtype":"initialize"}}
← {"type":"control_response","response":{"subtype":"success","request_id":"init-1","response":{"protocol_version":"nekocode-headless/2","capabilities":["text","fifo_turns","interrupt","cancel_queued","can_use_tool","nekocode_question","synthetic_content_stream"]}}}
→ {"type":"user","uuid":"u-1","message":{"role":"user","content":"Say hello."}}
← {"type":"system","subtype":"input_queued","accepted_uuid":"u-1","session_id":"...","uuid":"..."}
← {"type":"system","subtype":"init","user_message_uuid":"u-1","protocol_version":"nekocode-headless/2","nekocode_version":"...","cwd":"/path/to/project","model":"...","permissionMode":"manual","capabilities":[...],"uuid":"..."}
← {"type":"system","subtype":"nekocode_event","user_message_uuid":"u-1","event_type":"phase_changed","payload":{"phase":"Reasoning"}}
← {"type":"assistant","user_message_uuid":"u-1","parent_tool_use_id":null,"message":{"id":"...","role":"assistant","model":"...","content":[{"type":"text","text":"Hello."}]}}
← {"type":"result","user_message_uuid":"u-1","subtype":"success","is_error":false,"result":"Hello.","duration_ms":28,"nekocode_usage":{...}}
```

`initialize` 可省略；一旦使用，必须在第一条 `user` 消息之前、且只能成功一次。

### 最小客户端（Python）

```python
import json, subprocess

proc = subprocess.Popen(["nekocode-tui", "--headless"],
                        stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, bufsize=1)

def send(obj):
    proc.stdin.write(json.dumps(obj) + "\n"); proc.stdin.flush()

send({"type": "control_request", "request_id": "init-1",
      "request": {"subtype": "initialize"}})
send({"type": "user", "uuid": "u-1",
      "message": {"role": "user", "content": "解释这个项目"}})

for line in proc.stdout:                       # 每行一个 JSON 帧
    frame = json.loads(line)
    if frame["type"] == "control_request":     # 反向请求：必须作答，否则运行会阻塞
        req = frame["request"]
        if req["subtype"] == "can_use_tool":
            send({"type": "control_response", "response": {
                "subtype": "success", "request_id": frame["request_id"],
                "response": {"behavior": "allow"}}})
        elif req["subtype"] == "nekocode_question":
            send({"type": "control_response", "response": {
                "subtype": "success", "request_id": frame["request_id"],
                "response": {"answers": [["是"]]}}})
    elif frame["type"] == "result":            # 一个 turn 恰好一条 result
        print(frame["result"])
        break
```

---

## 恢复确认

流式恢复成功后，服务端在处理输入前发送 `system/session_bound`，其中 `session_id` 标识已绑定会话。若显式启用 `--new-if-missing` 并创建了新会话，确认帧还包含原 ID `replaced_session_id` 和 `reason: "session_not_found"`。宿主应先核对确认帧，再提交用户输入。

启动恢复的 `system/error` 与控制请求的错误响应通过 `error_code` 区分 `session_not_found`、`session_incompatible`、`session_corrupt` 和 `session_unavailable`。只有在会话存储可访问且目标目录确实缺失时，宿主才可替换绑定。其他失败保留原绑定，向用户显示 `error`。

## 消息流

- 一个连接独占一个 runtime，默认新建会话；`--resume` 在读取消息前恢复会话。
- `user` 消息按 FIFO 排队，同一时刻只运行一个 turn；每次接受输入都会回
  `system/input_queued`（关联 ID 是 `accepted_uuid`）。
- 每个已启动的 turn 输出一条 `system/init`，并在清理完成后输出**恰好一条** `result`；
  下一轮在 `result` 之后才开始。
- 空闲且 stdin 打开时进程继续等待新输入。
- 运行内绕过管理入口切换会话（例如 `/sessions`）会报错退出；正常切换应等待运行和队列空闲，再调用 `session.new` / `session.resume`。

## 帧速查

### 宿主 → 服务端

| `type` | 作用 | 关键字段 |
|--------|------|----------|
| `user` | 提交一轮输入 | `uuid`（可省略，服务端分配；同一连接内不可重复）、`message.content`（字符串，或由 text 和 image 块组成的数组）、`session_id`（若给出必须与当前会话一致） |
| `control_request` | 控制指令 | `request_id` + `request.subtype`：`initialize`、`interrupt` 及下文 v2 管理方法 |
| `control_response` | 回答服务端发起的交互 | `response.request_id`、`response.subtype`、`response.response` |
| `control_cancel_request` | 撤销宿主自己的请求 | 服务端忽略（不会批准/回答服务端发起的交互） |
| `keep_alive` | 保活 | 服务端忽略 |

被拒绝的输入回**非 fatal** 的 `system/error`（通常带 `rejected_uuid`），不产生 `result`。
`image` 块通过 `path` 引用工作目录内的图片，每条消息最多携带 8 张。详见[图片附件协议](../../docs/developers/IMAGE_ATTACHMENTS.md#headlessndjson-over-stdio)。
文档块、外部 `tool_result`、非 null 的
`parent_tool_use_id`（包括空字符串）、`shouldQuery:false`、`priority` 非 `next` 都会被明确拒绝。

### 服务端 → 宿主

| `type` | `subtype` / 内容 | 说明 |
|--------|------------------|------|
| `system` | `init` | 每轮开始：协议版本、NekoCode 版本、cwd、model、permissionMode、capabilities |
| `system` | `input_queued` | 输入已接受，关联 ID 为 `accepted_uuid` |
| `system` | `input_duplicate` | 重复 `uuid`，`user_message_uuid` 指向重复的输入，不重复运行 |
| `system` | `error` | 输入错误（非 fatal）或连接故障（`fatal:true`） |
| `system` | `session_changed` | 空闲时创建或恢复会话后的实际绑定 |
| `system` | `input_accepted` | runtime 已接受输入或引导；引导来源 ID 为控制请求的 `request_id` |
| `system` | `message` | 系统消息（如命令输出） |
| `system` | `nekocode_event` | 扩展事件：`event_type` + `payload`（phase、todos、子代理开始/结束、工具预览） |
| `assistant` | `message.content` | 完整块：`text` / `thinking` / `tool_use`，一个帧含一个块 |
| `user` | `message.content` | `tool_result`（与 `tool_use` 使用同一 `tool_use_id`） |
| `stream_event` | `content_block_start/delta/stop` | 仅 `--include-partial-messages` 时输出，**合成**增量块 |
| `subagent` | `text_delta` / `reasoning_delta` / `message` | `event` 区分输出类型；携带 `subagent_id`，增量仅在开启 partial messages 时发送 |
| `result` | `success` / `error_during_execution` / `error_cancelled` / `error_call_budget` / `error_step_limit` / `error_token_limit` / `error_incomplete` | 每轮恰好一条；含 `is_error`、`result`、`duration_ms`、可选 `errors`、`nekocode_usage` |
| `control_request` | `can_use_tool` / `nekocode_question` | 反向请求，必须用 `control_response` 作答 |
| `control_response` | — | 对宿主 `control_request` 的应答 |
| `control_cancel_request` | — | 审批/提问因运行取消或 EOF 作废 |

`user_message_uuid` 表示“这条输出属于哪一轮输入”；输入生命周期帧（`input_queued` 等）
中，`input_queued` / 被拒绝的输入分别用 `accepted_uuid` / `rejected_uuid`；
`input_duplicate` 使用 `user_message_uuid`。运行事件还携带 `run_id`，启动失败未分配 ID 时省略。

后台任务完成后的自动协调轮次也发送 `system/init`、审批/提问及最终 `result`。它没有新的用户输入，`user_message_uuid` 使用该协调轮次的 `run_id`；`init.nekocode_source.kind=task_completion` 标明来源。连接保持在原会话，协调轮次可通过普通 interrupt 取消。

## 工具调用

```json
{"type":"assistant","message":{"role":"assistant","content":[
  {"type":"tool_use","id":"call_1","name":"read","input":{"path":"/abs/go.mod","startLine":1,"endLine":3}}]}}
{"type":"user","message":{"role":"user","content":[
  {"type":"tool_result","tool_use_id":"call_1","content":"...","is_error":false}]}}
```

- `tool_use.input` 是结构化 JSON 对象，保留原始数字精度，不包含展示元数据 `_preview` 或运行时回调 `_sub_callback`。
- 审批请求的 `input` 保留字符串 `_preview`，供宿主展示 diff 等预览；审批参数哈希排除预览和回调。
  `_sub_callback` 不会进入审批或工具协议帧。
- 工具 wire ID 在**当前 turn 内唯一**：模型复用调用 ID、或不同子代理用同名 ID 时，适配层会
  为后续调用分配新 ID；`tool_result` 与审批请求都使用对应的 wire ID。
- 子代理发起的工具带扩展字段 `nekocode_subagent_id`；当前不伪造 `parent_tool_use_id`。
- 实际工具完成时，`user` 结果帧可带 `nekocode_evidence`（schema=1 的执行器交付快照，包含物理调用 UUID 和 run/task/attempt 身份）；无凭证时省略。普通调用和权限重试分别保留 UUID。该快照早于 Context 接纳，不携带后续 `visible_hash`/`admission`，不能证明历史保存成功，也不代表业务完成。`message.content` 的 `tool_result` 格式不变，旧客户端可忽略扩展字段。
- 权限被拒的工具同样输出配对的 `tool_use`/`tool_result`（`is_error:true`）。
- 运行终止时，对已开始但未完成的工具补发 `is_error:true` 的结果，避免宿主留下悬空调用。

## 审批与提问

服务端通过 `control_request` 主动请求，宿主必须回应，否则该 turn 会一直等待：

```json
{"type":"control_request","request_id":"nc-1","request":{
  "subtype":"can_use_tool","tool_name":"read","tool_use_id":"call_1",
  "input":{"path":"/abs/go.mod"},"nekocode_approval":null,"nekocode_subagent_id":""}}
```
```json
{"type":"control_response","response":{
  "subtype":"success","request_id":"nc-1","response":{"behavior":"allow"}}}
```

- `behavior` 只接受 `allow` / `deny`；`allow` 只批准当前请求，不落权限规则。
- `updatedInput` 如提供必须是对象。比较时忽略 `_preview`、`_sub_callback`；完整审批 input 和
  仅含真实工具参数的回显均可，真实参数必须相同，忽略字段不写回执行数据。参数替换、非空 `updatedPermissions` 都会被拒绝，
  并把该审批按拒绝处理，同时输出 `system/error`。
- 无效/错误回复按拒绝处理；被拒绝的工具会得到 `is_error:true` 的 `tool_result`。
- 提问使用 `subtype:"nekocode_question"`，回答是二维字符串数组 `answers`（与 `questions` 顺序对应），
  拒绝用 `{"rejected":true}`。
- 运行取消或 stdin EOF 后，服务端用 `control_cancel_request` 作废这些请求；晚到/重复的
  `control_response` 会被忽略。

## 中断

```json
{"type":"control_request","request_id":"stop-1","request":{"subtype":"interrupt","cancel_queued":true}}
```

- 中断仅作用于当前连接负责的轮次。若自定义后端未提供 `CurrentRun()`，输入已提交但还未收到 `system/init` 时，普通中断会返回可重试的错误。
- 成功 ACK 中的 `queued_message_uuids` / `cancelled_message_uuids` 分别表示仍在队列与已被取消的输入。
- `cancel_queued:true` 会丢弃尚未启动的排队输入（不产生 `result`）；当前运行随后产出自己的
  `result`（`subtype` 为 `error_cancelled`）。
- ACK 只表示指令已受理，**必须继续读取直到 `result`** 才算该轮清理完成。

历史保存或录制的编码、写入、绑定、关闭失败时，最终 `result` 帧可带 `nekocode_evidence_incomplete:true`；取消结果也保留该标记。原有 `result` 输出、成功/失败/取消 subtype 不变，录制失败也可出现在成功结果的独立标记中。它只表示证据可能不完整，不能据此自动重放工具；未携带此标记也不构成录制落盘回执。

## 错误与退出

- 输入级错误：非 fatal 的 `system/error`（带 `rejected_uuid`），连接继续可用。
- 连接级故障（畸形帧、超限、输出拥堵、可靠事件订阅异常关闭等）：尽力输出
  `system/error` + `fatal:true`，随后进程以非零码退出。
- 管道已损坏时不保证还能发出错误帧或 `result`；宿主必须处理子进程退出。
- `SIGINT`/`SIGTERM`：取消当前运行、清理连接后退出。

## 限额与可靠性

- 单帧输入/输出上限约 8 MiB；连续 assistant 聚合块上限 4 MiB。
- 输入 UUID、session ID、control request ID 上限 256 字节。
- 最多 32 个排队 turn、输入 ID、正文、图片标签和路径合计最多 16 MiB；每个连接最多保留 10000 个输入 ID（超出需重连）。
- 输出队列最多 128 帧 / 合计 16 MiB；输出拥堵会**明确终止连接**，不静默丢帧。
- 服务端以 `EventFilter{Reliable:true}` 订阅运行时事件：订阅积压超限即关闭，适配层视为连接失败
  并取消运行。宿主必须把“事件流异常关闭”当作连接故障，而不是正常结束。

---

## Go 嵌入

面向仓库内或可编译进同一二进制的宿主。第三方 Go 模块若无法导入 `nekocode/*`，请使用子进程方式。

```go
// 独立使用运行时（等价于 CLI 的 headless 入口）
func RunStdio(ctx context.Context, options Options) error

// 自带 Backend 与可关闭流（in 输入、out 输出）
func Serve(ctx context.Context, in io.ReadCloser, out io.WriteCloser,
    backend Backend, cwd string, options Options) (err error)

// 只做参数解析（不消费 TUI/ACP 参数）
func ParseArgs(args []string) (Options, bool, error)

type Options struct {
    InputFormat            string // "text"（默认）或 "stream-json"
    Prompt                 string // 单次 prompt；非空则不读 stdin
    Resume                 string // 会话 ID
    IncludePartialMessages bool
}
```

`Serve` 的契约：

- **流的生命周期归 `Serve`**：返回时关闭 `in`/`out`，并取消当前运行；`Close` 必须能解除阻塞中的
  `Read`/`Write`（继承的 stdio 可能未注册到 Go poller，`RunStdio` 会自动复制为可 poll 的 fd）。
- `backend` 由调用方拥有，连接期间**独占**使用；返回前 `Serve` 会取消并等待其运行结束。
- `Backend` 需要在同一连接上同时只服务一个 turn；`Events` **必须遵守 `EventFilter.Reliable` 语义**
  （积压时关闭通道，而不是静默丢弃），否则协议无法保证不丢帧。

```go
type Backend interface {
    StartRun(context.Context, rt.Input) (rt.RunID, error)
    WaitRun(context.Context, rt.RunID) error
    CancelRun(context.Context, rt.RunID) error
    CancelRunWithResult(context.Context, rt.RunID) (rt.RunCancellation, error)
    DecideApproval(context.Context, string, rt.ApprovalDecision) error
    AnswerQuestion(context.Context, string, rt.QuestionReply) error
    Events(context.Context, rt.EventFilter) (<-chan rt.Event, error) // 必须遵守 Reliable
    CurrentSessionID() string
    NewSession() (rt.SessionMeta, error)
    ResumeSession(string) error
    CurrentModel() rt.ModelSelection
    PermissionMode() string
}
```

`*runtime.Runtime` 已实现该接口（代码中有 `var _ Backend = (*rt.Runtime)(nil)` 断言）。

## 能力声明

`system/init` 与 `initialize` 应答中的 `capabilities` 同时列出流式功能和可调用的方法。下表中的 `interrupt` 可直接调用。`text` 等功能名称用作控制方法时，即使正在运行任务也会返回 `unsupported method`。

| 值 | 含义 |
|----|------|
| `text` | 文本输入输出 |
| `fifo_turns` | 输入按 FIFO 排队，一轮一跑 |
| `interrupt` | 支持 `interrupt` 控制指令 |
| `cancel_queued` | 支持取消尚未启动的排队输入 |
| `can_use_tool` | 服务端可发起工具审批请求 |
| `nekocode_question` | 支持 NekoCode 提问扩展 |
| `synthetic_content_stream` | `stream_event` 为适配层合成块，非供应商原始事件 |
| `subagent_output` | 子代理模型输出 |
| `run_summary` | 真实步数与终止原因 |
| `permission_denials` | 审批拒绝摘要 |

声明之外的能力**不支持**，宿主不要探测：宿主注入 Hooks / SDK-hosted MCP / agents / skills /
system prompt / JSON Schema / prompt suggestions（带非空值时 `initialize` 返回 control error）、
运行中切换会话、运行中切换模型、Claude 的 `local_agent`/`local_workflow` 任务生命周期。

## v2 管理能力

新增控制方法：`server.info`、`context.snapshot`、`models.list`、`model.set`、`permissions.set`、
`sessions.list`、`session.history`、`session.new/resume/delete`、`extensions.list`、
`workspace.checkpoints/rewind`、`run.steer` 和 `shutdown`。
嵌入式后端的能力声明按实际服务区分：`ModelCatalog` 控制模型列表，
`Sessions` 控制会话列表，`SessionHistory` 控制分页历史，`SessionCreate/SessionResume/SessionRename/SessionDelete` 分别控制写操作。
`CommandMenu` 控制 `server.info.commands`，自定义管理后端提供命令菜单时须在 `Capabilities()` 中声明该标志。
检查点查询使用 `Checkpoints()`，与 `Rewind()` 分别声明能力，不依赖命令菜单。
标准 runtime 自动填充这些标志。

各方法是否可用以 capabilities 为准；字段与限制见
[完整方法表](../../docs/developers/STREAM_JSON.md#初始化与能力发现)。

模型、权限、会话、回滚操作要求运行和队列均空闲。历史支持 offset/limit 分页。
工具结果 `user` 帧可带可选 `nekocode_non_execution`，记录调用前拒绝、治理阻止或分派前取消的身份、阶段和原因摘要；它与实际调用的 `nekocode_evidence` 分离，不证明外部状态或授予重试权限。未提供该字段的旧事件保持原结构，不据此推断调用曾执行或被拒绝。

子代理生命周期通过 `system/nekocode_event` 转发 `subagent_started` / `subagent_ended`。同一任务可先有 `status=queued` 的 start，再有携带 `attempt_id`、`attempt_seq` 的 running start；宿主应合并 queued 占位，不重复计数。ended 的 `status` 区分完成、失败、中断和未开始，不能仅凭事件类型判断成功。

`subagent_ended.payload.summary` 可选携带 `step_count`、`stop_reason`，对应该 `attempt_id` 的执行摘要。原因包括 `completed`、`cancelled`、`execution_error`、`step_limit` 和 `incomplete`；`status` 表达交接结果，达到上限后仍可能提交成果，因此不能只凭 `status=completed` 判断结束原因。旧事件没有摘要时不推断原因，子任务摘要不覆盖主 `result` 的结束原因。

子代理非空完整文本使用 `subagent/message` 帧；无文本步骤不发 message，不能将它视为每步结束标记。
增量由 partial messages 开关控制。
结果增加 `stop_reason`、可选真实 `step_count` 和 `permission_denials`。
`shutdown` 支持排空或取消，不必关闭 stdin 即可退出。

### 上下文观测

`tasks.list` 以 `kind: worker` 或 `kind: shell` 查询当前会话，返回 `items`、`total`、`next_offset` 和 `has_more`。子任务优先显示待决事项。仅在任务和尝试 ID 均匹配时返回 `request_ids`，可关联原始审批和提问。通过 `tasks.cancel` 传入 `session_id` 和 `task_id`（取自条目的 `id`），请求停止后台任务或受管进程。停止后再次查询确认状态。

查询同一需求可传 `{"kind":"worker","group_id":"<plan_id>"}`。使用后台回执的 `plan_id` 在当前会话内精确匹配，分页时保留该参数。返回的 `delivery` 表示通知投递状态，`isolation` 表示工作区隔离方式。`reported_files` 仅预览执行者报告的文件，`reported_file_count` 为可用清单总数。缺少清单时不能推断没有文件改动。

向 `tasks.list` 传入 `{"kind":"worker","attention_only":true}` 可按当前任务状态筛选异常和待决事项，也可同时指定 `group_id`。字段 `attention` 给出关注原因，`handoff_outcome` 和 `next_action` 来自执行者报告。只有 `next=respond` 且存在匹配的 `request_ids` 时才能回答请求。验收通知已送达的失败或阻塞记录仍会显示，列表为空也可能有普通任务在运行。

指定 `group_id` 时，`group_review` 汇总当前角色可见的整条工作线，`total` 只统计筛选匹配的任务。条目中的 `reported_evidence` 保存当前执行轮次的检查与风险计数。已完成任务的检查失败会标记 `check_failed`。未运行的检查和验证局限保留在报告里，由协调器按用户要求核对。任务状态仍为 `completed`。

`same_issues_attempts` 从连续两轮报告相同未解决项时开始返回。普通 partial 续做的关注原因为 `repeated_issues`，阻塞、待决策和验收投递失败等更具体的原因优先。此字段只描述执行者报告，不代表自动重试获准或任务没有进展。

`initialize.run_token_limit` 为每次运行或子任务尝试设置累计额度。预计输入达到剩余额度时停止，已发出的请求仍可能超额。[预算与限额](../../docs/developers/STREAM_JSON.md#预算与限额)

`interactions.pending` 返回当前连接等待回复的审批与提问。响应包含 `session_id` 和 `items`，每项给出原控制请求的 `request_id`、类型、短标题及可用的 run/task/attempt 标识。客户端可用原请求查看完整参数并回复。重复读取不会重新派发，已解决请求随即移除。

`context.snapshot` 可传 `include_background: true` 查询本会话的后台任务总数（含已结束的任务）。仅在调度器成功返回时提供 `background_task_count`，缺少这个字段表示数量未知。当存在已结束、尚未认领且当前角色配置无权接收的报告时，支持角色检查的后端还会返回 `background_role_mismatch: true`。此字段仅描述当前快照，不包含报告内容，也不会改变投递状态。

当 `context.snapshot` 请求包含 `include_background: true` 且读取成功时，`background_settlement` 与 `background_task_count` 来自同一次读取。`pending` 表示仍有任务或通知未完成，`delivery_failed` 表示没有待处理项但有通知失败，`settled` 表示后台处理已结束。此字段不评价任务质量。字段缺失时状态未知。

`context.snapshot` 返回活动上下文窗口的构成，供只读观测使用（`ContextSnapshot`）：

```json
{"session_id":"...","run_id":"run_1","user_message_uuid":"u-1",
 "context":{"budget":128000,"used":62400,"free":65600,"percentUsed":0.4875,
            "systemPrompt":11200,"toolDefTokens":4000,"messageTokens":47200,
            "compactCount":1,"cacheHitTokens":20500,"cacheMissTokens":1300,
            "segments":[{"key":"system","label":"系统提示","tokens":11200,"tone":"muted"}]}}
```

- **运行中也可调用**：该方法是只读的，宿主可在 turn 进行中轮询刷新面板。
- 运行中额外返回 `run_id` / `user_message_uuid`；空闲时省略。
- 需要后端声明 `Context` 能力，否则不进入 capabilities 集合且调用返回 control error。
- 同样的快照也在运行中以 `system/nekocode_event`（`event_type: "context_updated"`，
  `payload.context`）推送：约每秒采样，仅变化时发布，运行开始/正常结束时也检查一次。
  查询与事件共享短期缓存；该实时观测事件不写入运行录制。

### 运行观测

`observe.*` 与 HTTP `/observe/*` 返回同一套聚合（实现位于 runtime 包），宿主无需自己累计：

| 方法 | 请求字段 | 成功数据 |
|---|---|---|
| `observe.overview` | 无 | 运行时状态、能力、模型、最近一轮指标、上下文、run 聚合、来源分布 |
| `observe.runs` | 可选 `limit`、`state`、`source` | `runs`：轻量 run 投影（状态、来源、耗时、工具数/错误数） |
| `observe.run` | `run_id` | `run` + `tools`（名称/状态/耗时）+ `todos` 数量 + `subagents`；不含任务正文或原始错误文本 |

- 运行中也可调用这三个只读接口。标准 Runtime 自带运行观测，自定义后端实现三个 `Observed*` 方法即可开放观测。上下文快照由 `Context` 能力单独声明。
- 隐私边界：不含 prompt、工具参数、工具输出、模型输出。
- run 窗口受 runtime 内存存储限制（默认 100），不是无界历史。
- 终态数据以 `result` 帧到达后为准；若紧接着调用 `observe.run` 仍为 `running`，宿主应短暂重试。

## 版本与兼容

- `ProtocolVersion = "nekocode-headless/2"`；每次 `system/init` 与 `initialize` 应答都会带上它，
  宿主应据此做能力协商，并对未知帧 `type` 采取忽略（而非崩溃）策略。
- `result.nekocode_usage` 是运行时指标的**原样快照**（Turn/Context 字段），不是 Anthropic usage，
  也没有 `total_cost_usd`、`modelUsage` 等 Claude 字段，不要当费用数据使用。
- 未使用真实 Claude Agent SDK 验证过兼容性，请勿把本协议当作 Claude Code 的直接替代。

## 测试

```bash
go test -race ./adapter/headless ./runtime/... ./adapter/acp ./agent/... ./internal/app ./cmd/nekocode
```

包内测试覆盖 NDJSON 分块、双向审批/提问、多轮排队、EOF、重复 ID、未知请求、中断工具结算、
结构化参数、超大输入与慢消费者，并含真实子进程测试（stdin 保持打开、取消、stdout 背压、
Unix 标准流阻塞模式恢复）。

## 参考

- [`docs/developers/STREAM_JSON.md`](../../docs/developers/STREAM_JSON.md) —— 完整线协议契约（以该文档为准）
- [`runtime/`](../../runtime) —— `Backend` 背后的运行时：run、事件、审批、提问
- [`acp/`](../acp) —— 另一套 stdio 适配（ACP v1 / JSON-RPC），可作为对照实现

# headless

`headless` 是 NekoCode 的无界面接入层，通过 **NDJSON over stdio** 暴露多轮对话、工具执行、审批、提问与管理能力。

- 协议版本：`nekocode-headless/3`
- 完整协议契约与全部方法表见 [`docs/developers/STREAM_JSON.md`](../../docs/developers/STREAM_JSON.md)（以该文档为准）。

## CLI 入口

### 离线目录（不打开会话）

- `nekocode-headless role list --json`：返回 `roles`（`id`、`source`、`description`、`main`、`delegated`、可选 `required_role`）与 `errors`。
- `nekocode-headless model list --json`：返回 `active` 与 `models`（含 `reasoning_effort` / `reasoning_efforts` 等能力字段）。

### 一次性脚本入口

```bash
nekocode-headless exec "解释这个项目"
printf '解释这个项目' | nekocode-headless -p --output-format json
nekocode-headless exec "汇总问题" --output-schema result.schema.json --output-format json
nekocode-headless exec --resume SESSION_ID "继续检查"
```

- 默认文本模式输出最终答案；`--output-format json` 输出单个 `result` 对象（`ok`、`stop_reason`、`result`、`error`、`session_id`、`run_id`、`duration_ms`、`usage`、可选 `structured_output`）。
- `--output-schema PATH`（普通文件，≤1 MiB，仅允许文档内 `$defs`）校验最终 JSON 答案；校验失败返回 `ok: false`、`stop_reason: "output_validation"`、退出码 `1`。
- 一次性模式不支持人工交互（遇审批/提问即拒绝终止）。退出码：成功 `0`，运行/校验失败 `1`，参数/Schema 错误 `2`，取消 `130`。

### 双向长连接

```bash
go build -o nekocode-headless ./cmd/headless
./nekocode-headless --include-partial-messages            # 独立入口（无参数即双向长连接）
nekocode-tui --headless --resume SESSION_ID               # TUI 二进制同样支持
```

常用参数：`--headless`、`-p [PROMPT]`、`--input-format text|stream-json`、`--output-format stream-json`、`--resume SESSION_ID`、`--new-if-missing`、`--include-partial-messages`、`--role PATH_OR_ID`、`--attachment-dir DIR`（将宿主托管的附件目录注册为只读工作区根并放行该目录下的绝对图片路径）。stdout 仅输出 NDJSON 协议帧，诊断走 stderr；需交互时保持 stdin 打开。

## 最小会话与 Python 示例

```
→ {"type":"control_request","request_id":"init-1","method":"initialize","params":{"protocol_version":"nekocode-headless/3"}}
← {"type":"control_response","request_id":"init-1","ok":true,"result":{"protocol_version":"nekocode-headless/3","version":"...","cwd":"/path","session_id":"...","model":{"provider":"openai","model":"..."},"permission_mode":"manual","methods":[...]}}
→ {"type":"user","id":"u-1","content":"Say hello."}
← {"type":"system","subtype":"input_queued","input_id":"u-1","session_id":"..."}
← {"type":"system","subtype":"init","input_id":"u-1","protocol_version":"nekocode-headless/3","session_id":"...","run_id":"...","model":{"provider":"openai","model":"..."},"permission_mode":"manual"}
← {"type":"event","input_id":"u-1","run_id":"...","event":"phase_changed","payload":{"phase":"Reasoning"}}
← {"type":"assistant","input_id":"u-1","run_id":"...","message_id":"...","kind":"text","text":"Hello."}
← {"type":"result","input_id":"u-1","run_id":"...","ok":true,"stop_reason":"completed","result":"Hello.","duration_ms":28,"usage":{...}}
```

```python
import json, subprocess

proc = subprocess.Popen(
    ["nekocode-headless", "--include-partial-messages"],
    stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, bufsize=1,
)

def send(obj):
    proc.stdin.write(json.dumps(obj) + "\n")
    proc.stdin.flush()

send({"type": "control_request", "request_id": "init-1",
      "method": "initialize", "params": {"protocol_version": "nekocode-headless/3"}})
send({"type": "user", "id": "u-1", "content": "解释这个项目"})

for line in proc.stdout:
    frame = json.loads(line)
    if frame["type"] == "control_request":
        if frame["method"] == "approval":
            send({"type": "control_response", "request_id": frame["request_id"],
                  "ok": True, "result": {"behavior": "allow"}})
        elif frame["method"] == "question":
            send({"type": "control_response", "request_id": frame["request_id"],
                  "ok": True, "result": {"answers": [["是"]]}})
    elif frame["type"] == "result":
        print(frame["result"])
        break
```

## 接入要点

- **恢复确认**：`--resume` 在读取输入前发送 `system/session_bound`（配合 `--new-if-missing` 重建时附 `replaced_session_id` 和 `reason: "session_not_found"`）。失败时通过 `error_code`（`session_not_found` / `session_incompatible` / `session_corrupt` / `session_unavailable`）区分是否允许替换绑定。
- **工具配对**：`tool_use.input` 为结构化对象（不含 `_preview`/`_sub_callback`），wire `id` 本轮唯一；拒绝或中断均补发 `is_error: true` 的 `tool_result`。实际执行可带 `evidence`，未执行拦截带 `non_execution`。
- **错误与退出**：输入级错误返回非 fatal 的 `system/error`（带 `input_id`）；畸形帧、队列溢出或可靠订阅断开会输出 `fatal: true` 并退出，宿主须处理子进程退出。

## Go 嵌入

仓库内宿主可直接调用 `headless.RunStdio` 或 `headless.Serve(ctx, in, out, backend, cwd, options)`（`*runtime.Runtime` 已实现 `Backend` 与 `Management`）：

- `Serve` 负责在返回时关闭 `in`/`out` 并取消当前运行，`Close` 必须能解除阻塞读写。
- 连接期间独占 `backend`；`Events` 须遵守 `EventFilter.Reliable`（积压时关闭通道而非静默丢帧）。
- 管理能力按 `Backend.Capabilities()` 动态公布到 `methods`，无需手动拼接能力列表。

## 测试

```bash
go test -race ./adapter/headless ./runtime/... ./adapter/acp ./internal/app
```

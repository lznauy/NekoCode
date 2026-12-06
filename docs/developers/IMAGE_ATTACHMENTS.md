# 图片附件接入协议

为客户端接入图片消息时，用下面的约定构造输入、检查会话能力并处理返回结果。用户侧的粘贴、识图与生成设置见[图片使用指南](../users/daily/IMAGES.md)。

## 端到端管线

所有接入面共享同一条运行时管线——接入层只负责"落盘 + 填 `Input.Images`"，其余全部由 runtime 处理：

```
接入面：图片落盘为本地文件 + 填 Input.Images + 文本中带 [Image #N] marker
   ↓
runtime.StartRun（run goroutine 内执行，不占启动锁）
   stageImageAttachments 将图片暂存到会话目录。输入接受后释放连接器原图，取消时撤销暂存副本
   会话副本位于 ~/.nekocode/tmp/images/<会话>/
   ↓
envelope 注入（protocol/image_attachments.go）
   指令按模型能力二选一：
   · vision 模型：条件式指令（直接看图；模型看不到时自动走工具）
   · 非 vision 模型：工具代理指令（用 image_understand 读取）
   ↓
provider 层按 EffectiveVision 分流：
   · vision=true  → 原生 image content parts 直达模型
   · vision=false → 剥离 Images（防发出模型无法解析的请求），工具兜底
```

vision 判定为动态三档：显式 config `vision` 字段 > 内置模型表（`glm-5`、`glm-4v`、`gpt-4o` 等）> false。
切换模型后，下一次请求按新模型的视觉能力和当前角色可用的工具处理图片。

## 统一约定

| 项 | 值 | 说明 |
|---|---|---|
| marker | `[Image #N]` | 必须出现在消息 Text 中，`ValidImageAttachments` 以此校验附件归属；全链路（TUI/连接器/headless/ACP/HTTP）唯一约定 |
| 单消息上限 | 8 张 | runtime 统一把关（`MaxImageAttachments`） |
| 单图上限 | 20 MiB | 附件存储与各连接器下载一致 |
| 能力门禁 | `ImageAttachmentsEnabled` | 模型支持 vision **或** 当前角色可用 `image_understand` 工具，二者至少其一；否则带图输入被明确拒绝 |
| 生命周期 | 会话级 | 图片保存在所属会话下，换角色时历史原图不会自动授权给新角色。删除会话会清理附件 |
| tool 代理 | image_understand | 使用 config `image_understand_models`（fast/accurate 两档）读图并转为文字 |

## 各接入面的图片协议

### headless（NDJSON over stdio）

用户消息的 `content` 数组支持 text 和 image 两种 block，按出现顺序拼接：

```json
{"type": "user", "uuid": "...", "message": {"role": "user", "content": [
  {"type": "text",  "text": "看看这个"},
  {"type": "image", "path": "uploads/shot.jpg"}
]}}
```

- `path` 是**相对子进程工作目录**的路径（绝对路径也允许，但必须落在工作目录之内）；
  宿主（如 wecom-bot）应把下载的图片放进每会话工作区后以相对路径引用
- 服务端做双重防逃逸：词法 `filepath.Rel` 包含检查 + 文件存在时的 `EvalSymlinks`
  真实路径复检（`headless/server.go` `resolveWithinCWD`）——越界路径以 turn error 拒绝
- 每个图片 block 生成一个 `[Image #N]` marker（按 block 顺序）；纯图消息（无 text block）
  的文本就是 marker，与带文本消息向后兼容
- 纯字符串 `content`（既有宿主）完全不受影响

### ACP（编辑器接入）

`session/prompt` 的 content block 按 ACP 规范支持图片：

```json
{"type": "image", "data": "<base64>", "mimeType": "image/png"}
```

- 激活目标会话后，ACP 解码 base64，把图片存入该会话的附件目录，再随本次输入提交。
- 编辑器可通过握手的 `promptCapabilities.image` 发现图片支持。单个 `session/prompt` 的整帧上限约为 27.67 MiB，多图、文本和 JSON 字段共用这份预算。
- 每个图片 block 生成 `[Image #N]` marker 拼进 prompt 文本
- 坏 base64 / 缺 data 以 JSON-RPC 参数错误（-32602）拒绝；存储失败报服务器错误（-32000）

### HTTP API

`POST /input` 请求体新增可选字段，语义与连接器约定一致：

```json
{
  "text": "看图 [Image #1]",
  "images": [{"label": "[Image #1]", "path": "/tmp/a.png"}]
}
```

`label` 必须出现在 `text` 中。HTTP API 默认绑定 `127.0.0.1`，路径语义与 `text`
等价（本地调试面），不做额外路径限制。

### IM 连接器（telegram / feishu / wecom / qqbot）

- **入站**：连接器下载平台短时效 CDN 图片到本地（telegram getFile / feishu image_key /
  wecom、qqbot 的临时 URL），经 marker 约定填 `Input.Images`，收养机制统一转存
- 下载在配对检查通过之后执行（不为陌生人拉取文件）；失败时回复明确的"图片下载失败"
  而非静默丢弃或内部错误
- **出站**：run 结果文本中引用的本地图片路径由 `connect.LocalImagePaths` 提取进
  `Intent.Images`；`Capabilities.Images` 决定渠道是否发原生图片。wecom/qqbot 不实现
  该能力，文本路径即降级
- **文件投递**。`deliver_file` 可通过 Telegram 或飞书投递已获读取授权的工作区文件，单个文件上限为 50 MiB。省略 `connector` 时使用本轮请求的来源连接器。从 TUI 等本地入口调用时，需显式指定已运行且支持文件投递的连接器。只有显式传入 `"connector": "*"` 才会广播。

## 代码索引

| 环节 | 位置 |
|---|---|
| 收养（任意路径 → 会话附件存储） | `runtime/internal/foreground/input_attachments.go` `stageImageAttachments`（调用点 `runtime/internal/foreground/run.go`） |
| envelope 注入与指令 | `protocol/image_attachments.go` `InputWithImageAttachments` |
| vision 判定 | `bot/config/modelmeta.go` `EffectiveVision`（provider 构造 `bot/core/bot.go` `initAgent`） |
| 原生部件编码 | `bot/provider/openai/client.go` `imageContentParts`；`bot/provider/anthropic/client.go` 同构 |
| 附件存储 | `util/attachment/image.go`（`SaveImage`/`ImageDir`/会话清理） |
| 连接器出站提取 | `interaction/connect/images.go` `LocalImagePaths` / `Intent.Images`（`connect/translate.go`） |
| headless 协议 | `headless/types.go` `frame.user`；`headless/server.go` `resolveWithinCWD` |
| ACP 协议 | `acp/content.go` `promptContent`（调用点 `acp/prompt.go`，会话激活后） |
| HTTP API | `runtime/httpapi/httpapi.go` `submitRequest.Images` |
| deliver_file 工具 | `bot/extension/tool/builtin/deliver/`（接口 `protocol.FileDeliverer`，路由 `runtime/internal/connectors/connectors.go`） |

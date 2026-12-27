# 图片附件协议

[English](IMAGE_ATTACHMENTS.en.md)

每张附件在 `Input.Images` 中含本地路径和标签，标签 `[Image #N]` 必须出现在文本中。`ImageAttachmentsEnabled` 要求主模型支持视觉或当前角色可用 `image_understand`。每条消息最多 8 张，每张 20 MiB。

Runtime 在接受输入后将图片转存到 `~/.nekocode/tmp/images/<session>/` 并释放连接器原图；取消时清除暂存副本。视觉模型接收原生图片部件，其他模型通过获准工具读图。删除会话会清理附件。[用户操作与模型设置](../users/daily/IMAGES.md)

### headless（NDJSON over stdio）

```json
{"type":"user","id":"u1","content":[{"type":"text","text":"Describe this image"},{"type":"image","path":"uploads/shot.jpg"}]}
```

路径及解析符号链接后的目标须位于子进程工作目录内；启动时指定 `--attachment-dir DIR` 时，也放行该目录内的绝对路径（且该目录注册为只读工作区根）。适配器按部件顺序生成标签；纯图片输入仍有标签。

### ACP

`session/prompt` 接受 `{"type":"image","data":"<base64>","mimeType":"image/png"}`。握手检查 `promptCapabilities.image`。整帧约 27.67 MiB，由图片、文本及 JSON 共用。无效数据报 `-32602`，存储失败报 `-32000`。

### HTTP 与 IM

`POST /input` 接受 `{"text":"[Image #1]","images":[{"label":"[Image #1]","path":"/tmp/a.png"}]}`，路径由本机服务解释。IM 连接器先核对配对身份再下载图片。`deliver_file` 可向 Telegram、飞书发送获准读取的文件，每个最多 50 MiB；默认发回请求渠道，本地入口需指定连接器，显式 `connector:"*"` 才广播。

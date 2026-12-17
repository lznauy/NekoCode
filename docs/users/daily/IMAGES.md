# 图片输入与生成

[English](IMAGES.en.md)

## 各入口怎样收发图片

在 TUI 用 Ctrl+V 或 Alt+V 粘贴截图，在 `[Image #1]` 旁输入问题。发送前删除占位符会清除临时图片。WSL 需要启用 Windows 互操作，且 `powershell.exe` 在 `PATH` 中。SSH 或无桌面环境可提供可读文件路径。每条消息最多 8 张，每张最多 20 MiB。

Telegram 和飞书可收发图片和文件。企业微信和 QQ 可接收图片，回复中的路径指向运行 NekoCode 的主机。Headless、ACP 和 HTTP 的输入格式见[附件协议](../../developers/IMAGE_ATTACHMENTS.md)。

## 图片模型设置

- `providers[].models[].vision` 覆盖主模型的视觉能力判断。支持视觉的主模型可直接看图，压缩模型只接收文本。TUI 将长边缩至 1568 像素以内，不透明图片存 JPEG，透明图片存 PNG，GIF 保留原件。
- `image_understand_models` 配置独立识图模型，可用 `openai` 或 `anthropic` 协议。一个模型就能使用两种模式。默认 `fast` 将 PNG/JPEG 长边缩至 1280 像素以内，`accurate` 使用原图，适合 OCR。两种模式均默认使用列表第一项。需要切换时，用 `model` 指定其他配置名称。角色需有 `image_understand` 权限。
- `image_gen_models` 配置生成服务。字段示例见[主配置](../configuration/CONFIGURATION_GUIDE.md)。同一角色切模型后，历史图片按新模型的视觉能力处理。

运行中追加图片需当前执行者可用 `image_understand`。仅主模型支持视觉时，将图片放在下一条新消息中。换角色后要核对原图，请重新附图。

### 生成和找回图片

生成提示词限 800 个 Unicode 字符。默认 1328 × 1328 像素；自定义宽高须同时提供，每边不超过 32768 像素，总计不超过 2500 万像素。`seed=-1` 表示随机。服务已受理但下载失败时，在原会话、工作区和子任务内只传 `resume_id` 继续获取。进程保留最近 128 份回执，重启后先核对服务端任务，避免重复生成。

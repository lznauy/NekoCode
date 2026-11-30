# NekoCode 用户指南

第一次使用，从下面三步开始。已经能对话，可以直接[按模块查功能](#按模块查功能)。

## 安装

在 Linux 或 macOS 终端运行以下命令。Windows 用户可在 WSL 中运行。

```bash
curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/lznauy/NekoCode/master/scripts/install.sh | sh
```

安装脚本会按系统和架构下载程序，默认安装到 `~/.local/bin`。若终端找不到 `nekocode-tui`，把该目录加入 `PATH`。

需要安装特定版本、指定安装目录或从源码构建时，见[其他安装方式](configuration/CONFIGURATION_GUIDE.md#其他安装方式)。

## 接入第一个模型

创建目录 `~/.nekocode/`，将模型服务写入其中的 `config.json`。下面以 DeepSeek 为例，将 `你的 API Key` 换成服务提供的密钥。

```json
{
  "active": "deepseek/deepseek-v4-flash",
  "providers": [
    {
      "name": "deepseek",
      "base_url": "https://api.deepseek.com/v1",
      "api_key": "你的 API Key",
      "protocol": "openai",
      "models": [
        "deepseek-v4-flash"
      ]
    }
  ]
}
```

`active` 由服务名和模型 ID 组成。使用其他服务时，一起修改地址、协议、模型 ID 和 `active`。服务允许匿名访问时可省略密钥。[多个模型、别名和推理强度](configuration/CONFIGURATION_GUIDE.md#配置模型)

## 开始第一次对话

在终端进入要处理的项目目录，运行 `nekocode-tui`。在输入框里写下「读一下这个项目的 README，告诉我从哪里开始」，按 Enter 发送。默认的 Standard 模式会在当前项目里工作。

需要审批时，先核对工具、文件或命令，再选择「仅本次允许」「始终允许」或「拒绝」。在终端中按 Esc 可停止当前前台任务。下次从同一项目启动后，输入 `/sessions` 可找回这段对话。

## 按模块查功能

| 分类 | 可以做什么 | 文档 |
| --- | --- | --- |
| 日常对话与会话 | 发送消息、粘贴或生成图片、找回或备份对话 | [日常对话与命令](daily/CONVERSATION_GUIDE.md) · [图片支持](daily/IMAGES.md) · [会话恢复与备份](daily/SESSION_GUIDE.md) |
| 工作模式与任务 | 选择执行模式、跟踪待办和子任务、审查工作树改动 | [工作模式](tasks/INTERACTION_MODES.md) · [待办、子任务与工作树](tasks/TASK_GUIDE.md) |
| 配置与扩展 | 配置模型和项目权限、使用技能、切换角色、接入 MCP 工具 | [模型、项目与权限](configuration/CONFIGURATION_GUIDE.md) · [技能、角色与 MCP](configuration/EXTENSIONS_GUIDE.md) |
| 外部接入 | 在聊天平台、脚本或编辑器中派任务，和远端 Agent 协作 | [聊天平台、脚本与编辑器](integrations/CONNECTION_GUIDE.md) · [A2A 协作](integrations/A2A_GUIDE.md) |
| 故障排查与本机数据 | 按症状诊断错误、定位日志与会话文件、确认清理影响 | [按现象排查](support/TROUBLESHOOTING.md) · [数据目录](support/DATA_DIRECTORY.md) |
| 版本与升级 | 查看各版本新增功能、行为变化和升级注意事项 | [更新日志](releases/CHANGELOG.md) |

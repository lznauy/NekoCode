# 第一次使用 NekoCode

[English](USER_GUIDE.en.md)

## 安装

在 Linux、macOS 或 Windows 的 WSL 终端运行以下命令。安装脚本按系统和架构选择程序，默认目录为 `~/.local/bin`。如果找不到 `nekocode-tui`，将该目录加入 `PATH`。

```bash
curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/lznauy/NekoCode/master/scripts/install.sh | sh
```

## 接入第一个模型

创建 `~/.nekocode/config.json`，填入服务地址、模型 ID 和密钥。下面以 DeepSeek 为例。支持匿名访问的服务可省略 `api_key`。

```json
{
  "active": "deepseek/deepseek-v4-flash",
  "providers": [{
    "name": "deepseek",
    "base_url": "https://api.deepseek.com/v1",
    "api_key": "YOUR_API_KEY",
    "protocol": "openai",
    "models": ["deepseek-v4-flash"]
  }]
}
```

`active` 使用「服务名/模型 ID 或别名」。更换服务时同时核对地址、协议和模型。需要固定版本、选择安装目录或从源码构建，见[配置指南](configuration/CONFIGURATION_GUIDE.md)。

## 开始第一次对话

进入项目目录，运行 `nekocode-tui`。TUI 首次启动默认英文，可输入 `/language zh` 切换为中文，`/language en` 切回英文。输入「读一下这个项目的 README，告诉我从哪里开始」，按 Enter 发送。遇到审批时核对工具、文件和命令，再选择允许或拒绝。Esc 停止前台任务，下次从同一目录启动后可用 `/sessions` 恢复对话。

## 按模块查功能

- 日常操作：[对话与快捷键](daily/CONVERSATION_GUIDE.md)、[图片](daily/IMAGES.md)、[会话与备份](daily/SESSION_GUIDE.md)。
- 执行任务：[工作模式](tasks/INTERACTION_MODES.md)、[待办、子任务与工作树](tasks/TASK_GUIDE.md)。
- 本机设置：[模型、项目与权限](configuration/CONFIGURATION_GUIDE.md)、[技能、角色与 MCP](configuration/EXTENSIONS_GUIDE.md)。
- 外部接入：[聊天平台、脚本与编辑器](integrations/CONNECTION_GUIDE.md)、[A2A 协作](integrations/A2A_GUIDE.md)。
- 维护与升级：[故障排查](support/TROUBLESHOOTING.md)、[数据目录](support/DATA_DIRECTORY.md)、[更新日志](releases/CHANGELOG.md)。

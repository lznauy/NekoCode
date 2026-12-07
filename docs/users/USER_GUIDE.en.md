# Getting started with NekoCode

[简体中文](USER_GUIDE.md)

## Install

Run this in a Linux, macOS or Windows WSL terminal. The installer picks the binary for your platform and installs it in `~/.local/bin`. Add that directory to `PATH` if the shell cannot find `nekocode-tui`.

```bash
curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/lznauy/NekoCode/master/scripts/install.sh | sh
```

## Connect a model

Create `~/.nekocode/config.json` with your provider’s URL, model ID and key. This example uses DeepSeek. Omit `api_key` for a service that accepts anonymous requests.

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

`active` takes a provider name followed by a slash and a model ID or alias. When changing providers, check the URL, protocol and model together. For pinned versions, custom install directories and source builds, see [Configuration](configuration/CONFIGURATION_GUIDE.en.md).

## Start a conversation

Run `nekocode-tui` in your project directory. The TUI starts in English on first use. Switch with `/language zh` or `/language en`. Type “Read the project README and tell me where to start” and press Enter. If an approval appears, check the tool, files and command before deciding. Press Esc to stop a foreground task. To resume later, start in the same directory and enter `/sessions`.

## Find a guide

- Everyday use: [Conversation and shortcuts](daily/CONVERSATION_GUIDE.en.md), [Images](daily/IMAGES.en.md), [Sessions and backups](daily/SESSION_GUIDE.en.md).
- Running tasks: [Work modes](tasks/INTERACTION_MODES.en.md), [Todos, subtasks and worktrees](tasks/TASK_GUIDE.en.md).
- Local setup: [Models, projects and permissions](configuration/CONFIGURATION_GUIDE.en.md), [Skills, roles and MCP](configuration/EXTENSIONS_GUIDE.en.md).
- Integrations: [Chat, scripts and editors](integrations/CONNECTION_GUIDE.en.md), [A2A collaboration](integrations/A2A_GUIDE.en.md).
- Maintenance: [Troubleshooting](support/TROUBLESHOOTING.en.md), [Data directories](support/DATA_DIRECTORY.en.md), [Changelog](releases/CHANGELOG.en.md).

# NekoCode

<p align="center">
  <b>Your Catgirl AI Coding Assistant &nbsp;·&nbsp; MIT Open Source &nbsp;·&nbsp; One File to Run</b>
</p>

<p align="center">
  <sub>Ergonomic Terminal UX · Cache-Friendly Design · Parallel Subagents · Long-Session Recovery · Modular Extensions</sub>
</p>

<p align="center">
  <b>English</b> · <a href="README.zh-CN.md">简体中文</a>
</p>

<p align="center">
  <img src="docs/images/demo.gif" width="90%" alt="NekoCode demo">
</p>

<details>
<summary>More screenshots (6)</summary>
<br>
<table width="100%" align="center">
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/tui-conversation.png" width="480" alt="TUI conversation and tool execution"><br>
      <sub>Conversation &amp; tool execution</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/tui-subtasks.png" width="480" alt="TUI subtasks and processes"><br>
      <sub>Subtasks &amp; processes</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/tui-history.png" width="480" alt="TUI turn history"><br>
      <sub>Turn history (Alt+T)</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/tui-approval.png" width="480" alt="TUI command approval"><br>
      <sub>Command &amp; permission approval</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <img src="docs/images/tui-question.png" width="480" alt="TUI interactive questions"><br>
      <sub>Interactive questions</sub>
    </td>
    <td width="50%" align="center">
      <img src="docs/images/nekocode-tui.png" width="480" alt="TUI welcome screen"><br>
      <sub>Welcome screen</sub>
    </td>
  </tr>
</table>
</details>

---

NekoCode is an open-source **AI coding workbench** shipped as a single binary. Read repositories, edit files, run checks, and delegate large tasks to parallel subagents from the terminal, an editor, IM, or your own application.

## Highlights

- **Clean terminal workflow**: Streaming Markdown and LaTeX, command completion, inline approvals and questions. Completed replies fold contiguous Shell, process, and routine failed tool calls plus subtask summaries into compact lines—press `Alt+T` for turn details, `Ctrl+G` for subtasks and processes, and `Alt+P` for todos.
- **Parallel subagents & isolated worktrees**: Run concurrent subtasks with scoped toolsets and contexts, inspect attempts and diffs, and integrate changes with three-way worktree merges.
- **Built for high cache hit rates**: Stable system instructions, frozen session skill catalogs, and fixed MCP proxy tools keep request prefixes reusable; `/context` reports session and last-turn cache hit ratios with miss attribution.
- **Built-in code index & long-session scaling**: Embedded tree-sitter + SQLite index (Go / JS / TS / Python / Rust) with incremental updates; disk-indexed history paging, file-backed large tool outputs, `/compact`, `/sessions`, `/fork`, and checkpoint `/rewind`.
- **Bundled sandbox & permission controls**: Shell commands default to a `workspace-write` sandbox (built-in Linux user/mount namespaces with Landlock fallback and `/nix/store` support); network access and extra writable roots are granted per command approval.
- **Extensible & multi-interface**: Customize with `NEKOCODE.md`, Skills, MCP, `role.yaml` role packages, and Go Hooks; supports OpenAI / Anthropic providers, web research, image understanding/generation, and A2A collaboration.

## Interfaces

| Use case | Entry point | Details |
| --- | --- | --- |
| Terminal coding | `nekocode-tui` | Keyboard-driven TUI, streaming output, task center, and approvals |
| Editor integration | `nekocode-tui --acp` | ACP v1 over stdio — [ACP guide](docs/developers/ACP.en.md) |
| Scripts & subprocesses | `nekocode-tui --headless` / `-p ... --output-format stream-json` | `nekocode-headless/2` NDJSON — [Headless](adapter/headless/README.md) · [Stream JSON](docs/developers/STREAM_JSON.en.md) |
| IM connectors | Telegram / Feishu / QQ / WeCom | Approvals, questions, task progress, and `deliver` file output — [Connections](docs/users/integrations/CONNECTION_GUIDE.en.md) |
| Apps & A2A | Runtime Go API / `cmd/daemon` (`-a2a`) | HTTP/SSE and A2A 1.0 — [Runtime](docs/developers/RUNTIME_APP_GUIDE.en.md) · [HTTP API](docs/developers/RUNTIME_HTTP_API.md) · [A2A](docs/users/integrations/A2A_GUIDE.en.md) |
| Desktop app | `nekocode-desktop` | Maintained separately over the Headless protocol |

## Quick Start

### 1. Install

```bash
curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/lznauy/NekoCode/master/scripts/install.sh | sh
```

> Detects Linux / macOS and architecture, installs to `~/.local/bin`, and verifies binaries against `SHA256SUMS`. On Windows, run inside [WSL](https://learn.microsoft.com/windows/wsl/install).

<details>
<summary>Manual download or build from source (Go 1.26.12+, Go 1.27.5 recommended)</summary>

Download a release binary from [Releases](https://github.com/lznauy/NekoCode/releases), or build from source:

```bash
git clone https://github.com/lznauy/NekoCode.git
cd NekoCode
go build -o nekocode-tui ./cmd/nekocode
```

</details>

### 2. Configure a model

```bash
mkdir -p ~/.nekocode
cat > ~/.nekocode/config.json << 'EOF'
{
  "active": "deepseek/deepseek-v4-flash",
  "providers": [
    {
      "name": "deepseek",
      "base_url": "https://api.deepseek.com/v1",
      "api_key": "sk-your-key-here",
      "protocol": "openai",
      "models": ["deepseek-v4-flash"]
    }
  ]
}
EOF
```

### 3. Start

```bash
nekocode-tui
```

The TUI defaults to English; run `/language zh` to switch to Simplified Chinese. Common commands: `/plan` to review before editing, `/goal` for goal tracking and automated checks, `/tasks` for subtasks, `/sessions` to resume, `/compact` to summarize context, `/rewind` to restore file checkpoints, and `/context` for usage and cache stats.

From the repository root, run `nekocode-tui --role examples/subagent-demo/reviewer/role.yaml` to try the read-only reviewer role example ([reviewer demo](examples/subagent-demo/README.md)).

## Documentation

See the [documentation index](docs/README.en.md) for all guides:

| Reader | Suggested guides |
| --- | --- |
| Users | [Getting started](docs/users/USER_GUIDE.en.md) · [Shortcuts](docs/users/daily/CONVERSATION_GUIDE.en.md) · [Sessions & rewind](docs/users/daily/SESSION_GUIDE.en.md) · [Tasks & worktrees](docs/users/tasks/TASK_GUIDE.en.md) · [Troubleshooting](docs/users/support/TROUBLESHOOTING.en.md) · [Changelog](docs/users/releases/CHANGELOG.en.md) |
| Extension authors | [Skills](docs/developers/SKILL_GUIDE.en.md) · [Role packages](docs/developers/AGENT_GUIDE.en.md) · [Hooks](docs/developers/HOOK_GUIDE.en.md) |
| Application developers | [Custom tools](docs/developers/TOOL_GUIDE.en.md) · [Runtime apps](docs/developers/RUNTIME_APP_GUIDE.en.md) · [HTTP API](docs/developers/RUNTIME_HTTP_API.md) · [Headless](adapter/headless/README.md) |
| Maintainers | [Architecture](docs/maintainers/ARCHITECTURE.en.md) · [Boundaries](docs/maintainers/ARCHITECTURE_BOUNDARIES.en.md) · [CI/CD](docs/maintainers/CI_CD.en.md) · [Releasing](docs/maintainers/RELEASING.md) |

## Current Scope

- Releases provide Linux and macOS binaries for amd64 and arm64. NekoCode is actively evolving and has not been validated for large production deployments.
- Checkpoints cover files recorded by supported write paths rather than shell side effects or external services. See [data storage](docs/users/support/DATA_DIRECTORY.en.md) and [image support](docs/users/daily/IMAGES.en.md).

## Contributing & License

[Contributing](docs/policy/CONTRIBUTING.en.md) · [Code of Conduct](docs/policy/CODE_OF_CONDUCT.md) · [Governance](docs/policy/GOVERNANCE.md) · [Security](docs/policy/SECURITY.md) · [Support](docs/policy/SUPPORT.md) · [MIT License](LICENSE)

## Star History

<a href="https://www.star-history.com/?repos=lznauy%2FNekoCode&type=date&legend=top-left">
 <picture>
   <source media="(prefers-color-scheme: dark)" srcset="https://raw.githubusercontent.com/lznauy/NekoCode/star-history/assets/star-history/star-history-dark.svg" />
   <source media="(prefers-color-scheme: light)" srcset="https://raw.githubusercontent.com/lznauy/NekoCode/star-history/assets/star-history/star-history-light.svg" />
   <img alt="NekoCode Star History Chart" src="https://raw.githubusercontent.com/lznauy/NekoCode/star-history/assets/star-history/star-history-light.svg" />
 </picture>
</a>

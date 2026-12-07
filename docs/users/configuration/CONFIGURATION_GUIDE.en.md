# Models, projects and permissions

[简体中文](CONFIGURATION_GUIDE.md)

## Configure models

Set `active` in `~/.nekocode/config.json` to `provider/model`, using the model ID or alias. Models in a provider share `base_url`, `api_key` and the default `protocol` (`openai` or `anthropic`). Each model can be an ID string or an object. Use lowercase top-level keys and avoid duplicates. Inspect with `nekocode-tui model list --json` and switch with `/model`.

`context_window` takes precedence over the public catalog, built-in compatibility table and system default. Catalog entries match endpoint and model ID. Updates are cached for 24 hours and take effect at next startup. Set `NEKOCODE_MODEL_CATALOG_OFFLINE=1` for offline use. Leave `reasoning_effort` blank or use `auto` for the model default. `/effort` lists recognized settings.

`auto_compact_percent` accepts 1–99 and defaults to 80. `compaction_model` defaults to `active`. Omit `max_concurrent_subagents` or set it to 0 for a limit of eight. Settings saved in the UI affect subsequent scheduling. Restart after manually editing the main configuration.

## Project workspace

Start in the project root. The main agent and subtasks read its UTF-8 `NEKOCODE.md` (up to 128 KiB). Those instructions survive compaction. Permissions control file access. `/workspace` shows sources and errors. Between tasks, `/workspace reload` refreshes project instructions and extensions. An invalid file keeps its last valid configuration. Removing the file and reloading removes its definition.

`/index status` shows the root, file counts, languages and watcher status. `/index rebuild` saves the old database in `.nekocode/index-backup-*` before rebuilding. Close other instances with the same index open and leave active lock files in place.

## Approvals and permissions

Choose a mode with `/permission`. Manual follows approval rules. Auto asks Jev to classify unmatched shell calls and falls back to the rules on risk or uncertainty. Full skips routine prompts while respecting explicit denials and mode restrictions. Rules take precedence in the order deny, ask, allow. Review the call, edit preview, workspace and domains. “Always allow” remembers the displayed scope for that project.

For MCP rules, copy the full name shown on the approval card, including case and escapes, such as `mcp__fs__read_file`. Remembering a dynamic shell call binds the exact command. v3 persistent grants live in `permissions/<project-path-hash>/permissions.json`. If its version is unsupported, exit, back up and move that project’s file before granting access again. [Shell egress restrictions](../../developers/NETWORK_EGRESS.en.md)

Jev reads `jev.api_key` or `TYPESAFE_API_KEY`. Set `enabled: false` to disable it. For compaction, `keep_threshold` defaults to 0.2 on a 0–1 scale. Zero keeps all old results. Approval uses a separate threshold.

## Example configuration

Keep the fields you need and replace the paths and example credentials. `workspaces[].access` accepts `read-only` or `read-write`. [Image models](../daily/IMAGES.en.md) · [Other configuration files](../support/DATA_DIRECTORY.en.md)

```json
{
  "active": "deepseek/deepseek",
  "compaction_model": "deepseek/deepseek",
  "providers": [
    {
      "name": "deepseek",
      "base_url": "https://api.deepseek.com/v1",
      "api_key": "sk-xxx",
      "protocol": "openai",
      "models": [
        {
          "model": "deepseek-v4-flash",
          "reasoning_effort": "medium",
          "name": "deepseek"
        }
      ]
    },
    {
      "name": "anthropic",
      "base_url": "https://api.anthropic.com",
      "api_key": "sk-ant-xxx",
      "protocol": "anthropic",
      "models": [
        {
          "model": "claude-sonnet-4-5",
          "reasoning_effort": "high",
          "name": "claude"
        }
      ]
    }
  ],
  "auto_compact_percent": 80,
  "max_concurrent_subagents": 8,
  "image_gen_models": [
    {
      "name": "jimeng",
      "provider": "jimeng",
      "api_key": "access-key",
      "secret_key": "secret-key",
      "model": "jimeng_t2i_v31",
      "base_url": "https://visual.volcengineapi.com"
    }
  ],
  "image_understand_models": [
    {
      "name": "fast",
      "provider": "tencent",
      "api_key": "your-tokenhub-key",
      "model": "hy-vision-2.0-instruct",
      "base_url": "https://tokenhub.tencentmaas.com/v1",
      "protocol": "openai"
    },
    {
      "name": "accurate",
      "provider": "tencent",
      "api_key": "your-tokenhub-key",
      "model": "hunyuan-t1-vision-20250916",
      "base_url": "https://tokenhub.tencentmaas.com/v1",
      "protocol": "openai"
    }
  ],
  "permissions": {
    "allow": ["shell(npm run *)", "read"],
    "ask": ["shell(git push *)"],
    "deny": ["shell(rm -rf *)"],
    "sandbox": {
      "shell(go test *)": {
        "sandbox_mode": "workspace-write",
        "network": false,
        "writable_roots": ["/tmp"]
      }
    }
  },
  "workspaces": [
    {
      "path": "/home/me/other-project",
      "access": "read-only"
    }
  ],
  "jev": {
    "api_key": "apikey-xxx"
  }
}
```

## Other installation options

The installer accepts `--version <tag>` and `--dir <path>`. To build from source, run `go build -o nekocode-tui ./cmd/tui` with the Go version in [go.mod](../../../go.mod). [Default installation](../USER_GUIDE.en.md)

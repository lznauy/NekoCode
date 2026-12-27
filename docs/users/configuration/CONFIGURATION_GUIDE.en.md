# Models, projects and permissions

[简体中文](CONFIGURATION_GUIDE.md)

## Configure models

Set `active` in `~/.nekocode/config.json` to `provider/model`, using the model ID or alias. Models in a provider share `base_url`, `api_key` and the default `protocol` (`openai`, `openai-responses`, or `anthropic`). Each model can be an ID string or an object. Use lowercase top-level keys and avoid duplicates. Inspect with `nekocode-tui model list --json` and switch with `/model`.

`context_window` takes precedence over the public catalog, built-in compatibility table and system default. Catalog entries match endpoint and model ID. Updates are cached for 24 hours and take effect at next startup. Set `NEKOCODE_MODEL_CATALOG_OFFLINE=1` for offline use. Leave `reasoning_effort` blank or use `auto` for the model default. `/effort` lists recognized settings.

All conversations use concise guidance. Repeated failures can trigger a hint. Ordinary checklists track progress, while goals and Super Agent retain delivery checks. Older guidance settings are ignored.

Under context pressure, the agent shortens older retrieval results with complete saved copies, starting with the oldest until the estimated token deficit is covered. The four most recent tool batches stay intact during this step. Summarization can still run if needed.

With `/goal delegate`, the model needs a successful tool receipt from the current run. A completion claim with only checklist updates, a failed final execution, zero selected tests or a pending process goes to review. A receipt establishes execution success. The model still judges relevance to the requested deliverable. Use `/goal check <command>` to supply an independent acceptance check.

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

One `image_understand_models` entry supports both `fast` and `accurate`. Choose any unique name. Both modes use the first entry by default. To keep using a specific vision service after upgrading, put it first.

If the vision model is already in `providers`, use an entry such as `{"name":"vision","model_ref":"my-provider/my-vision"}`. Replace the reference with the provider name and model alias (or model ID if unnamed). The entry inherits the endpoint, API key, protocol and model ID together. You cannot override them individually. Switching the active model leaves this reference unchanged. The example below shows a standalone connection.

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
      "name": "vision",
      "provider": "tencent",
      "api_key": "your-tokenhub-key",
      "model": "hy-vision-2.0-instruct",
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

The installer accepts `--version <tag>` and `--dir <path>`. To build from source, run `go build -o nekocode-tui ./cmd/nekocode` with the Go version in [go.mod](../../../go.mod). [Default installation](../USER_GUIDE.en.md)

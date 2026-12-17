# Using skills, roles and MCP

[简体中文](EXTENSIONS_GUIDE.md)

## Skills

Invoke a workflow with `$skill-name`. `/skills` lists available skills and loading errors. Built-ins include `hunt` for debugging, `think` for design, `check` for review and `skill-creator` for authoring. Place a skill directory in the project or user `.nekocode/skills/` and run `/workspace reload`. A project skill overrides a user skill, which overrides a built-in. Users must explicitly invoke `manual-only` skills. [Writing SKILL.md](../../developers/SKILL_GUIDE.en.md)

## Roles

`nekocode-tui role list` lists qualified IDs. Start a read-only session with `nekocode-tui --role builtin/explore` or select `builtin/coder` for coding. To continue under another role, start it in the original project and open the session with `/sessions`. The new role gets public conversation text and its own tools and skills. Raw tool output, historical images and todos remain scoped to role and version. [Author roles and inspect dependencies](../../developers/AGENT_GUIDE.en.md)

## MCP services

Put the following definition in `~/.nekocode/.mcp.json` (user) or the project’s `.nekocode/.mcp.json`. A project definition replaces the entire user entry of the same name. `enabled: false` masks it. A role package’s own `.mcp.json` supplies services to roles that explicitly select them.

```json
{"mcpServers":{"documents":{"url":"https://example.com/mcp"}}}
```

Local stdio services use `command`, `args`, `env` and optionally `cwd`. The default working directory is the project root. Remote Streamable HTTP services use `url` and optional `headers`. The file limit is 1 MiB. Use `{"mcpServers":{}}` for an empty configuration. HTTPS is the remote default. Non-loopback HTTP requires `allow_insecure_http` and sends traffic in plaintext.

Models can use `capability(action=list, query="keywords")` to find ready tools visible to the current role. All words must match across the server name, tool name or description. Discovery returns up to 12 results and includes the input schema for a single match when it fits. Use `inspect` for a missing schema, or omit `query` for the full catalog.

### Remote MCP and OAuth

Inspect and toggle services with `/mcp`. Reload to retry failed connections. Authorize with `/mcp-login documents`, cancel a pending login with `/mcp-cancel documents` and remove local credentials with `/mcp-logout documents`. OAuth uses PKCE and requires a browser on the same machine. It waits up to five minutes at `/oauth/callback`. Preconfigured clients can set `oauth_client_id`, `oauth_client_secret`, `oauth_callback_port` or `oauth_client_metadata_url`. Credentials are isolated by service and source in the private user directory.

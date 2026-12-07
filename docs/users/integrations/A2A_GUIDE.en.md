# Working with remote agents over A2A

[简体中文](A2A_GUIDE.md)

## Call a remote agent

Configure remote aliases for the default role in `~/.nekocode/.a2a.json`. Supply either `base_url` or a full `card_url`. Named v2 roles publish inbound capabilities through `a2a.skills` and currently cannot dispatch outbound tasks.

```json
{"agents":{"reviewer":{"base_url":"https://review.example.com","bearer_token_env":"REVIEW_TOKEN"}}}
```

1. Enter `/a2a reload`, then `/a2a check reviewer` to inspect the card, interface and authentication. `/a2a setup` shows the path and examples. Invalid or duplicate configuration disables external agents until corrected and reloaded. Persist a change with `/a2a enable reviewer` or `/a2a disable reviewer`.
2. Ask reviewer to review material in Standard mode. Include the context it needs because its workspace is separate. Inspect skills and input formats with `a2a_agents`. `a2a_task` accepts `text`, a `data` object or `data_json`, and a `file` (URL or Base64), up to 1 MiB combined. Set `wait_for_completion` to request a completed result.
3. Use the returned `ref` for status, replies and cancellation. Supply `context_ref` to send a new task in the same remote conversation. `/a2a tasks` lists the latest 20 references for the current session and role. `/a2a status <ref>` can read saved terminal results (up to 8 MiB each). For authorization, use the remote channel and ask the user to confirm. After a lost connection, check the message ID before resending.

The client selects the first compatible HTTP+JSON, JSON-RPC or gRPC interface in card order. Discovery is anonymous by default. Use separate `card_auth` for a protected card. Task credentials go only to same-origin endpoints. Options include `api_key_env`, `api_key_header` and separate `tls` or `card_auth.tls` settings for `ca_file` and paired `cert_file` / `key_file`. Relative paths start at the config directory. References bind the address and credential configuration. Rotating a token in the same environment variable preserves existing references.

`bearer_token` and `api_key` accept literal secrets and store them in plaintext in the config file. For an `_env` field, set the variable before startup and enter only its name in JSON. Disabling an alias blocks new remote requests. Already accepted work may continue. After changing address or credential source, verify the target before using new references.

## Start a receiving daemon

[Configure a model](../USER_GUIDE.en.md), then run the following from the source checkout. The startup directory becomes the workspace. Use `-role` to select a role manifest.

```sh
export NEKOCODE_DAEMON_TOKEN='replace-with-a-strong-token'
go run ./cmd/daemon -a2a -addr 127.0.0.1:8765
```

From another terminal, check `http://127.0.0.1:8765/.well-known/agent-card.json`. Behind a reverse proxy, advertise `-a2a-url https://agent.example.com/a2a`. Forward the card and `/a2a/`, retain authorization and version headers and the body, and disable SSE buffering. Non-loopback listeners require a token. Restarting the daemon invalidates its Task and Context mappings. [Request and interaction protocol](../../developers/A2A.en.md)

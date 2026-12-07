# Troubleshooting by symptom

[简体中文](TROUBLESHOOTING.md)

Record the version, client, project directory, session or run ID and first error. Reproduce with minimal input in the same directory, then enable model features, tools or extensions one at a time. Remove credentials, authorization headers and private conversation from shared logs.

| Symptom | What to check |
| --- | --- |
| Model request fails | Send plain text first. Check model, `base_url`, protocol, credentials, quota and provider error. Restart after editing the main config. [Model settings](../configuration/CONFIGURATION_GUIDE.en.md) |
| Missing extension | Use `/skills` for parsing errors, `/mcp` for connections and `/workspace reload` to reload. Check the role with `role inspect <id> --as main` or `--as delegated`. Restart after changing the main role manifest. [Extensions](../configuration/EXTENSIONS_GUIDE.en.md) |
| Tool denied or waiting | Check mode, approval card and hooks. Have the current executor reread the file before editing. Keep headless stdin open and answer control requests. Use `/tasks` to distinguish queued and running work. Check side effects before retrying. |
| Shell domain restrictions block access | Check exact domains and redirect targets. `required network isolation unavailable` means required isolation could not be established. [Egress restrictions](../../developers/NETWORK_EGRESS.en.md) |
| History or rewind fails | Check the v4 session, active slot and manifest from one backup, and original `checkpoints/.auth-key`. Back up the affected data before restoring. [Session recovery](../daily/SESSION_GUIDE.en.md) |

Use `run_id` to correlate tool start, completion, cancellation and failure. For hook diagnostics, run `rg 'hook_audit|hook_command|hook_resolved' ~/.nekocode/logs/`. Include expected and actual results, minimal reproduction and steps already tried. [Support](../../policy/SUPPORT.md) · [Private security reports](../../policy/SECURITY.md)

# Local data directories

[简体中文](DATA_DIRECTORY.md)

User data lives under `~/.nekocode/`. Project configuration reads `NEKOCODE.md` and `.nekocode/` in the startup directory. The index searches parent directories for a project marker, so its root can differ when starting in a subdirectory. [Path helpers](../../../internal/fs/fs.go)

## User directory

| Path | Contents and effect of removal |
| --- | --- |
| `config.json`, `.mcp.json`, `.a2a.json`, `connect.json` | Model and permission settings, shared MCP, remote agents and chat connections. `skills/`, `roles/` and `memory.md` hold personal extensions and memory. |
| `sessions/<id>/` | `session.json` points to the active `messages.0.json` or `messages.1.json`. `transcript.jsonl` holds full history and `transcript.idx` can be rebuilt. Removing the manifest, slots or transcript loses session data. |
| `sessions/<id>/runs/` | Per-run events, timings, tool statistics and token usage. Records expire and cannot be rebuilt from the transcript. |
| `role-results/`, `a2a/`, `background.json` | Within each session, these hold role-specific output, remote references and results, and background task and review state. |
| `checkpoints/` | File snapshots and the `.auth-key` signing key. Keep them together for rewind. |
| `tmp/images/`, `worktrees/` | History may reference original images and worktrees may contain unapplied changes. Inspect before cleanup. |
| `credentials/mcp/`, `permissions/` | Removing credentials requires a new login. Persistent grants use a hash of the absolute project path. `locks/` also holds pending configuration writes. |
| `exports/`, `logs/`, `sandbox/` | Conversations can be exported again. Removing logs loses diagnostics. The sandbox directory can be recreated. |

## Project directory

The project’s `.nekocode/` holds `roles/`, `skills/`, `.mcp.json` and the generated `index.db`. Teams can share roles and skills. MCP environment values can contain credentials. Share a redacted example and have users copy it to `.mcp.json`. Rebuild the index with `/index rebuild`.

## Subtask sessions

`sessions/<parent-id>/subagents/<task-id>/` contains the subtask manifest, message slots, transcript, attempts and results. `observation.json` is a rebuildable summary cache. `.active.lock` prevents duplicate execution. Tool output is readable through committed references. [Session recovery and backup](../daily/SESSION_GUIDE.en.md)

# Writing and debugging hooks

[简体中文](HOOK_GUIDE.md)

A Go host loads v1 configuration with `LoadPluginHooks` and registers entries with its Policy. Create `hooks.json` and `hooks/protect-env.js` to check the target before a write. `matcher` matches the entire tool name using a Go regular expression. `timeout` is in milliseconds.

```json
{
  "version": 1,
  "PreToolUse": [
    {
      "id": "protect-env",
      "mode": "guard",
      "matcher": "write|edit",
      "hooks": [
        {
          "type": "js",
          "path": "hooks/protect-env.js",
          "timeout": 1000
        }
      ]
    }
  ]
}
```

```javascript
function hook(event) {
  const filename = String(event.args.path).split(/[\\/]/).pop();
  if (filename === ".env") {
    return {decision: {action: "reject", reason: "Use the example configuration file."}};
  }
  return null;
}
```

Default clients and v2 roles do not scan for `hooks.json` automatically. Register it in the host and check the result with `/hooks active` or `/hooks PreToolUse`. Go hosts can also register a `policy.Hook` directly. [Plugin configuration contract](../../agent/policy/internal/plugin/README.md)

## Events, decisions and state

`SessionStart/End`, `RunStart/End`, `UserPromptSubmit`, `PreModel` and `Stop` cover session and model lifecycle. `PreToolUse` can reject a call. `PostToolUse` and `PostToolUseFailure` observe outcomes. `PostToolBatch` includes blocked calls. `FileChanged` observes actual changes by built-in write/edit tools. Other events include `SubagentStart/Stop` and `PreCompact/PostCompact`.

A failing `guard` rejects the action. A failing `observer` records a diagnostic. Decision precedence is stop, reject, continue. All hints survive. Actions within an entry run in order against a state snapshot. Their `state_patch` changes commit after the entire entry succeeds. JS gets a fresh VM per invocation. Each entry can store 256 items and 64 KiB in `state.ints` and `state.strings`. Ordinary state resets per run and session state per session.

Explicit guard mode is valid only for `UserPromptSubmit`, `PreModel`, `PreToolUse` and `Stop`. Without a mode, only `PreToolUse` and `Stop` default to guard failure handling. An explicit observer returning a control decision produces an error.

### Observe approvals and denials

`PermissionRequest` and `PermissionDenied` are observational. In `args`, `call_id`, `source` and `tool_args` identify the call, approval or denial source and argument snapshot. `kind` and `approval` describe the requested scope. Parent observers distinguish subtasks by `actor_id`. Mode filtering and ordinary tool failure do not emit permission denial events.

## Command actions and diagnostics

Commands run in the plugin root, read one JSON event from stdin, write results to stdout and diagnostics to stderr. Output defaults to JSON. Use `output_format: "text"` for a text hint. Nonzero exit is a failure. JS and configuration are limited to 1 MiB each. Actions default to 5000 ms, with a 60000 ms maximum and a 30-second event budget. Command streams are limited to 4096 bytes each. Structured results cannot be truncated.

Check registration with `Policy.Inspect()` and correlate `hook_audit`, `hook_command` and `hook_resolved` by `run_id` and `evaluation_id`. Reload and register after editing JS. [Runnable Go host](../../examples/hooks-guard) · [Event and result types](../../agent/policy/contract/types.go)

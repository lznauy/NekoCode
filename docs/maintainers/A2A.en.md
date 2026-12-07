# Maintaining the A2A adapter

[简体中文](A2A.md)

The [daemon](../../cmd/daemon/a2a.go) mounts and protects routes. The [adapter](../../runtime/a2aapi) owns Task-to-Run and Context-to-Session mappings, event projection and bounded storage. [Client wire protocol](../developers/A2A.en.md)

## Session and interaction handoff

Select the session and start its run atomically through Runtime. Restore the prior session during cleanup, using `CaptureDraft` for an empty draft. Preserve a committed selection on restoration error. Try a new session only for uncommitted failure. Block new runs on total failure until an explicit session selection. Read trailing warnings after the `WaitRun` barrier.

After `INPUT_REQUIRED`, the monitor tracks replies from other clients. A new send or cancel pauses and joins the monitor first. Each request releases only its own reservation. Resolve concurrent prompts by interaction ID in order. Subscribe to change notifications before reading the snapshot and retain the entry through terminal delivery. Disconnecting ends only that subscription.

## Retention and cleanup

- Retain up to 256 tasks, evicting the oldest terminal task first. Each allows 100 historical messages and 16 MiB, within a 64 MiB store. Trim disposable history first. If still over budget, cancel the run and store a minimal failure.
- Retain up to 64 contexts, evicting the oldest idle entry outside the selected session. Rotate sessions at 128 turns or 1 MiB of input when possible. Retry pending deletions before startup and refuse new sessions when the backlog reaches 64.
- Test committed and uncommitted restore errors, cross-client approvals, duplicate replies, storage failure, disconnected subscriptions and delivery after eviction. `assistant_reset` replaces the original artifact. Deliver confirmed output even if no more deltas arrive.

```sh
go test -race ./runtime/... ./cmd/daemon
go vet ./runtime/... ./cmd/daemon
```

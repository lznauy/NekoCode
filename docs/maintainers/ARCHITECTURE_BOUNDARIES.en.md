# Architecture boundaries and state ownership

[简体中文](ARCHITECTURE_BOUNDARIES.md)

`protocol` defines shared values, events and host contracts. Bot and Agent stay independent of Runtime and clients. Runtime core depends on a runner and explicit service groups. `runtime/standard` and `runtime/agentrunner` connect domain implementations. Transports validate input and project events. `go test ./internal/architecture` checks local imports and off-platform files. [Module map](ARCHITECTURE.en.md)

## Runs, sessions and configuration

- `runtime/standard/internal/viewmodel` uses only `runtime/api` for runtime contracts. The settings view and executor share the sandbox declaration and deep-copy editable values. Round trips preserve the distinction between unset `outbound_domains` and an explicit empty list.

- Clients in one app share one runtime. The run lock protects callback binding and restoration. Models and tools inherit the earlier constructor or caller deadline. Steering replaces the current attempt and cancellation prevents subsequent attempts. `ExecutionIdentity` is observational. Each owner allocates its run, task or attempt ID. Identity grants no permissions.
- `ApplySessionSettings` calls `ModelsServices.SelectSessionModel(name, effort)` under the mutation lock. The host validates the target model and effort together and must leave both unchanged on error. Runtime updates permissions only after success. An empty model name keeps the current model, a `nil` effort keeps the target profile’s setting, and an explicit empty string restores automatic reasoning.
- ACP reads the active selection and permissions from the runtime. `Runtime.SelectSessionModel` changes the temporary model or reasoning effort without writing to disk or touching permissions. On a session switch, ACP saves the current settings and restores the target session’s settings. A failed restore must succeed before new work can start.
- The session owns temporary model and per-profile reasoning choices. Settings edits and disk merges use saved preferences. A persistent change saves only the requested preference before updating the live agent. Clone config before validation, write a private sibling temporary file, sync, close and rename.
- A model switch rebuilds the agent with the current session’s usage. A [full configuration reload](../../internal/app/bot.go) also preserves audit records and loaded skills whose workflows are unchanged. A previous read cannot authorize an edit by the new executor. Session switches restore the target session’s snapshot.
- [internal/slash](../../internal/slash) preserves whitespace inside arguments and defines session write and background admission rules for built-in commands. The registry determines which commands exist. Unregistered slash input remains ordinary text. Skills use a separate `$` namespace.
- [internal/command](../../internal/command) binds each handler to its execution policy at parse time. Commands and menus receive only a context and the original argument text. Settings and menus share read operations. Callbacks run after the bot and registry locks have been released. Runtime handles its own commands and checks active goals against the current session.
- A command can need the session writer without changing history. Model preferences go to configuration only. Work mode changes commit with the session snapshot, and readers see the committed value. Goal, fork and rewind commands own their saves. `/worktree apply` saves a snapshot only after opening a checkpoint. A failed preflight or empty patch leaves unsaved conversation history untouched.
- The TUI routes immediate and queued client commands through the same handler. The queue also checks the session and waits for an idle runtime. Asynchronous refreshes target the active menu, and selecting a command leaves draft images with the composer.
- Task lists carry prompt previews. History maps each assignment to the original prompt of its own attempt using the transcript sequence. If a first-checkpoint interruption left no prompt, keep the recorded message. Runtime notices, updates and evidence reads retain their original records.
- Each session owns an `executor.PermissionSource`. At submission, `ChildPermissions()` captures the originating session's live source so revocations also reach queued tasks. Rebinding the same session preserves pending approvals. A session switch or mode change invalidates them. A full configuration reload revokes full access across sessions. Removing the judge also revokes automatic approval.
- One background input queue retains the original caller and budget across retries. The coordinator records the outcome before releasing the foreground reservation. One scheduler timer handles polling and retries. Extra wakeups cannot postpone a poll or advance a retry.
- Session managers copy snapshots on input and output. v4 checks revision, appends the transcript and commits the manifest under a cross-process lock. Conflicts return `session.ErrSessionConflict`. `MutationCommitted()` distinguishes pre-commit and post-commit errors. Publish the actual binding and error after a committed change. Restore usage by replacing totals and resetting the turn baseline.
- `connect.FileStore` compares each IM channel’s `_revision` under a file lock. Refresh a stale snapshot for the same channel. Other channels can commit independently. Background execution, notification and review have separate state. [Subtask handoff](../developers/AGENT_HARNESS.en.md) · [A2A lifecycle](A2A.en.md)

## Model context, sampling and compaction

Shared providers take per-call `RequestOptions` for output and reasoning overrides. Each physical request gets its own call ID. Main agents, subtasks and compaction share `llm.ReadStream`. A late normal completion cannot overwrite truncation or refusal. Text deltas are previews. Replace them with confirmed messages by ID and deliver the true terminal result after retraction.

`PrepareRequest` and automatic compaction share a pressure threshold. Under pressure, first try an artifact checkpoint that needs no model call, then summary compaction and a final budget check. Preserve the prefix otherwise. Validate deferred replacements as one net size change before committing. Back up the manifest and active slot before summary commit. Preserve the original active context on failure. Allow up to 250 ms for trailing usage after cancellation.

Compaction preserves the current user turn and paired tool calls. Pack the old archive and messages chronologically. Split oversized records on character boundaries and identify their original digest. Allow up to eight batches and eight physical calls, including empty-response retries. Each batch must return a complete nonempty `<summary>`. Check revision and candidate budget under lock before committing. Cancellation, concurrent input, overflow or malformed output leaves context uncommitted while actual calls remain metered.

## Files and processes

Read evidence is scoped to the executor, workspace and file version. Editing an existing file requires that executor’s valid read. Reread a missing path before recreating it. Rewind checks the whole target batch and containing directories before mutation and reports actual changes on failure. Shell, external editors and MCP have independent side effects. Directory observations, artifact paths or other agents’ reads cannot authorize writes.

The registry owns managed processes. Wait/watch waits for output or exit events. Cancelling the call ends the wait only. Record a known exit code, wait timeout, observation failure and unknown process state distinctly. The process owner handles close and explicit stop.

## Plans and closeout

The only local import allowed in the root protocol package is the standalone `protocol/todo` package. Existing Go callers can keep using `protocol.TodoItem` and the original transition functions. Checklist steps do not start workers. The host owns pending work. In a single run, switching plans preserves each plan’s correction count. Advancing the completed-step count replenishes that plan’s budget.

The agent checks failed updates, unfinished work, preserved files and goal feedback in order. A handoff can defer unfinished steps. Forced delivery never starts another model call. See the [schema measurements and model trials](../../evals/docs/architecture-comparison.md).

## Execution evidence and references

The executor creates a receipt for a physical tool call. Permission denial, mode rejection and pre-dispatch cancellation record non-execution separately. Previews, denials and synthetic terminal updates cannot create successful receipts. Transport events carry delivery snapshots and the transcript owns the canonical record. Report execution, history persistence and recording outcomes separately. `evidence_incomplete` marks a gap and cannot authorize replay.

Only bounded references to tasks, skills, artifacts and recent receipts enter the model context. `evidence` reads execution records. `context_refs` looks up admitted skills and OutputStore artifacts by original sequence. Recheck scope and current read permissions on lookup. A ready skill means the host accepted its full text. Deferred, failed, incomplete or absent metadata cannot imply ready. Lookup does not verify comprehension, test success or unchanged file contents. [Tool queries](../developers/TOOL_GUIDE.en.md)

Preserve source, field and reason for Policy, Profile and Skill loading failures. Distinguish valid, optional-missing and invalid entries. Exercise concurrency, legacy data, cancellation, storage failure and partial commit through real entry points in regression tests. Adapters use existing events and public DTOs.

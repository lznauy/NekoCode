# Changelog

[简体中文](CHANGELOG.md)

## Unreleased

## v0.7.1 - 2026-12-07

- The terminal renders inline and display LaTeX and preserves literal LaTeX in code. Desktop development and packaging moved to `nekocode-desktop`, which uses Headless for streaming, approvals and resume. Its `legacy-embedded-gui` tag retains the previous settings editor, MCP login, skills and background task center.
- Go hosts can expose read-only services independently. HTTP hosts declare `memory`, `command_menu` and `session_messages` separately. Headless observation can stand alone. To publish commands in `server.info`, declare `CommandMenu: true` and provide a root menu.
- Set `runtime.Input.ScheduleGoalContinuations` and `EnsureSessionIdentity` explicitly when needed. Both default to false. HTTP `source.kind` labels provenance only. `Modes.Resolve` alone supports one-turn Plan. Pending Super Agent reviews wait for a capable host.
- **Go API migration.** Use `protocol.ValidImageAttachments` and `runtime.SummarizeObservedRun(snapshot).State` in place of `runtime.ValidImageAttachments` and `runtime.RunStateOf`. Desktop-only methods `SetSelectedSkillIfCurrent`, `ResumeSessionIfCurrent` and `SessionSelectionSequence` were removed.
- Replace `toolutil.GetFileMode` with `os.Stat`. Editors that used `DetectLineEnding` or `RestoreLineEndings` should preserve untouched line endings. Replace `fs.WriteFileWithDir` with explicit directory and file permissions, or `fs.WritePrivateAtomic` for private state.

## v0.7.0 - 2026-12-06

- **Upgrade.** Fresh TUI installations default to English. Use `/language zh` or `/language en` to switch immediately and persist the choice. Replace direct `todo_write` calls with `todo_create` and `todo_update`. Existing permission rules and `builtin/todo_write` role entries cover both tools.
- Go callers should register `todo.CreateTool` and `todo.UpdateTool` in place of `todo.TodoWriteTool`. `checkpoint.Manager.Activate` now returns restore errors. `contextmgr.Manager.AddSkillWorkflow` returns the workflow message sequence.
- Browse commands with `/` or `/help`. `/im` and `/worktree` group channel and worktree actions. `/connect` and `/disconnect` still work. Alt+T or `/turns` shows tool inputs and results per turn. Alt+P or `/todos` shows outcomes and blockers.
- Ctrl+G opens task controls for appending, stopping, inspecting, retrying review, searching and exporting output. `/tasks-stop` previews the affected session work. The Shell processes tab links recent output and exit status back to the originating turn. A missing exit record is shown as unknown.
- Narrow terminals wrap Chinese text, inline code and long approval commands correctly. The split-screen question cursor stays visible. Compaction streams its summary and retains partial text on error.
- Plans have stable step IDs and support sequential or independent updates. Resumed tasks retain their original plan. Background work follows its owning session’s approval mode. Lowering it prevents access to private history created with higher privileges.
- Fixed stale restored session lists, task summaries and history. Run lists can be rebuilt from journals. Named-session checkpoints no longer collide and failed checkpoint reads can be retried.
- Local edits preserve neighboring line endings, Linux extended attributes, ACLs and hard-link relationships. Ambiguous overlapping edits and unsafe hard-link edits return errors.
- Index queries work from project subdirectories. Go workspace and CommonJS resolution, cross-window updates, interrupted rebuilds and cancellation while waiting for a writer were fixed. LSP diagnostics retain the right version and mixed-line-ending positions. Hover can restart a crashed server.
- Desktop fixed duplicate Enter submissions and stale task-history/search responses. Partial output remains visible with errors. Usage read failures leave controls available. OpenAI-compatible streaming/cancellation and Anthropic reasoning-signature replay were fixed. ACP preserves code whitespace and argument types. A2A retains partial results and ignores late cancellation after completion.
- Telegram preserves long command output, question keyboards and current pairing. Feishu falls back to plain text and reports delivery failures. WeCom checks pairing before delivering queued messages. The installer rejects empty downloads, directory targets and missing option values. Evals moved from contract v6 to v9. Rerun both baseline and candidate.

## v0.6.9 - 2026-11-30

- Separate sessions can run Standard turns and background agents concurrently in one workspace. Built-in file tools coordinate by file across processes. Reread changed or deleted paths before editing or recreating them, including images and PDFs. Goals can be inspected or paused during background work. Resume waits for the owning session’s tasks.
- Rewind prechecks all affected files and directories. Conflicting writes, replaced directories and unverifiable legacy checkpoints require review. Select the earliest desired checkpoint to restore a deleted directory in one pass. Verified legacy directories lacking permissions use 0700 on Unix. Rewind and patch application share directory locks.
- Outbound task and discovery credentials accept `bearer_token` or `api_key` directly, or their `_env` variants. Direct credentials are stored in plaintext in the local configuration.

## v0.6.8 - 2026-11-30

- **Migration.** Sessions and compaction backups now use v4. Export public text from v3 with `nekocode-headless session export SESSION_ID` and start a new session with `/new`. Restore a v4 manifest together with its active message slot. Move user MCP definitions to `~/.nekocode/.mcp.json`, remove `mcp_servers` from main config and log in again for older source-unbound credentials.
- Reapprove v3 project grants and run `/index rebuild` when prompted. A2A clients require 1.0 and event consumers 2.0. Pass an object array to `todo_write.todos` instead of a JSON string.
- v2 role packages share skills and scoped MCP methods between main and delegated use. A role change preserves public conversation and applies the new tools and instructions. Default sessions can toggle MCP and A2A services. Role sessions show their actual bindings. Mismatched remote contexts block repeat dispatch in the same turn.
- Cross-window checkpoint lists, rewind persistence, retries and bracketed directory names were fixed. Task history counts attempts, restored temporary sessions recover final answers, and clients track A2A session cleanup. Desktop fixed stale history and drafts and added keyboard support for prompts and deletion.
- ACP restores permissions and MCP after failed switches or interrupted replay. Headless reports option conflicts, missing run IDs and output failures, and exits 130 on cancelled stdin reads. Telegram avoids duplicate polling and misdirected replies. QQBot reports how to reset invalid legacy configuration.
- Eval contract v6 distinguishes requested tools from actual starts. Corrupt logs exclude affected cost metrics. Compare runs using the same contract.

## v0.6.7 - 2026-11-26

- Per-service `allow_insecure_http` enables plaintext MCP outside loopback. GUI saves and session attachment retain headers. Stdio discovery reads every tool page and full argument schemas. ACP advertises image input, accepts up to 20 MiB per image within the shared prompt limit, and keeps the connection usable after oversized input.
- Exit old clients before upgrading concurrent writers. Session saves detect conflicts, recover interrupted writes and version older sessions on save. TUI windows merge input history, retry failed saves and associate reused tool IDs with the correct attempt.
- Cancellation and deadlines stop model retries and final compaction. Truncated tool calls and summaries remain incomplete. Started background work missing a receipt is retained for inspection. A2A queues parallel questions and approvals and preserves 64-bit IDs.
- Updated Gorilla WebSocket to fix weak client frame masking (GO-2026-6278). Release builds and tests use the tag commit and check desktop startup in a Linux virtual display. Evals exclude unreadable call-log metrics while retaining acceptance results.

## v0.6.6 - 2026-11-22

- Standard can batch up to 100 independent items, return ordered results and resume one item. Foreground subtasks can hand back progress and a task ID after waiting on an unchanged process.
- Tab queues subsequent TUI messages. Shift+Tab edits the session-local queue. Ctrl+J inserts a newline. Switching sessions or exiting clears the queue.
- Goal acceptance requires actual Go test execution. Use `/goal check --test TestPaymentRetry ./payment` to require a named test. If a model returns no answer after tool use, the agent attempts a partial summary and retains unfinished todos.
- File and directory grants show their scope. A temporary file or saved output can receive a file-only grant. Cancelling parallel children invalidates their pending approvals.
- Headless can allocate parallel steps within a model-call budget and reports remaining handoff and coordination capacity. Results distinguish partial work, step limits and call limits. The `long-projects` suite adds `field-atlas` and `relay-station` for recovery, delegation and integration.

## v0.6.5 - 2026-11-20

- `/goal <objective>` permits up to three automatic continuations per start or resume. Inspect, pause, refine or confirm criteria with `/goal`. Use `/goal check <command>` for a successful exit or `/goal delegate` for explicit model judgment. Repeated accounting and idle polling do not count as progress.
- Tags can be edited during a run. Fixed input deletion and wide-character cursor positioning. Restore can recover unindexed checkpoints. Model timeouts fail the run, unanswered input can roll back after compaction and parallel calls with the same ID retain their own previews and results.
- Python traceback changes across repeated shell commands show exception type and location. Telegram retries failed preview updates and chunks final replies. WeCom routes queued work by run ID and can restart failed subscriptions.
- Added `goal-checkpoint`, `goal-night-shift` and `release-window` acceptance scenarios. Eval contract v5 fixes protocol call counting. Compare costs under one contract. Historical trials retain their frozen verifier.

## v0.6.4 - 2026-11-19

- A standalone `Preserve files: a.json, b.json` directive checks digests at start and delivery, including early termination. Stale edits show matching line ranges. Read-required write failures retain a reusable draft in the executor’s workspace.
- Table tasks reconcile grouped counts and totals against source rows. Machine-readable requests default to the requested body. Completed shell commands return short previews with full output references. Missing temporary files point to shared scratch space. Browser checks wait for asynchronous elements without replaying actions.
- Vision requests share HTTP 429 cooldown by endpoint, model and credentials. Session records support 32 MiB entries and correct CRLF offsets. Dynamic daemon ports report their actual address. Replacing a web image label preserves draft text.
- Added 25 evaluation scenarios and cost-per-success reporting including failed attempts. Eval contract v4 requires Linux and Bubblewrap user namespaces for isolated verification. Host `PYTHONOPTIMIZE` cannot disable acceptance assertions.

## v0.6.3 - 2026-11-18

- In `/sessions`, press r to edit a tag, Enter to save, Esc to cancel, or save an empty tag to clear it. Existing IDs and history are preserved. Desktop refreshes tags without losing the active conversation or draft.
- Narrow lists truncate tag labels by display width and keep action hints. Mode changes, unrelated deletions and failed saves preserve tag editing. Successful `/model`, `/effort`, `/mode` and `/permission` changes update the status bar. Queries, errors and connector feedback remain visible.

## v0.6.2 - 2026-11-17

- Start the daemon with `-a2a` for opt-in A2A 1.0 HTTP+JSON. Configure `NEKOCODE_DAEMON_TOKEN` for authenticated use. The server publishes an Agent Card and supports text, streaming, status, cancellation, approvals and questions. A2A closes its lifecycle before restoring the foreground session. Super Agent returns a `start_run_in_session` error.
- Context windows, output limits and reasoning settings use explicit configuration, a bundled models.dev snapshot and defaults. Regenerate online or offline with `scripts/update-model-catalog`. TUI and GUI model settings use the same catalog.
- Handle explicit incomplete-search, unknown-diagnostics and invalid-image errors in integrations that formerly treated empty results as success. `glob` validates paths and prunes unrelated subtrees. LSP checks identifier boundaries and offers `occurrence` on ambiguous matches.
- `diff` shows trailing newlines, supports cancellation and rejects special files and inputs over 64 MiB. `image_gen` validates inputs and actual image content, preserves recovery across model switches, and rechecks current permissions when saving.
- `web_fetch` uses literal `keywords`. `grep` accepts integer `context`, `before` and `after`. `read` defaults to 500 lines. Shell wait diagnostics describe service probes. Question, task, delivery, capability and MCP tools gained stricter validation.

## v0.6.1 - 2026-11-15

- Local WSL screenshot paste uses `powershell.exe` on PATH with Windows interoperability enabled. Alt+V works when the terminal handles Ctrl+V. `read` returns image metadata. Use `image_understand` for content and its model list for discovery. Anonymous compatible services can omit `api_key`.
- New background attempts default to 12 ordinary model turns and batch review. Choose `review_policy=immediate` for staged decisions. Resume preserves review policy. Handoffs distinguish complete, continue, blocked and decision, and separate unfinished work from verification gaps. Only successful upstream work satisfies dependencies.
- Canonical results are immutable per task and attempt. Notifications carry bounded previews and pagination binds to one result. Admission, dependency changes and appended instructions persist before publication. Cancellation does not wait on disk. Fixed result-read races, late events, retired usage and restart recovery without replay.
- Incremental todos have stable IDs and retain unsubmitted steps. At the automatic continuation limit, the answer includes outstanding work. Successful resume activates the original plan. Notifications constrain updates to their own plan and report how to retry a mismatched ID. `task_result` accepts consistent paging fields. `task_list` returns valid pages within 16 KiB.
- Long tool histories can be compacted within a single request while retaining call/result pairs. Shared model-call budgets reserve capacity for handoff and coordination and include vision usage. Missing usage is marked unknown. Agent replies omit decorative emoji while preserving requested source and data.
- Successful edits can provide evidence of the current file version. External changes or eviction of the receipt require rereading. Large diffs become artifacts. Shell scratch and caches are executor-scoped. Symlinks, file descriptors, local services and indirect commands receive stricter checks.
- Credential redaction covers tool output, process streams, saved results and logs. MCP bounds malformed frames and retries process-tree cleanup. Pasted images bind to the originating draft and session. WeCom chunks at UTF-8 boundaries and retries only unconfirmed chunks. Telegram honors server retry delays and cancellation.
- Headless routes background approvals, questions and automatic coordination independently of foreground completion. HTTP caps bodies at 1 MiB and limits admission time. Accepted runs have an independent lifetime. TUI details show elapsed time and GUI approvals explain indirect commands.
- Python end-to-end evals add traces, independent acceptance, accounting, historical rechecks and version comparisons. Go prompt evals moved to `evals/prompt_evals/`. CI includes offline eval tests and Windows entry-point cross-builds.

## v0.6.0 - 2026-11-12

- **Upgrade.** Build with Go 1.26.11 or later. This release addresses GO-2026-6859 in `net/http` and updates `golang.org/x/net` to v0.62.0 for GO-2026-6866 and GO-2026-6860.
- Sessions remember Standard, Plan or Super Agent independently of approval mode. Use `/mode` or Ctrl+O. Plan permits approved read-only tools. Super Agent delegates execution to its executor. Accepted background work survives foreground cancellation. Use `task_cancel` or `/tasks-stop` to stop it. Changes already made remain.
- Restart does not replay interrupted work. Inspect side effects before resuming. Resume older explore/coder tasks in Standard. Super Agent accepts executor IDs only and older tasks missing a capability ceiling need a new task. Eligible executors can snapshot staged, unstaged and non-ignored new files into isolated worktrees. Inspect and apply their changes explicitly.
- Background tasks gained submission, dependencies, directed follow-ups, cancellation, result reads and review retries. Separate worktrees and read-only tasks can run concurrently. Shared writes were serialized in this release. Tasks retain their dispatched model, tools and MCP bindings while following the parent session’s approval mode.
- Fixed receipt recovery, sequence ordering, duplicate terminal events, cross-session actions, paging, usage accounting, deletion retries and symlink checks. Plans persist pending, active, completed, blocked and cancelled steps. Completion checks preserve outstanding work, bound retries and report sync failures. Group notifications include pending counts and paged immutable results. Handoffs record verification scope, entry points and gaps.
- Repeated anonymous shell requests can reuse a compatible active process. `process wait/watch` waits for host events or cancellation. A wait timeout leaves the command running. Context pressure can shorten older artifact-backed results while retaining calls, failures and retrieval references. Reuse existing tasks for continuous work.
- Web search adds Exa/Tavily selection, domain filters, deduplication and cooldown. Fetch and extraction distinguish empty, failed and truncated responses. Public URL, redirect and actual connection checks preserve the network boundary during recovery.
- The TUI task overlay adds a process page, tool details, paging and follow controls. Approval cards improve spacing and risk labeling. GUI adds task archives, queued demands and pending-request previews and fixes duplicate sends, cancellation races and session switches. Runtime, HTTP and Wails expose matching task-management APIs.

## v0.5.9 - 2026-11-05

- `deliver_file` defaults to the originating connector. Local requests specify a target. Only `connector:"*"` broadcasts. File delivery validates a regular file inside an authorized root, limits reads, uploads a private snapshot and reports successes and partial failures. Text `read` is capped at 64 MiB. Text, image and PDF reads reject special files.
- Injected delivery tools now survive registry and model rebuilds without losing skills, capability or profile discovery. Bounded MCP summaries enter dynamic context only on change. Built-in coder/explore add index, LSP, tree and diff. Plan permits index and diff queries. Index reports unavailable or invalid queries separately from no matches.
- Subtask persistence excludes nonserializable callbacks. Activity and details retain partial results, recent output and reasoning. Fixed selection, resizing, paging, refresh and retry behavior. Questions match complete labels first and accept only unambiguous prefixes.
- Feishu invalidates old connections after credential changes, clears bindings for changed App IDs and rejects stale pairing. Telegram commits offsets and pairing against current configuration. All four IM channels clean up rejected image downloads. QQ fixes reconnection, shared configuration and log rotation.
- SSE handles multiline data, trailing usage, cancellation, truncation and in-stream errors. ACP and Headless share cancellable stdio. MCP stdio handles notifications and unsupported server requests and joins readers on cancellation. Grep validates context arguments, glob enforces workspace scope, background Git diff restricts external hooks/filters, and plugin copying preserves executable permissions and rejects special files.

## v0.5.8 - 2026-11-04

- **Permissions migration.** Remembered grants move to `~/.nekocode/permissions/<project-path-hash>/permissions.json`. Old project-local grants are neither loaded nor migrated. Storage is protected from writes, unsafe mounts and symlink replacement. Unreadable or invalid records block affected operations. Cross-process locking merges saves. Explicit denials take precedence.
- Clients show the backend’s available one-time, session and project grants. Remembering binds the actual command, target and capabilities, including explicitly granted `process.host`. Structured compound commands and Jev decisions retain their true outcome. A pending approval is bound to the session, project, mode and file target.
- File rules check both requested and resolved paths, including proxy targets, image directories and both diff inputs. Previews check permissions before reading and are invalidated on scope changes. Preview and execution argument copies prevent cross-call interference.
- Approval and question prompts queue independently and handle cancellation, duplicate replies and reentrant callbacks. TUI switches and deletions clear stale input, preserve current prompts and improve narrow-screen scrolling, token wrapping and history paging.
- The index fixes TSX parsing, Go types, Python/Rust imports, duplicate declarations and nested call ownership. Old or incomplete index formats trigger a rebuild.

## v0.5.7 - 2026-11-02

- Compaction processes the whole selected history in window-sized batches and commits only after all batches and final budget checks succeed. `context_refs` retrieves earlier admitted skills and stored outputs within executor scope. Bounded recent evidence references replace full logs in ordinary requests.
- Editing requires a valid read of the current file version in model context. Changes and compaction may require rereading. Actual calls and permission retries have separate execution receipts. `evidence` can inspect a specific child attempt. Handoffs can cite receipts as evidence of execution. Save or recording failures report incomplete history.
- Logs correlate run, task and attempt. Child summaries preserve steps and completion, cancellation, failure, step-limit or incomplete status without changing parent totals. Pre-dispatch blocks and cancellations record non-execution separately, including optional Headless/ACP metadata. Fixed cancellation during final saves, proxy target reporting and dispatch after cancellation.
- Todos distinguish pending, active and completed work. Six tool-executing turns without a successful update trigger a request-local reminder. A failed model request preserves the opportunity. Final tool-free synthesis omits it.
- **Go migration.** Cache APIs are `Lines(path, version)` and `Put(path, lines, version)` with a SHA-256 `[32]byte` version. Replace split reference callbacks with `ContextReferences(ctx, sessionID, kind)`. Empty kind returns skill/artifact references and `evidence` returns receipts. Wire additions are optional. Downgrading and rewriting sessions can discard newer metadata.

## v0.5.6 - 2026-11-01

- Approval cards show the source, matched rule, exact remembered rule and project scope. In auto mode, Jev can approve a complete dynamic shell command without a second prompt. Explicit ask/deny wins and failed judgments are visible.
- GUI stop waits for admission, cancellation acknowledgement and termination. Approval and question dialogs wait for backend confirmation and allow retry. Session loads, skill selection and menus ignore stale responses. IME confirmation no longer submits. Narrow layouts, copying, image-load diagnostics and tool previews were fixed.
- TUI task details load complete input on demand. Full event queues disconnect subscribers. GUI and TUI resubscribe and reconcile terminal state from snapshots or cancel and request a retry. Resumed subtask accounting now includes usage without cache reports.
- Rebuildable session metadata caches reduce full manifest reads. Checkpoints compare files in bounded buffers. Connector writes merge atomically. MCP closes replaced connections outside the management lock. The index handles renamed, removed and newly moved directories.
- Updated built-in check/hunt guidance for follow-up work, authorized fixes and verifying callers. Added independent `evals` behavior tests with offline fixtures and explicitly configured live models, without reusing app credentials.

## v0.5.5 - 2026-10-29

- **Configuration migration.** Replace top-level `models` with `providers` and `flash_model` with `compaction_model`. Provider entries share URL, key and protocol. Models may be ID strings or objects with aliases and overrides. The old fields are rejected, as are unknown, repeated or incorrectly cased top-level keys. GUI updates active and compaction references when aliases change.
- `/fork` copies history, summaries, loaded skills, owned images and outputs. Usage restarts. Workspace files remain shared and child tasks, processes, grants and checkpoints stay behind. `isolation: worktree` creates a separate Git checkout from the current commit in this release. Inspect, apply or remove it with `/worktree`. Resuming reuses it. Profiles may select a configured model by reference.
- `outbound_domains` limits native Linux shell HTTP/HTTPS by exact approved domains and rejects private destinations or unavailable isolation. New approval-request and denial hooks observe main and child actions. Plugin hook files and JS `readFile` use bounded, root-scoped regular-file reads.
- `/index status` and `/index rebuild` expose watcher state, backups and cross-instance rebuild locking. `/plugin check` validates without running hooks or connecting MCP. `/skills` reports loading errors. Manual-only skills require user invocation. Unsupported execution fields fail validation.
- `-p`, `--print` and `exec` support one-shot text or JSON, piped input and resume. `--output-schema` validates final JSON and returns `structured_output` on success, with distinct failure/cancellation exit codes. IM connector menus and MCP login, reconnect, cancellation and logout controls were added.

## v0.5.4 - 2026-10-26

- `bot/policy/contract` shares hook events and results between engine and adapter. Config must declare `version: 1`. Enabling plugins registers their hooks. Load and validation errors appear in management views. Policy evaluation accepts cancellation and settles outgoing session hooks before switching.
- Hook evaluation is serialized and reports per-run counters for evaluations, hints, stops, blocks, failures and denials.
- Pending designs moved to `docs/plan/`. The home page and user guide document indexing, sandboxing, shared entry points, `/tasks` and `/workspace`. Installer docs clarify the bundled v0.4.2 checksum and required release sums elsewhere. Added an English home page and documented the separate startup and index roots.

## v0.5.3 - 2026-10-25

- Active context uses two message slots and a checksummed descriptor. Metadata-only changes avoid rewriting messages and unchanged snapshots skip writes. Compaction backups use the same layout. Unchanged checkpoint manifests skip writes and no-op cleanup commits the index before removing snapshots.
- Subtasks persist their own history, output, `title` and `resume_id`. `task_list` and Runtime expose paged tasks, attempts, history, output and filtered events. Ctrl+G or `/tasks` opens an event-driven overlay with periodic reconciliation, summaries and paged detail.
- Improved narrow-screen layouts, borders, scrolling, previews and loading indicators. Fixed resume-before-validation changes, false busy locks, stale states, lost failure summaries, repeated usage, wrong-page retries and late responses. Bounded event queues and task lists protect memory. Replay assigns sequence numbers before filtering legacy records by cursor.

## v0.5.2 - 2026-10-24

- JSONL history now pages through a rebuildable disk index. Resume loads active context, export streams full history and failed saves can retry without duplicate appends. Paging and session changes share locks. TUI loads a bounded history window in the background and caches message rendering. Desktop renders thinking content only when expanded.
- Replay and run views have byte budgets. Startup decodes only the newest run and loads others on demand. Archive replay has its own buffer. Fixed recording handle cleanup, metrics write errors and retained references after eviction.
- The index commits symbols, references and content hashes per file, updates changed files, batches filesystem notifications and can rebind unresolved or changed references. Parser queries are cached and native resources released. Added standalone `cmd/headless` without TUI rendering dependencies and backward-compatible paged history callbacks.

## v0.5.1 - 2026-10-21

- Vision turns use streaming on compatible endpoints, disable unnecessary reasoning where supported and default to 1024 output tokens (up to 4096 through `max_tokens`). `image_understand.paths` accepts up to four images, 20 MiB combined, alongside single-image `path`. Each image is checked and approval binds the set.
- Updated Go to 1.26.10 for GO-2026-6809 in `crypto/x509`. Builds read the fixed toolchain from `go.mod`.
- **Go migration.** Use `runtime.New(runner, ServiceGroups)`, grouped service callbacks and `AgentRunner.ServiceGroups()`. The flat `Services`, `Grouped()` and `NewWithServices` interfaces were removed. `Execute` and `PrivilegedFunc` return `(core.ToolOutput, error)`. Use `Text` and separate `Artifact` metadata.
- Tool output uses byte budgets and stored full results. Repeated limiting reuses the original artifact. Deferred results restore by net batch size, including failure/completeness metadata. Skills are marked loaded only after delivery. Instructions over 16 KiB are rejected. Main agent, child and synthesis perform at most one compaction per prepared request. Partial, failed and cancelled tools retain output and underlying errors.
- Config saves clone, validate and atomically replace without breaking symlinks. Model and effort changes save before application. Reload retains skills, audit and total usage and resets turn baselines. Timers stop after finalization. Restores replace completion totals and committed restore failures report the actual session binding and preserve the recovery journal.

## v0.5.0 - 2026-10-18

- Runtime groups services by domain, adds capability discovery, session settings, run observation and authenticated HTTP management with route contract tests. Adapters share versioned event and reset semantics. Architecture and data guides describe ownership and dependency direction.
- Session snapshots are independent copies. Workspace identity and access checks cover tools, search, indexes, LSP, media, sandbox paths and explicit output directories. Provider calls accept per-request options. Streaming recognizes DSML calls and avoids displaying incomplete protocol text.
- Centralized tool authorization, event recovery, recording retention and cross-client session behavior gained regression coverage. Linux releases add verified UPX compression and headless/sandbox startup smoke checks.

## v0.4.9 - 2026-10-17

- Jev-safe calls in auto mode can proceed through the requested sandbox grants without a redundant prompt. The risk judgment focuses on irreversible data damage. Explicit ask/deny still wins. Exact `process.host` grants can be remembered. Fixed lost safe decisions and compound pipelines inheriting unrelated read-only grants.
- Interrupting a turn retains already executed tool calls and results so subsequent turns can account for actual changes. Explicit user denial is reported distinctly and tells the agent not to retry.
- All four IM channels accept images. Telegram and Feishu send native images, while WeCom and QQ return paths. Headless gained cwd-scoped image paths, ACP accepts base64 image blocks, and HTTP `POST /input` accepts labeled `images`. Runtime stages connector images by session and selects native vision or tool-based reading.
- `deliver_file` sends authorized workspace files up to 50 MiB to Telegram or Feishu through `protocol.FileDeliverer`. At this release its omitted target broadcast to supported connectors. Feishu delivery and connector start/stop now synchronize access.
- Startup restores the latest ten runs immediately and loads older batches in the background. Event recording prunes inactive batches after 30 days and oldest batches over 500 MiB. Fixed double-recording, missing short histories, ordering across overlapping batches and diagnostics leaking into the TUI.
- Reasoning-only empty answers can retry with thinking disabled and restore the previous setting. Telegram reports failed photo downloads. Headless image inputs over 20 MiB fail explicitly. Updated `golang.org/x/net` to v0.60.0 and the Go toolchain for GO-2026-6617.

## v0.4.8 - 2026-10-07

- Model `vision` is a tri-state override. Explicit true/false takes precedence over the built-in capability table. Clipboard images are scaled to a 1568-pixel long edge, encoded as JPEG quality 85 if opaque or PNG with transparency, and GIFs keep their bytes. Requests reuse stored image bytes.
- OpenAI sends `image_url` parts and Anthropic sends base64 blocks. Unreadable images are logged and skipped. Compaction stays text-only. Attachment envelopes preserve paths across model switches, enabling tool-based reading when native vision is unavailable. Native image token estimates use width × height / 750.
- MCP OAuth follows safe redirects while preserving methods, checking every hop and limiting redirects to five. GET can redirect normally. POST follows only 307/308. Compaction prechecks small windows and disables GLM thinking where supported, with clearer empty-summary errors.
- If a failed first model call or compaction produces no response, roll back the unsent turn before retrying. Fixed duplicated version prefixes and terminal error styling.

## v0.4.7 - 2026-10-01

- Configuring `image_understand_models` enables `image_understand` with compatible OpenAI or Anthropic providers and size-aware image preparation. TUI and desktop accept clipboard images and show `[Image #N]` in drafts.
- Temporary attachments are scoped to sessions with path, size and count checks. `input_accepted` transfers ownership. Control commands, failed sends and stops preserve unsent drafts. Deletion, discarded drafts and cleanup reclaim unused files.
- Fixed attachment handling during TUI history browsing, IME input, local commands and placeholder edits. Desktop synchronizes session switches, send state and cleanup errors. Cross-language tests cover limits. Workspace and symlink checks prevent out-of-scope access.

## v0.4.6 - 2026-09-24

- Optional TypeSafe Jev uses `jev.api_key` or `TYPESAFE_API_KEY` to filter low-relevance context before compaction. `/permission auto` classifies unmatched shell commands and web URLs. Explicit rules take precedence. Dangerous, uncertain or unavailable judgments follow approval rules. Disabling Jev returns auto to manual.
- TUI displays trusted judgments and authorization links. GUI settings expose the key, endpoint, model and retention threshold. Empty summaries retry once and report failure while preserving cancellation and usage accounting.
- Remote MCP adds Streamable HTTP with OAuth discovery, Authorization Code + PKCE, dynamic or preregistered clients and fixed local callback ports. `/mcp` shows definitions, origins, disabled services and live state, with login, cancellation and logout. Credentials are scoped by service, project and client. Refresh rotation and reauthorization are supported.
- MCP replacements connect outside the lock and publish atomically. A failed replacement preserves the working service. Closing or cancelling stops pending connections. Fixed refresh, parallel authorization, logout and config view races. HTTPS or loopback HTTP, redirects and actual dial addresses are checked. Tokens and response bodies are excluded from diagnostics.
- Stdio `command` and remote `url` are mutually exclusive. The browser and NekoCode must run on the same machine. Legacy HTTP+SSE and server URL elicitation were unsupported.

## v0.4.5 - 2026-09-19

- The launch directory supplies `NEKOCODE.md` to the main agent and subtasks across compaction. Project `.nekocode/.mcp.json` entries replace whole same-name global definitions. `cwd` configures subprocess working directories and `enabled:false` masks a service. Skill precedence in this release was project, user, plugin, built-in.
- `/workspace` shows sources and errors. `/workspace reload` prepares changes outside locks and publishes a complete snapshot between tasks. Healthy unchanged MCP services stay connected and failed services retry. Skill commands publish atomically and callbacks run outside registry locks.
- Restore checks saved `cwd` and rejects other projects or missing metadata. Project instructions grant no file access, shell `cd` does not change config roots, and an instance stays bound to one project. Agents can request a narrowly scoped missing capability.
- Shadowed MCP definitions retain their own identity and can reappear after an override is removed. Revoked connections stay revoked. Plugin snapshots no longer share mutable enabled flags.
- The repository ignores local `.nekocode/` runtime data. When sharing MCP config, commit a redacted `.mcp.example.json` and copy it locally. It is not loaded automatically.

## v0.4.4 - 2026-09-17

- Added ACP v1 stdio for editors, WeCom long-connection pairing, faster startup and compaction, improved checkpoints and TUI session deletion. `nekocode-headless/2` supports one-shot or FIFO turns, approvals, questions, interruption, steering and explicit shutdown.
- Headless advertises available model, permission, session, extension and rewind methods and reports child output, real step counts, stop reasons and approval denials. Runtime events add complete assistant messages, child output, run summaries and structured tool input with numeric precision. Reliable subscriptions close on overflow.
- Subtasks use a profile, skills and prompt. Built-in `coder` can write and `explore` is read-only. Task-specific skills supply research, diagnostics or verification. The index adds `callers:<symbol>` and `callees:<symbol>`.
- **Go migration.** Replace tool/subagent callbacks with `RunHost.Step(protocol.StepEvent)` and `runtime.Manager` with `runtime.Runtime`. Replace `AgentType` with `Profile`, use `RunConfig.Profile/SkillContents`, pass `TaskSpec` to `TaskRunner` and replace `Skill.AgentType` with `Skill.AgentProfile`. Migrate task JSON from `type/thoroughness/prompt` to `profile/skills/prompt`.

## v0.4.3 - 2026-08-09

- Environment, todos and runtime policy become appended user-state snapshots. Hints are separate and request-scoped. Full-summary compaction replaces prior tiers. `auto_compact_percent` defaults to 80. Turn detection skips hidden context, hint and rewind messages but retains actual rewind facts for summaries.
- **Migration.** Use `/new` in place of `/clear`. `/rewind` restores files and records a workspace event. Move any top-level `context_window` override to the model entry. Update call-log consumers to the `total`, `in`, `cached`, `new`, `out` and `reasoning` schema. Source builds require Go 1.25.12.
- Call logs report latency, time to first token, model, protocol, requested/effective effort and usage per request. Prompts, response bodies, credentials and raw provider fingerprints are omitted. Endpoint origins and safe error classes remain. TUI shows per-turn usage, hit rate, occupancy, compaction headroom and workspace changes. Command-only runs have no new telemetry.
- `/effort` selects model-supported levels. Unknown models expose Auto and Off appears only where supported. OpenAI and Anthropic share normalized reasoning and usage types. Saved reasoning is replayed only where required, including signed Anthropic blocks and DeepSeek tool-call turns. Unified model profiles define windows and capabilities. Unknown windows default to 128K.
- GUI model settings show effective windows and optional overrides without saving automatic values. Changes recalculate window and effort. TUI menus use the real command registry, avoid chat noise and handle narrow screens. System messages preserve blank lines.
- OpenAI `[DONE]` and Anthropic `message_stop` finish a stream immediately. Restores keep the current model window and reset calibration. Cancelled runs record final telemetry. Rewind cache invalidation, text and hidden events derive from structured `Changes`.
- Request construction now returns `ModelRequest` and logging accepts normalized `StreamUsage`. Fixed repeated hints after restore/truncation, stale command telemetry, renamed model references and missing Wails bindings. Added bilingual project pages and community policies. CI adds GUI, website, ShellCheck, link and vulnerability checks. Releases publish checksums, SBOM and provenance.

## v0.4.2 - 2026-08-04

- OpenAI-compatible providers preserve the position of dynamic system content. Environment, todos and hints stay near the end, improving prefix cache reuse. Freeze the skill list within the session and rebuild it on start, new/clear or restore. Restore reinstates loaded markers.
- Read DeepSeek’s reported `prompt_cache_hit_tokens` and `prompt_cache_miss_tokens` before deriving values. Context layers are ordered by stability. TUI `/context` colors system, tools, todos, skills, remaining space, cache and subtasks while IM output stays plain text.

## v0.4.1 - 2026-08-01

- Short shell commands return directly. Long commands become session-owned processes managed by `process` with event-driven wait, watch, list and stop, output limits, hard timeouts and cleanup. Without `shell.timeout_ms` they may continue until exit, explicit stop, session close or app shutdown.
- Workspace grants are bot-local and temporary paths session-scoped. Stop owned processes before session changes or sandbox permission changes. File reads, writes and previews use request workspace permissions. `web_fetch` validates the actual connection IP independently of process proxy settings.
- Split static prompts from dynamic environment. Restore applies current rules and interrupts preserve committed messages and tool results. Improved compaction boundaries, failure handling and child role guidance. Child agents receive current workspace state.
- Tool schemas support enums, typed array items, nested objects and required fields. Both provider adapters assemble multipart system context consistently. Approval failures and one-time grant behavior are clearer. TUI command suggestions complete arguments without sending. Shell/process output strips terminal escapes and improves long-output previews.
- **Go migration.** Construct built-ins with `catalog.NewToolbox` and close with `Toolbox.Close`. Replace `session.Manager.Resume` with `Load` then `Activate` around fallible cleanup. Handle errors from `Bot.NewSession` and `ShellTool.Shutdown`. Replace `prompt.Builder.Build` with `BuildStatic` and `BuildEnvironment`. Use registry-local `workspace.Manager` and pass a structured array to `todo_write.todos`.

## v0.4.0 - 2026-07-31

- Introduced Runtime and interaction layers to separate the bot from clients. Moved the TUI entry point to `./cmd/tui`. Improved command hints and fixed UI output disappearing when a session was cleared.

## v0.3.3 - 2026-07-12

- Added rules, workspace and sandbox permission layers, a Flatpak desktop GUI and skill management. Edits use content anchors and improved diff previews. Added the question tool, MCP management and context compaction. Fixed stdout/stderr drain races and terminal-width message layout.

## v0.3.2 - 2026-06-21

- Maintenance release with no user-visible changes.

## v0.3.1 - 2026-06-16

- Updated the TUI hashline styling, fixed bugs and corrected CI build paths.

## v0.3.0 - 2026-06-12

- Split the LLM packages, simplified the agent and integrated plugins, MCP and hooks. Rewrote the edit tool. Added Plan mode, hook hints, model switching, Jimeng text-to-image and the cindex code index. Improved context cache reuse. Pure Go SQLite removed its CGO dependency.

## v0.2.0 - 2026-05-11

- First NekoCode release with a TUI, bot core and agent loop. Shell, file and web search tools support parallel calls. Added subagents, task decomposition, todos, skills and structured memory summaries.

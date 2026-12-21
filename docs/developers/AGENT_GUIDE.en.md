# Writing a role package

[简体中文](AGENT_GUIDE.md)

Save this manifest as `.nekocode/roles/reader/role.yaml`. The directory name must match `id`. Install user-wide packages in `~/.nekocode/roles/`. One manifest can serve both a main session and a delegated task.

```yaml
schema_version: 2
id: reader
name: Reader
description: Review code and cite file locations.
instructions: Read the relevant files and distinguish verified findings from questions.
tools: [builtin/read, builtin/grep]
skills:
  - use: builtin/check
    load: on_demand
mcp:
  - use: user/handbook
    tools: [lookup]
    required: false
```

```sh
nekocode-tui role list
nekocode-tui role inspect project/reader --as main
nekocode-tui role inspect project/reader --as delegated
nekocode-tui --role project/reader
```

The default Standard agent can delegate with `task(profile="project/reader", prompt="…")`. Use qualified IDs for ambiguous names. Named main roles support Standard and Plan. A manifest with `model` restricts model selection. Delegated roles also receive a handoff tool. `run_as.delegated.allow_task_skills` defaults to false. Enabling it lets callers add model-invocable skills.

`max_steps` accepts 1–200. A delegated role defaults to 150 when omitted or zero. Use a configured reference such as `relay/fast-review` for `model`, or leave it empty to inherit the main model. `run_as.delegated.isolation` selects a shared workspace or worktree. Inbound `a2a.skills` entries supply `id`, `name`, `description` and `tags`.
### Read-only tool composition for a role

`max_tokens` caps cumulative input and output tokens per main run or child attempt. Requests stop when estimated input meets or exceeds the remaining budget. In-flight requests may overshoot. Omission inherits the parent limit. Zero disables the role limit. Negative values are invalid. A host `run_token_limit` still applies. Resume starts fresh accounting and child usage is not charged to the parent again. [Usage and overage](STREAM_JSON.en.md)

A foreground role in Standard mode can declare the following tools in its manifest.

```yaml
tools: [builtin/compose, builtin/read, builtin/grep, builtin/glob]
compose_max_calls: 24
```

Omit `compose_max_calls` for the default of 12. A role can set an integer from 1 through 48. The setting applies only to an enabled `compose` tool.

The model can call `compose(code=...)` with a synchronous JavaScript body. Return the result explicitly from the outer body, for example with `return main();`. A preflight check catches common omissions such as a trailing expression or a return confined to a nested function. For example, read a pointer and search its target.

```js
const next = tools.read("current.txt").match(/^1:(.+)$/m)[1].trim();
return tools.grep("release_id=", next);
```

Use `tools.readJSON(path)` for JSON files that fit in one native text read. It returns the parsed JSON value, consumes one read, and reports an error for invalid JSON or a partial read.

Call `tools.remainingCalls()` before starting a work unit that needs several reads. Each compose invocation starts with the role’s configured allowance. For two reads per pair, stop when fewer than two calls remain. Return the next index and partial totals as a JSON string, then pass them into the next program. Local variables only live within the current invocation.

Use `tools.read({path,startLine,endLine})` for targeted lines and `tools.grep({pattern,path,glob,before,after})` for contextual matches. Submit independent lookups with `tools.batch([{tool:"read",args:{path:"a.txt"}},{tool:"read",args:{path:"b.txt"}}])`. Results preserve input order and contain either `output` or `error`. Eligible reads run concurrently through the existing executor. The whole program shares one call budget.

By default, keep the returned string within 4 KiB. An oversized return reports an error with a quoted preview of its first and last 128 UTF-16 code units. The middle is omitted. If the needed evidence is missing from the preview, read the relevant range or return a smaller aggregate.

When a later step needs the full return, set `save_result: true` on the outer compose call. Returns up to 4 KiB stay inline. For larger strings up to 256 KiB the actor’s output store preserves the text with loaded credentials redacted and returns a bounded preview and file reference. Use read for a known line range, or grep the result file for a key such as a customer ID. The receipt suggests grep when the role can use it. Larger returns fail; reduce or split them.

For repeated read-only work, declare `compose_scripts` in the role YAML. A role with `builtin/compose` and `builtin/read` can add the following example and call `compose({"script":"count_items","input":"items.json"})`.

```yaml
compose_scripts:
  count_items:
    description: "Count entries in the JSON array at the input path."
    code: |
      const rows = tools.readJSON(input);
      if (!Array.isArray(rows)) throw Error("Expected an array");
      return String(rows.length);
```

Choose either `script` or `code`. A named script receives an optional string `input` (default empty, up to 8 KiB). Each role can declare up to eight scripts with role-style names (64 bytes), single-line descriptions (256 bytes) and JS bodies (8 KiB). Only names and descriptions enter the tool schema. Each call uses the role’s existing compose limits, permissions and return rules. Script changes affect the role configuration hash. Verify the script against representative data before reuse.

For fixed-format requests, scripts may declare two optional conditions. This example reads the file only when the latest user message contains the exact phrase “current period” and the input is C followed by four digits.

```yaml
compose_scripts:
  current:
    description: "Look up a customer in the current JSON table, e.g. C0001"
    requires_text: current period
    input_pattern: 'C[0-9]{4}'
    code: return JSON.stringify(tools.readJSON("current.json")[input] ?? null)
```

`requires_text` checks a case-sensitive substring of the latest user text in this run. Steering replaces that text. Quotes and negations can contain the phrase and paraphrases can miss it. Prefer a fixed task marker. With `input_pattern`, supply a string matching the entire Go regular expression. Each condition takes one line up to 256 bytes. An empty setting disables that check. A failed condition returns an error before JS or any reads. Use inline `code` when the task requires different rules.

Use the outer `record_label` argument to identify a batch, for example `{"record_header":"customer\trank","record_label":"May","code":"return tools.tsv([{customer:'A',rank:1}])"}`. Labels take one line up to 96 bytes. Enable `compose_records` and return a record object or TSV with a declared header.

After compaction the model can see up to four recent archived record labels and paths in save order. The catalog is limited to an estimated 512 tokens and a quarter of remaining capacity. A summary line already containing both path and label suppresses that entry in the request. Missing files, files outside the current role’s result directory and mixed-role contexts are excluded. Records describe historical results. Recheck them when sources change.

For saved records produced with native `read` inside `compose` (including `tools.readJSON`), the foreground agent checks input files for up to four visible records before the first request of a later run. Local SHA-256 comparisons use current workspace access and a shared 4 MiB data budget. Changed inputs prompt the model to recompute current values. Historical questions can still use the original table. Missing access, deleted inputs, exhausted budget and lost version information after restart produce an unverified notice. The version index stays in executor memory. If content changed and every input could be checked, the transient notice includes redacted requested paths for up to four distinct files when each path fits 96 bytes. The check grants no edit authorization.

Coverage is limited to files directly read by the program. Check data from searches, external services, indirect record dependencies and changes after the start of the run separately. Legacy records without dependency markers skip automatic checks.

For roles that query a computed table repeatedly, set `compose_records: true` in the role YAML and include `builtin/compose` in the role tools. Record returns are disabled by default. At invocation, set `save_result: true` and return the JavaScript object directly, e.g. `return {answer: reply, record: rows.join("\n")}`. Both fields are strings. The answer (up to 4 KiB) is delivered with a file reference. The record (up to 256 KiB) is saved even when smaller than 4 KiB. One keyed row per line supports later grep lookups. Plain string returns follow the size rules above.

When later steps depend on fixed columns, pass an outer argument such as `record_header: "customer\trank\tdifference"` (tab separators). Return a TSV string with named columns. If exactly the same columns appear in a different order, compose moves the corresponding cells in every row and reports the number of data rows. It checks the final redacted header, row widths and nonblank cells before writing. Missing, duplicate or unknown columns fail validation. A header alone represents zero rows. Errors identify the offending line. The workflow remains responsible for rank values, row counts and customer coverage.

Supplying `record_header` requests a saved file and makes `save_result` optional. Return `tools.tsv(rows)` for a file reference and data-row count, or `{answer: reply, record: tools.tsv(rows)}` to deliver an answer alongside the file. Explicit `save_result: false` conflicts with the header and fails before the program runs. For example, one row might be `{customer: "C0001", rank: 1, difference: 42}`. The formatter projects own properties by exact header name and emits the header and rows in order. Values can be nonblank strings, finite numbers or booleans. An empty array emits only the header. JavaScript can catch a missing-field error and repair the computed rows in memory. Formatting uses no child tool call; redaction and final validation still run on save.

For role-bound MCP services, `tools.capability` accepts native list, inspect and call arguments. Calls require a role-authorized method that the service explicitly marks with `readOnlyHint: true`. This is a server declaration about its own implementation. Normal method binding and approval checks still apply.

Each nested call returns ordinary tool text and goes through role, workspace and approval checks. The outer transcript record links child execution and denial receipts. Each program gets a fresh in-process QuickJS runtime with a 16 MiB JS heap, the configured child-call budget, a 15-second deadline, an 8 KiB source limit and a 4 KiB default inline return limit. Delegated roles and Plan mode use their existing tool sets.


## Binding skills and MCP

Qualify skills with `builtin/`, `user/`, `project/` or `self/`. `load: always` preloads the body. `on_demand` starts with a description and allows up to 16 KiB of formatted content. Dependencies are required by default. `required: false` allows a missing dependency to be skipped. `role inspect` checks the local manifest. Activation verifies MCP connectivity and selected methods. Missing required dependencies block startup. Restart after editing the main role manifest.

`self/` MCP comes from the role’s `.mcp.json`. `project/` and `user/` refer to their respective shared manifests. List allowed methods explicitly. Project and package stdio services run on the host. Interactive delegation can ask at startup. Main roles and unattended runs need prior approval. Run the first command to inspect the fingerprint, then the second after checking it. Use a qualified source for OAuth login too.

```sh
nekocode-tui role mcp-approve user/debugger self/dev-tools --as main
nekocode-tui role mcp-approve user/debugger self/dev-tools --as main --fingerprint <fingerprint>
nekocode-tui role mcp-login user/debugger self/docs
```

## Continue with another role

Launch the new role in the original working directory and select the session with `/sessions`. Role fingerprints use the parsed manifest and bindings. Comments and indentation do not change identity. Public conversation carries over. Private tool records, images and todos remain bound to role and version. Missing historical authorship or version cannot be inferred.

## Isolated worktrees

`worktree` starts at Git HEAD. Background `snapshot` also copies staged, unstaged and non-ignored untracked files. Resume reuses the checkout. `shared` operates in the parent workspace.

The main agent reviews and integrates changes with `worktree_diff` and `worktree_apply`. Pass `task_id` for one task or an ordered `task_ids` array with up to 32 distinct tasks. Workers receive the assignment title and prompt. Specify each worker’s files even when forwarding a shared request. Normally have the main agent handle shared registries and imports. Honor explicit requests for overlapping edits.

Follow each `next_cursor` as `cursor`. Apply with the same selection and the final page’s `patch_id`. Review again if the task list, order or patch content changes, including when applying only a subset. The combined review is limited to 64 MiB.

Before writing, the runtime checks every target in the batch against existing writable roots and both write and edit rules. A path outside those roots or requiring further approval stops the entire batch. Application proceeds in order. For divergent text, Git compares the initial task baseline, the current file and the task result in a three-way merge. Both single and batch `worktree_apply` calls skip conflicting files and apply independent files. Git-detected renames keep both paths together. A partial result reports `partially applied` and the conflicting paths. If the combined patch fails its final preflight, the tool skips that task. Other errors stop the batch. Inspect per-task results even on error because successful changes remain in the working copy. Resolve only outstanding changes and test there. No commit is created. All applications share the turn’s rewind checkpoint.

A snapshot can include local additions and edits relative to its source HEAD. If a worker deletes one of these files or Git detects a rename of one, `worktree_apply` preserves the original and reports a conflict. File and directory replacements also stay pending to avoid applying only the deletion. When a patch includes unrelated changes, resume its worker to correct it and review the new patch.

Before applying a patch, the runtime checks that Git's checkout rules for each existing file can reproduce the bytes in the parent workspace. If line ending conversion would change local content, that path conflicts. The agent can still apply independent files. Manual application leaves the whole patch pending for review.

Use `worktree_verify(task_id)` when patch integration is unclear. On task or session deletion, the runtime only reclaims verified unchanged checkouts with no prior application record. Reserve `worktree_remove(task_id)` for explicit cleanup requests. It removes only clean checkouts and prevents resuming the task. Workers never receive these tools.

### External clients

Use the structured [HTTP API](RUNTIME_HTTP_API.md#task-worktrees) or [Headless control requests](STREAM_JSON.en.md#task-worktrees) for integrations. Text commands remain available across transports.

Send one slash command per run in the owning session. Use `/worktree list --all` to find the session and task IDs, then `/worktree diff <id>`, `/worktree apply <id>`, `/worktree verify <id>` or `/worktree remove <id>`. Use the raw task ID. These commands return text. Check the message for conflicts even when the transport reports success. The manual apply command uses the current patch without a digest. Slash commands and structured APIs apply a whole patch and write no files on a preflight conflict.

| Transport | Request | Result |
| --- | --- | --- |
| [HTTP](RUNTIME_HTTP_API.md) | POST `/input` with `{"text":"/worktree list"}` | GET `/events?run_id=<run_id>&replay=1`, read `system_message.payload.content` |
| [Headless](STREAM_JSON.en.md) | `{"type":"user","uuid":"wt-1","message":{"role":"user","content":"/worktree list"}}` | Read `message` on `type=system, subtype=message` before `result` |
| ACP | `session/prompt` with a single text block containing `/worktree list` | Read `agent_message_chunk` in `session/update` |

Application checks the diff first, retains the copy on conflict and creates a rewind checkpoint for nonempty changes. The diff limit is 64 MiB. `/worktree remove <id>` cleans up only a clean copy. `--discard` explicitly discards its contents. Active copies are locked. [Inspect and apply worktrees](../users/tasks/TASK_GUIDE.en.md) · [Subtask handoff](AGENT_HARNESS.en.md)

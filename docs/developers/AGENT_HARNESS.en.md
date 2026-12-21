# Subtask execution and handoff

[简体中文](AGENT_HARNESS.md)

## 1. Dispatch and step budgets

- **Foreground `task`**: Rejects background-only fields (`tool_scope`, `inputs`, `after`, `fork_from`, `review_policy`) and legacy `read_only`. Prefer parallel `task` calls for 2–5 distinct tasks; use `task_batch` for 5+ homogeneous items.
- **Background `task_submit`**: Accepts independent work. Resuming with `resume_id` preserves task ID, context, workspace, and capability ceiling (reusing the title when omitted). Tasks in the same workstream group under `plan_id` and share background slots fairly.
- **Progress checks & step caps**:
  - When `max_steps` is omitted, workers check for new progress every 12 regular turns and enter `progress_checkpoint` handoff if no new progress or active process remains.
  - Default background caps are 60 steps without a call/token budget and 150 with one; shared call budgets further bound defaults (minimum 12) without borrowing coordinator or handoff reserves.
  - Past the shared threshold, workers hand off if sibling tasks remain active under the same budget, or continue up to the hard cap when running alone with progress.
- **Arguments & retries**: Every tool call must be a JSON object with unique keys and nesting ≤ 64; malformed batches are rejected before execution. Two consecutive text-only turns switch to handoff mode; missed handoffs, field validation errors, and handoff JSON errors share up to 2 retries.

## 2. Handoff tool `nekocode_submit_result`

| `outcome` | Meaning and scheduling |
| --- | --- |
| `complete` | Scope finished; `unfinished` must be empty; eligible for batched review. |
| `continue` | Lists actionable `unfinished` items; omitting `next_action` still batches as partial for coordinator review. |
| `blocked` / `decision` | Must provide both `unfinished` and `next_action`; wakes the coordinator promptly as partial. |

- **Fields by execution mode**:
  - Background read-only: `outcome`, `summary`, `unfinished`, `next_action`
  - Background writable: adds `files`, `verification_checks`
  - Foreground sync: adds `evidence`, `evidence_ids` (up to 16, verified against task/attempt binding)
- **Validation rules**:
  - Every handoff requires `outcome` and non-empty text; background tasks may send prose alongside the handoff call and omit `summary`.
  - Each `verification_checks` entry requires `name`, `status`, and `evidence` (`not_run` when skipped), capped at 32 checks / 32 KiB combined.
  - Partial corrections use the reported path literally as the JSON key (e.g. `{"verification_checks[1].status":"blocked"}`) and cannot alter already-accepted evidence; undeclared fields are rejected.
  - For shared-workspace subagents, the runtime appends `[Workspace files modified: ...]` from executor `FileChanged` evidence for main-agent verification.

## 3. Persistence and retrieval

- **Immutable records**: Runtime persists attempt identity before starting a worker. Full records live under `background-results/` (8 MiB max each), while `background.json` holds references and bounded previews. Restarts rebuild committed settlements without replaying uncommitted runs.
- **Model-side queries**:
  - Complete handoffs expose `results[].result_ref`, which can be passed directly into downstream `inputs`.
  - Use `task_result`, `task_list`, `evidence`, and `context_refs` with the returned `next_call` unchanged until `has_more=false`.
  - Models use `plan_id` (`task_list` still accepts legacy `group_id` unless it conflicts); HTTP/Headless transports use `group_id`.
  - `task_list(attention_only=true)` and `GET /tasks?attention_only=true` filter before pagination, prioritizing approvals/questions and delivery failures. Repeated failed checks across 2+ adjacent attempts surface `same_issues_attempts`.
  - `group_review` aggregates `active`, `incomplete`, `pending_delivery`, `failed_delivery`, `without_checks`, `files`, and `isolated_file_tasks`; worker-reported files and checks do not prove worktree integration. [Coordination and paged reads](INTERACTION_MODES.en.md)

## 4. Go host contracts

- **Per-run options**: Pass `RunOptions` (`Delivery`, `Output`, `Interaction`, `ReviewGoal`, `OnGoalRetry`, `Preservation`) to `Agent.RunWithOptions`. Callbacks apply only to that run and are not inherited by subtasks via `context`.
- **Mode binding**: Direct executor callers bind policy with `restore, err := executor.BindInteractionMode(snapshot)` and `defer restore()` immediately on success.
- **Subtask permissions**: Set `cfg.ConfigurePermissions = parent.ChildPermissions()` on `subagent.RunConfig` so subtasks inherit submission-time rules and callbacks while tracking live permission mode changes on the parent session.

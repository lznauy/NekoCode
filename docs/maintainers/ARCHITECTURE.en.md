# NekoCode architecture

[简体中文](ARCHITECTURE.md) · [Maintenance baseline](ARCHITECTURE_BASELINE.en.md)

A request enters through a client, passes through Runtime and reaches the agent through a Runner. The agent calls the model, executes tools and consumes results. Runtime publishes events to clients and the bot persists session and workspace state.

```text
TUI / IM / Headless / ACP / HTTP / A2A
                  |
           runtime.Runtime
                  |
        runtime/standard or agentrunner
                  |
       internal/app -> agent
                     |-- contextmgr -> provider/llm
                     |-- policy
                     |-- tools
                     +-- subagent
```

## Directory migration

| Current directory | Responsibility | Previous location |
| --- | --- | --- |
| [cmd](../../cmd) | Launch nekocode, daemon and headless | cmd/tui moved to cmd/nekocode |
| [client/tui](../../client/tui) | Terminal interactions, internal task panel and transcript | interaction/tui |
| [adapter](../../adapter) | ACP, Headless, IM, HTTP and A2A transports | acp, headless, interaction/connect, runtime/{httpapi,a2aapi} |
| [agent](../../agent) | Loop, subagents, context, policy, prompts, modes and budgets | bot/{agent,contextmgr,policy,decision,prompt}, mode, util/modelbudget |
| [tools](../../tools) | Registry, executor, permissions, sandbox and implementations | runtime and builtin under bot/extension/tool |
| [provider](../../provider) | Model interfaces, clients, catalog and reasoning options | bot/{provider,modelcatalog,reasoning} |
| [extension](../../extension) | Roles, skills, MCP and A2A integration | Remaining packages under bot/extension |
| [session](../../session) | Persistence and checkpoints | bot/{session,checkpoint} |
| [internal](../../internal) | Application wiring, configuration, project services, logging and shared helpers | bot/core and related services, logger, util |
| [website](../../website) | Website sources and build | official |

The legacy `bot/*` and top-level `mode` packages have been removed. External projects should use `nekocode/runtime/standard` for runtime construction and configuration and `nekocode/agent/mode` for mode definitions. Go restricts access to `internal` packages. Run `go test ./internal/architecture` to check dependency boundaries.

## Where to read the code

| Entry point | Responsibility |
| --- | --- |
| [protocol](../../protocol) | Shared events, values and execution identities. |
| [runtime](../../runtime) | Run admission and cancellation, session selection, approval queues, events, recordings and connector lifecycle. `standard` assembles the full bot and `agentrunner` adapts a standalone agent. |
| [internal/app](../../internal/app) | Builds the model, context and constrained toolset. Wires configuration, sessions, extensions, subtasks and lifecycle. |
| [agent](../../agent) | Main loop, reasoning stream, tool feedback and final delivery. `internal/kernel` controls the loop and `subagent` runs independent tasks with resolved roles. |
| [agent/contextmgr](../../agent/contextmgr), [session](../../session) | Manage the model’s working context and durable session history, respectively. |
| [extension](../../extension), [agent/policy](../../agent/policy/README.md) | The extension manager assembles roles, skills, MCP and tools. Policy owns hooks, decisions and the tool ledger. |

## Agent file layout

Both agents use `loop.go`, `model.go` and `tools.go` for the execution loop, model calls and tool execution. Use lowercase filenames with underscores between words. Name files for their responsibility within a package, as in `contextmgr/history.go`. Group related files with a common prefix, as in `delivery_format.go` and `delivery_recovery.go`.

- The [subagent engine](../../agent/subagent/engine.go) creates each run. [Submission](../../agent/subagent/submission.go) handles corrections, [result](../../agent/subagent/result.go) builds return values and [checkpoint](../../agent/subagent/checkpoint.go) handles persistence and interrupted runs.
- [Request](../../agent/contextmgr/request.go) assembles model input. [Usage](../../agent/contextmgr/usage.go) tracks tokens and cache statistics. [Configuration](../../agent/contextmgr/configuration.go) manages model and prompt settings.
- Name package tests `<topic>_test.go`. Tests that need a live model use `<topic>_live_test.go` and the `harness_live` build tag. Put tests that exercise multiple modules through public APIs in [integration](../../agent/integration).

## Where to change behavior

| Question | Entry point |
| --- | --- |
| Can this turn finish? | [reviewAnswer and closeAnswer](../../agent/turn.go) handle candidate answers and forced delivery. [delivery](../../agent/delivery_format.go) interprets interactive formats. [modelbudget](../../agent/budget/delivery.go) estimates the final reply reserve. |
| How does the host configure a run? | [RunOptions](../../agent/run_options.go) resolves compatibility defaults at entry. Explicit fields take precedence. |
| Who owns a checklist? | [todo](../../protocol/todo) validates transitions. [Context manager](../../agent/contextmgr/todo.go) commits them. [Agent](../../agent/todo.go) bounds corrections per plan and checks worker activity before reopening an answer. |
| What does a worker submit? | [schema.go](../../agent/subagent/internal/handoff/schema.go) defines the fields for this run. [Validation](../../agent/subagent/internal/handoff/decode.go) and [correction](../../agent/subagent/internal/handoff/correction.go) share that definition. [Report text](../../protocol/handoff_text.go) owns the saved format and summary extraction. |
| Which task attempt is current? | [taskview](../../runtime/internal/taskview) merges recorded, live and scheduler state. Clients use `CurrentAttempt()` for current work and `LatestAttempt` for history. |
| Where do tool-specific rules belong? | [runner](../../tools/executor) separates execution, authorization, risk assessment and confirmation. [Compose table handling](../../tools/compose/internal/table) can be tested independently of JS. |

## Inside one turn

1. Runtime binds the session, source, run ID and mode snapshot. The runner sends deltas, tool steps, questions and approvals through that turn’s RunHost.
2. The agent drains steering input and invokes BeforeModel. Context prepares and budgets the request, then the provider streams the model response. Failed ordinary requests return an error after retries.
3. Tool calls pass mode, policy, permission, workspace and sandbox checks. The executor emits tool events, the ledger records outcomes and the next model call consumes feedback. [Work modes](../developers/INTERACTION_MODES.en.md) · [Tool development](../developers/TOOL_GUIDE.en.md)
4. BeforeStop checks the candidate answer. The main loop normally allows 150 steps, three consecutive text hints and two final-check corrections. Execution, settlement and persistence errors propagate to the caller.

## Request context and history

Requests assemble system instructions, memory, archived summary, active messages and runtime state in stable order. Memory and summaries are encoded as `context_data`. Changes to environment, todos or mode append a `runtime_context` snapshot. Request-scoped hints apply to the next response. Providers translate model-specific streams and cache data. Actual usage comes from provider reports.

Compaction replaces active context while the full transcript stays append-only. Resume, fork, rewind and asynchronous tasks have different state owners. Check the [state and consistency rules](ARCHITECTURE_BOUNDARIES.en.md) before editing those paths. [Embedding Runtime](../developers/RUNTIME_APP_GUIDE.en.md) · [On-disk data](../users/support/DATA_DIRECTORY.en.md)

# NekoCode architecture

[简体中文](ARCHITECTURE.md)

A request enters through a client, passes through Runtime and reaches the agent through a Runner. The agent calls the model, executes tools and consumes results. Runtime publishes events to clients and the bot persists session and workspace state.

```text
TUI / IM / Headless / ACP / HTTP / A2A
                  |
           runtime.Runtime
                  |
        runtime/standard or agentrunner
                  |
       bot/core -> bot/agent
                     |-- contextmgr -> provider/llm
                     |-- policy
                     |-- extension/tool
                     +-- subagent
```

## Where to read the code

| Entry point | Responsibility |
| --- | --- |
| [protocol](../../protocol) | Shared events, values and execution identities. |
| [runtime](../../runtime) | Run admission and cancellation, session selection, approval queues, events, recordings and connector lifecycle. `standard` assembles the full bot and `agentrunner` adapts a standalone agent. |
| [bot/core](../../bot/core) | Builds the model, context and constrained toolset. Wires configuration, sessions, extensions, subtasks and lifecycle. |
| [bot/agent](../../bot/agent) | Main loop, reasoning stream, tool feedback and final delivery. `internal/kernel` controls the loop and `subagent` runs independent tasks with resolved roles. |
| [bot/contextmgr](../../bot/contextmgr), [bot/session](../../bot/session) | Manage the model’s working context and durable session history, respectively. |
| [bot/extension](../../bot/extension), [bot/policy](../../bot/policy/README.md) | The extension manager assembles roles, skills, MCP and tools. Policy owns hooks, decisions and the tool ledger. |

## Inside one turn

1. Runtime binds the session, source, run ID and mode snapshot. The runner sends deltas, tool steps, questions and approvals through that turn’s RunHost.
2. The agent drains steering input and invokes BeforeModel. Context prepares and budgets the request, then the provider streams the model response. Failed ordinary requests return an error after retries.
3. Tool calls pass mode, policy, permission, workspace and sandbox checks. The executor emits tool events, the ledger records outcomes and the next model call consumes feedback. [Work modes](../developers/INTERACTION_MODES.en.md) · [Tool development](../developers/TOOL_GUIDE.en.md)
4. BeforeStop checks the candidate answer. The main loop normally allows 150 steps, three consecutive text hints and two final-check corrections. Execution, settlement and persistence errors propagate to the caller.

## Request context and history

Requests assemble system instructions, memory, archived summary, active messages and runtime state in stable order. Memory and summaries are encoded as `context_data`. Changes to environment, todos or mode append a `runtime_context` snapshot. Request-scoped hints apply to the next response. Providers translate model-specific streams and cache data. Actual usage comes from provider reports.

Compaction replaces active context while the full transcript stays append-only. Resume, fork, rewind and asynchronous tasks have different state owners. Check the [state and consistency rules](ARCHITECTURE_BOUNDARIES.en.md) before editing those paths. [Embedding Runtime](../developers/RUNTIME_APP_GUIDE.en.md) · [On-disk data](../users/support/DATA_DIRECTORY.en.md)

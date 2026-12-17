# Building a runtime application

[简体中文](RUNTIME_APP_GUIDE.md)

Use `standard.New()` for the complete application or `standard.FromBot(bot)` for an existing bot. For another inference engine, implement `Runner.Run` and pass optional services to `runtime.New(runner, services)`. To embed a NekoCode agent, construct it with the selected tools, model and context, then use `agentrunner.New` and `runner.ServiceGroups()`. [Complete example](../../examples/web-assistant/main.go)

Import `nekocode/runtime/standard` and call `standard.NewBotAt(dir)` to bind a bot to a project directory. Use `standard.WithBot(bot)` to enable default connectors and event recording, or `standard.FromBot(bot)` for the runtime alone. To list model options, call `standard.LoadConfig()`, check the error and pass `*cfg` to `standard.ConfiguredModels`.

## Minimal application

Subscribe before `StartRun` and filter events by the returned run ID. You can also read the terminal result with `LookupRun`.

```go
package main

import (
    "context"
    "fmt"
    "log"

    controlruntime "nekocode/runtime"
)

func main() {
    ctx := context.Background()
    runner := controlruntime.RunnerFunc(
        func(ctx context.Context, input string, host controlruntime.RunHost) (string, error) {
            output := "echo: " + input
            host.Text(output)
            return output, nil
        },
    )

    rt := controlruntime.New(runner, controlruntime.ServiceGroups{})
    defer func() {
        if err := rt.Close(); err != nil {
            log.Printf("close runtime: %v", err)
        }
    }()

    events, err := rt.Events(ctx, controlruntime.EventFilter{})
    if err != nil {
        log.Fatal(err)
    }
    runID, err := rt.StartRun(ctx, controlruntime.Input{
        Source: controlruntime.SourceRef{Kind: "cli"},
        Text:   "hello",
    })
    if err != nil {
        log.Fatal(err)
    }

    for event := range events {
        if event.RunID != runID {
            continue
        }
        switch event.Type {
        case controlruntime.EventAssistantDelta:
            fmt.Print(event.Payload.(controlruntime.DeltaPayload).Delta)
        case controlruntime.EventRunDone:
            fmt.Println()
            return
        case controlruntime.EventRunFailed, controlruntime.EventRunCancelled:
            result, _ := event.Payload.(controlruntime.RunResult)
            log.Printf("run stopped: %s", result.Error)
            return
        }
    }
}
```

`Input.Text` must be nonempty. `Source` and `Sender` label origin and identity. Set `EnsureSessionIdentity` if the host needs a session ID before execution and `ScheduleGoalContinuations` if it can receive automatic goal continuations. Both default to false.

## Output, interactions and optional services

- `RunHost.Text` and `Reason` send deltas. `StepActionChat` sends a complete message. Pair tool events by `StepEvent.CallID`. Read `ToolInput` for structured data and display `ToolArgs`. Project subtasks separately by `SubAgentID`. Stop using the host when Run returns.
- `Confirm` and `Ask` wait for a reply, cancellation or shutdown. UIs call `DecideApproval` or `AnswerQuestion` with the request ID. Discard old interactions after the run. Wait for terminal state and cleanup after cancelling.
- Supply mode, model, session, command, metrics or configuration services through `runtime.ServiceGroups`. Select client actions from `Capabilities`. `Modes.Resolve` alone can support one-turn Plan. Background coordination also needs `Modes.Current`. [Runner](../../runtime/api/runner.go) · [ServiceGroups](../../runtime/api/services.go)
- If a custom host waits on configuration locks or service startup, signal cancellation from `Lifecycle.BeginShutdown` and return immediately. Runtime waits for admitted operations and workers to finish before invoking `Lifecycle.Close` to release shared resources. The standard host supplies both callbacks.
- Capture the displayed session ID, including the empty ID of a draft. For passive completion, use `CommandMenu` to read command names and check the session before and after the lookup. Use `CommandMenuIfCurrent` to open menus, `StartRunIfCurrent` to submit and `SteerRunIfCurrent` to steer. If the session changes, discard stale choices and retain the draft.
- The unscoped `Runtime.ExecuteLocalCommand` has been removed. Use `ExecuteInteractiveCommandIfCurrent` for interactive commands or `ExecuteLocalCommandIfCurrent` for queued commands that require an idle runtime.
- For long conversations, `SessionHistoryWindow(before, limit)` pages backwards by raw sequence number. Start with `before = 0`. The offset in `SessionMessagesPage(offset, limit)` counts visible groups from the beginning. The standard host scans the transcript to calculate the total and returns an error if the read fails. Keep the two cursors separate. For raw records, migrate callers of `Bot.Conversation` to `Bot.HistoryPage` or `Bot.WalkSessionHistory`.
- To inspect a tool call, pass the `SessionCall` returned by `SessionTurns` to `SessionCallDetail` together with its session ID. Call IDs can repeat across runs. If the selected record has changed, reload the turn list and let the user select the call again.
- Custom hosts can use `runtime.ToolsServices{ShellProcessPage: bot.ShellProcessPage, StopShellProcess: bot.StopShellProcess}` for managed processes. The old `ShellProcesses` callback has been removed. Runtime passes a nonnegative offset and a page size of 1 to 1000. Return summaries in `Rows` and include the log tail and output path only in the requested process’s `Detail`.
- Register channels with `RegisterConnector` and manage them with `Connect` and `Disconnect`. Use `Events` for live updates and snapshots for startup and reconnect. Recorders store replayable events. Live context samples stay out of run journals. UIs sharing a runtime must distinguish session, run and source.

## Go hosts that manage their own sessions

`standard.New` and `standard.FromBot` handle session binding and checkpoint recovery. Hosts that call the underlying packages directly should follow this order.

- To **read history**, capture `history := manager.ActiveTranscript(ctxMgr)` while holding the session selection lock, then release the lock. Use `history.Walk(ctx, visit)` to stream messages or `history.Export(ctx, path)` in place of `Manager.ExportHistory` and `Manager.ExportHistoryContext`. To read a session before activation, use `snapshot.SavedTranscript()`. Both views include pending messages.
- For **exclusive sessions**, replace `checkpoint.Manager.ActivateForWrite` with `Activate(id, turns, next)`. This immediately recovers interrupted rewinds.
- For **shared sessions**, install the index with `ActivateView(id, turns, next)`. After acquiring the session writer lease, confirm the session ID again. Use `PrepareWrite(id, reserve)` in place of separate `RecoveryPaths` and `RecoverNewTurns` calls. Share the `reserve` callback with `RewindWithWriter`. It acquires workspace write access to the supplied paths and returns a release function on success or an error on conflict. Abort the write if recovery fails. Persist each recovered event before calling `AcknowledgeRecovered`.

Tool selectors that only display names can call `Executor.ToolNames()` or `Registry.NamesMatching(allow)` to skip schema generation. Hosts that drive an Agent directly can call `Agent.CompactAfterRun(ctx)` after closing the workspace checkpoint for the turn.

## Events and reconnection

Runtime lifecycle is `ready`, `busy` or `closed`. Each active run has its own state. `EventRunCancelled` is `run_aborted` on the wire. Reconnect from a RunSnapshot and use `Sequence` to locate subsequent events. A subscription using `EventFilter{Reliable:true}` closes on overflow. Handle reconnect and missing events. `RunResult.evidence_incomplete` marks incomplete persistence or recording and can accompany delivered output.

## Observing subtasks

Page through `Subagents` by parent session, query and state. Read attempts and history with `SubagentAttempts` and `SubagentHistory`. Subscribe with `EventFilter{SubAgentID: id}`. A queued placeholder has no attempt. The running event supplies the same task ID, `attempt_id` and increasing `attempt_seq`. Merge the two events, preserve committed terminal states and display corrupt records as unavailable. [HTTP API](RUNTIME_HTTP_API.md) · [Headless protocol](STREAM_JSON.en.md)

# Building a runtime application

[简体中文](RUNTIME_APP_GUIDE.md)

Use `standard.New()` for the complete application or `standard.FromBot(bot)` for an existing bot. For another inference engine, implement `Runner.Run` and pass optional services to `runtime.New(runner, services)`. To embed a NekoCode agent, construct it with the selected tools, model and context, then use `agentrunner.New` and `runner.ServiceGroups()`. [Complete example](../../examples/web-assistant/main.go)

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
- Register channels with `RegisterConnector` and manage them with `Connect` and `Disconnect`. Use `Events` for live updates and snapshots for startup and reconnect. Recorders store replayable events. Live context samples stay out of run journals. UIs sharing a runtime must distinguish session, run and source.

## Events and reconnection

Runtime lifecycle is `ready`, `busy` or `closed`. Each active run has its own state. `EventRunCancelled` is `run_aborted` on the wire. Reconnect from a RunSnapshot and use `Sequence` to locate subsequent events. A subscription using `EventFilter{Reliable:true}` closes on overflow. Handle reconnect and missing events. `RunResult.evidence_incomplete` marks incomplete persistence or recording and can accompany delivered output.

## Observing subtasks

Page through `Subagents` by parent session, query and state. Read attempts and history with `SubagentAttempts` and `SubagentHistory`. Subscribe with `EventFilter{SubAgentID: id}`. A queued placeholder has no attempt. The running event supplies the same task ID, `attempt_id` and increasing `attempt_seq`. Merge the two events, preserve committed terminal states and display corrupt records as unavailable. [HTTP API](RUNTIME_HTTP_API.md) · [Headless protocol](STREAM_JSON.en.md)

package foreground

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/connectors"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/runcontrol"
)

func TestRuntimeBindsItsOwnExecutionIdentity(t *testing.T) {
	var got protocol.ExecutionIdentity
	rt := New(api.RunnerFunc(func(ctx context.Context, _ string, _ api.RunHost) (string, error) {
		got = protocol.ExecutionFromContext(ctx)
		return "done", nil
	}), api.ServiceGroups{})
	defer testutil.Cleanup(t, rt.Close)
	caller := protocol.WithExecutionIdentity(t.Context(), protocol.ExecutionIdentity{RunID: "old-run", TaskID: "old-child", AttemptID: "old-attempt"})
	id, err := rt.StartRun(caller, core.Input{Text: "question"})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, id)
	if got != (protocol.ExecutionIdentity{RunID: string(id)}) {
		t.Fatalf("runtime inherited stale execution scope: %+v", got)
	}
}

func TestSubagentOutputCarriesAttemptAndTranscriptIdentity(t *testing.T) {
	rt := newTestRuntime(&testBot{})
	defer testutil.Cleanup(t, rt.Close)
	for _, action := range []protocol.StepAction{protocol.StepActionSubAgentText, protocol.StepActionSubAgentReason, protocol.StepActionSubAgentMessage, protocol.StepActionSubAgentReset} {
		rt.publishStep("run", protocol.StepEvent{Action: action, SubAgentID: "child", SubAgentAttemptID: "attempt", SubAgentAttemptSeq: 2, SubAgentMessageSeq: 7, Output: "text", SubAgentReasoning: "reason"})
	}
	events := rt.events.History(core.EventFilter{RunID: "run", Types: []core.EventType{core.EventSubAgentOutput}})
	if len(events) != 4 {
		t.Fatalf("missing output events: %d", len(events))
	}
	for _, ev := range events {
		output := ev.Payload.(protocol.SubAgentOutput)
		if output.ID != "child" || output.AttemptID != "attempt" || output.AttemptSeq != 2 || output.MessageSeq != 7 || output.Reasoning != "reason" {
			t.Fatalf("output identity lost: %+v", output)
		}
	}
}

func TestSubagentToolEventsCarryAttemptIdentity(t *testing.T) {
	rt := newTestRuntime(&testBot{})
	defer testutil.Cleanup(t, rt.Close)
	for _, action := range []protocol.StepAction{protocol.StepActionToolStart, protocol.StepActionToolPreview, protocol.StepActionExecuteTool, protocol.StepActionToolBlocked} {
		rt.publishStep("run", protocol.StepEvent{Action: action, CallID: "call", ToolName: "shell", SubAgentID: "child", SubAgentAttemptID: "attempt", SubAgentAttemptSeq: 2})
	}
	events := rt.events.History(core.EventFilter{RunID: "run", SubAgentID: "child"})
	if len(events) != 4 {
		t.Fatalf("missing tool events: %d", len(events))
	}
	for _, ev := range events {
		payload := ev.Payload.(core.ToolPayload)
		if payload.AttemptID != "attempt" || payload.AttemptSeq != 2 {
			t.Fatalf("tool event lost attempt identity: %+v", payload)
		}
	}
}

func TestCompactionStepHasDedicatedRunEvent(t *testing.T) {
	bot := &testBot{}
	bot.run = func(_ string, host api.RunHost) (string, error) {
		for _, status := range []protocol.CompactionStatus{protocol.CompactionStarted, protocol.CompactionDelta, protocol.CompactionCompleted} {
			host.Step(protocol.StepEvent{Action: protocol.StepActionCompaction, Compaction: &protocol.CompactionEvent{ID: "compact", Status: status, Summary: "summary"}})
		}
		return "answer", nil
	}
	rt := newTestRuntime(bot)
	// A live subscriber sees the full stream, deltas included.
	live, err := rt.events.Subscribe(context.Background(), core.EventFilter{Types: []core.EventType{core.EventCompaction}})
	if err != nil {
		t.Fatal(err)
	}
	id, err := rt.StartRun(context.Background(), core.Input{Text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, id)
	var streamed []core.Event
	for range 3 {
		select {
		case ev := <-live:
			streamed = append(streamed, ev)
		case <-time.After(time.Second):
			t.Fatalf("subscriber missing compaction events: %+v", streamed)
		}
	}
	// History keeps only the durable events: deltas are excluded so a long
	// compaction cannot evict run boundary events from the replay window.
	events := rt.events.History(core.EventFilter{RunID: id, Types: []core.EventType{core.EventCompaction}})
	if len(events) != 2 {
		t.Fatalf("history should hold started+completed only: %+v", events)
	}
	for _, e := range events {
		p, ok := e.Payload.(protocol.CompactionEvent)
		if !ok {
			t.Fatalf("untyped payload: %+v", e)
		}
		if p.Status == protocol.CompactionDelta {
			t.Fatalf("delta must not persist to history: %+v", e)
		}
	}
	if text := rt.events.History(core.EventFilter{RunID: id, Types: []core.EventType{core.EventAssistantDelta}}); len(text) != 0 {
		t.Fatalf("summary leaked into response: %+v", text)
	}
}

func TestRunReceivesImageMetadataButInputEventStaysVisible(t *testing.T) {
	var received string
	bot := &testBot{run: func(input string, _ api.RunHost) (string, error) {
		received = input
		return "done", nil
	}}
	rt := newTestRuntime(bot)
	runID, err := rt.StartRun(context.Background(), core.Input{
		Source: core.SourceRef{Kind: "test"},
		Text:   "inspect [Image #1]",
		Images: []core.ImageAttachment{{Label: "[Image #1]", Path: "/tmp/paste.png"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, runID)
	if !strings.Contains(received, `"path":"/tmp/paste.png"`) {
		t.Fatalf("runner input is missing attachment metadata: %q", received)
	}
	events := rt.events.History(core.EventFilter{RunID: runID, Types: []core.EventType{core.EventInputAccepted}})
	if len(events) != 1 {
		t.Fatalf("input events = %d, want 1", len(events))
	}
	payload, ok := events[0].Payload.(core.MessagePayload)
	if !ok || payload.Content != "inspect [Image #1]" {
		t.Fatalf("input event = %#v", events[0].Payload)
	}
	if len(payload.Images) != 1 || payload.Images[0].Path != "/tmp/paste.png" {
		t.Fatalf("accepted attachments = %#v", payload.Images)
	}
}

func TestManagerCommandFinishesWithoutRunningAgent(t *testing.T) {
	bot := &testBot{}
	bot.command = func(string, api.RunHost) api.CommandResult {
		return api.CommandResult{Action: api.CommandHandled, Output: "handled"}
	}
	bot.run = func(string, api.RunHost) (string, error) {
		t.Fatal("agent should not run for handled command without skill continuation")
		return "", nil
	}
	rt := newTestRuntime(bot)

	runID, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "/help"})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	waitForRun(t, rt, runID)
	run, ok := rt.LookupRun(runID)
	if !ok {
		t.Fatal("run snapshot missing")
	}
	if run.Status != core.RunDone || run.Output != "handled" {
		t.Fatalf("run = %#v, want recoverable command output", run)
	}
	var sawCommandResponse bool
	for _, ev := range rt.events.History(core.EventFilter{RunID: runID, Types: []core.EventType{core.EventSystemMessage}}) {
		p, ok := ev.Payload.(core.MessagePayload)
		if ok && p.Content == "handled" {
			sawCommandResponse = true
		}
	}
	if !sawCommandResponse {
		t.Fatal("command response event not found")
	}
	if got := rt.events.History(core.EventFilter{RunID: runID, Types: []core.EventType{core.EventInputAccepted}}); len(got) != 0 {
		t.Fatalf("handled command was projected as user input: %+v", got)
	}
}

func TestBotSessionSwitchPublishesCompletePayload(t *testing.T) {
	runner := &sessionCommandRunner{current: "old-session"}
	runner.command = func(string, api.RunHost) api.CommandResult {
		runner.current = "new-session"
		return api.CommandResult{Action: api.CommandHandled}
	}
	rt := New(runner, sessionRunnerServices(runner))
	runID, err := rt.StartRun(context.Background(), core.Input{Text: "/sessions new-session"})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, runID)
	events := rt.events.History(core.EventFilter{RunID: runID, Types: []core.EventType{core.EventSessionChanged}})
	if len(events) != 1 {
		t.Fatalf("session events = %d, want 1", len(events))
	}
	payload, ok := events[0].Payload.(core.SessionPayload)
	if !ok || payload.ID != runner.current || payload.ChangedID != runner.current || payload.Reason != "resume" || !payload.CurrentChanged {
		t.Fatalf("session payload = %#v", events[0].Payload)
	}
}

func TestManagerCommandDoesNotPublishStaleTurnMetrics(t *testing.T) {
	bot := &testBot{}
	bot.command = func(string, api.RunHost) api.CommandResult {
		return api.CommandResult{Action: api.CommandHandled, Output: "handled"}
	}
	rt := New(bot, api.ServiceGroups{
		Commands: api.CommandsServices{
			ExecuteCommand: bot.ExecuteCommand,
			CommandMenu:    bot.CommandMenu,
		},
		Lifecycle: api.LifecycleServices{
			Metrics: func() protocol.Metrics {
				return protocol.Metrics{TurnInput: 1000, TurnOutput: 20}
			},
		},
	})

	runID, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "/help"})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, runID)
	got := rt.events.History(core.EventFilter{RunID: runID, Types: []core.EventType{core.EventMetricsUpdated}})
	if len(got) != 0 {
		t.Fatalf("command-only run published stale turn metrics: %+v", got)
	}
}

func TestManagerCommandCanContinueToAgent(t *testing.T) {
	bot := &testBot{}
	bot.command = func(string, api.RunHost) api.CommandResult {
		return api.CommandResult{Action: api.CommandContinue, Output: "context selected"}
	}
	bot.run = func(string, api.RunHost) (string, error) {
		return "agent ran", nil
	}
	rt := newTestRuntime(bot)

	runID, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "/skill review"})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	waitForRun(t, rt, runID)
	run, ok := rt.LookupRun(runID)
	if !ok {
		t.Fatal("run snapshot missing")
	}
	if run.Output != "agent ran" {
		t.Fatalf("run output = %q, want agent ran", run.Output)
	}
	accepted := rt.events.History(core.EventFilter{RunID: runID, Types: []core.EventType{core.EventInputAccepted}})
	if len(accepted) != 1 {
		t.Fatalf("continuing command input events = %d, want 1", len(accepted))
	}
}

func TestManagerCommandCompletesInOneLifecycle(t *testing.T) {
	bot := &testBot{}
	bot.command = func(string, api.RunHost) api.CommandResult {
		return api.CommandResult{Action: api.CommandHandled, Output: "installed"}
	}
	rt := newTestRuntime(bot)

	runID, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "/plugin install demo"})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	waitForRun(t, rt, runID)
	if run, _ := rt.LookupRun(runID); run.Status != core.RunDone {
		t.Fatalf("async command run = %#v, want done", run)
	}
	doneEvents := rt.events.History(core.EventFilter{RunID: runID, Types: []core.EventType{core.EventRunDone}})
	if len(doneEvents) != 1 {
		t.Fatalf("run_done events = %d, want 1", len(doneEvents))
	}
}

func TestManagerDoesNotDuplicateStreamedFinalText(t *testing.T) {
	bot := &testBot{}
	bot.run = func(_ string, host api.RunHost) (string, error) {
		host.Text("hello")
		host.Text(" world")
		return "hello world", nil
	}
	rt := newTestRuntime(bot)

	runID, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "feishu"}, Text: "hi"})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	waitForRun(t, rt, runID)

	var streamed strings.Builder
	for _, ev := range rt.events.History(core.EventFilter{RunID: runID, Types: []core.EventType{core.EventAssistantDelta}}) {
		p, ok := ev.Payload.(core.DeltaPayload)
		if ok {
			streamed.WriteString(p.Delta)
		}
	}
	if got := streamed.String(); got != "hello world" {
		t.Fatalf("streamed assistant text = %q, want one copy of final text", got)
	}
}

func TestManagerIgnoresUnknownStepEvent(t *testing.T) {
	bot := &testBot{}
	bot.run = func(_ string, host api.RunHost) (string, error) {
		host.Step(protocol.StepEvent{Action: protocol.StepAction("unknown"), ToolName: "mystery", Output: "ignored"})
		host.Step(protocol.StepEvent{Action: protocol.StepActionExecuteTool, ToolName: "read", CallID: "call-read", ToolArgs: "path=a.go", Output: "ok"})
		return "done", nil
	}
	rt := newTestRuntime(bot)

	runID, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "run"})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	waitForRun(t, rt, runID)
	run, ok := rt.LookupRun(runID)
	if !ok {
		t.Fatal("run snapshot missing")
	}
	if len(run.Tools) != 1 {
		t.Fatalf("tools = %+v, want only known step action recorded", run.Tools)
	}
	if run.Tools[0].Name != "read" || run.Tools[0].Status != core.ToolDone {
		t.Fatalf("tool = %+v, want completed read tool", run.Tools[0])
	}
}

func TestManagerPublishesStructuredSubAgentEvents(t *testing.T) {
	bot := &testBot{}
	bot.run = func(_ string, host api.RunHost) (string, error) {
		host.Step(protocol.StepEvent{
			Action: protocol.StepActionSubAgentStart, SubAgentID: "sub_1",
			SubAgentProfile: "explore", SubAgentSkills: []string{"check"}, SubAgentColor: 3,
		})
		host.Step(protocol.StepEvent{
			Action: protocol.StepActionToolStart, ToolName: "web_search", CallID: "call-web_search",
			SubAgentID: "sub_1", SubAgentColor: 3,
		})
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentID: "sub_1"})
		return "done", nil
	}
	rt := newTestRuntime(bot)

	runID, err := rt.StartRun(context.Background(), core.Input{
		Source: core.SourceRef{Kind: "test"}, Text: "research",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, runID)
	events := rt.events.History(core.EventFilter{RunID: runID})

	var sub core.SubAgentPayload
	var tool core.ToolPayload
	for _, event := range events {
		switch event.Type {
		case core.EventSubAgentStarted:
			sub, _ = event.Payload.(core.SubAgentPayload)
		case core.EventToolStarted:
			tool, _ = event.Payload.(core.ToolPayload)
		}
	}
	if sub.ID != "sub_1" || sub.Profile != "explore" ||
		!reflect.DeepEqual(sub.Skills, []string{"check"}) || sub.Color != 3 {
		t.Fatalf("subagent payload = %#v", sub)
	}
	if tool.SubAgentID != "sub_1" || tool.SubAgentColor != 3 {
		t.Fatalf("tool payload = %#v", tool)
	}
}

func TestManagerNormalizesToolOutput(t *testing.T) {
	bot := &testBot{}
	bot.run = func(_ string, host api.RunHost) (string, error) {
		host.Step(protocol.StepEvent{
			Action: protocol.StepActionExecuteTool, ToolName: "shell", CallID: "call-shell",
			Output: "vite\n\rtransforming...",
		})
		return "done", nil
	}
	rt := newTestRuntime(bot)

	runID, err := rt.StartRun(context.Background(), core.Input{
		Source: core.SourceRef{Kind: "test"}, Text: "build",
	})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, runID)
	for _, event := range rt.events.History(core.EventFilter{RunID: runID}) {
		if event.Type != core.EventToolCompleted {
			continue
		}
		payload, ok := event.Payload.(core.ToolPayload)
		if !ok || payload.Output != "vite\ntransforming..." {
			t.Fatalf("tool payload = %#v, want normalized output", event.Payload)
		}
		return
	}
	t.Fatal("tool completed event not found")
}

func TestManagerCarriesTrustedToolDecisionMetadata(t *testing.T) {
	bot := &testBot{}
	bot.run = func(_ string, host api.RunHost) (string, error) {
		host.Step(protocol.StepEvent{
			Action: protocol.StepActionToolPreview, ToolName: "shell", CallID: "call-1",
			Output: "make test", Decision: protocol.ToolDecisionJevSafe,
		})
		return "done", nil
	}
	rt := newTestRuntime(bot)
	runID, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "build"})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, runID)
	for _, event := range rt.events.History(core.EventFilter{RunID: runID}) {
		if event.Type != core.EventToolPreview {
			continue
		}
		payload, ok := event.Payload.(core.ToolPayload)
		if !ok || payload.Preview != "make test" || payload.Decision != protocol.ToolDecisionJevSafe {
			t.Fatalf("tool preview payload = %#v", event.Payload)
		}
		return
	}
	t.Fatal("tool preview event not found")
}

type commandConnector struct{ statusPublishingConnector }

func (c commandConnector) HandleCommand(_ context.Context, args []string) (string, error) {
	if len(args) == 0 {
		return "", fmt.Errorf("connector unavailable")
	}
	return "hello " + strings.Join(args, " "), nil
}

func registerDemo(rt *Runtime) {
	rt.RegisterConnector("demo", func(host core.ConnectorRuntime) connectors.Connector {
		return commandConnector{statusPublishingConnector{rt: host}}
	})
}

func TestManagerConnectorCommand(t *testing.T) {
	rt := New(&testBot{}, api.ServiceGroups{})
	defer testutil.Cleanup(t, rt.Close)
	registerDemo(rt)
	for _, text := range []string{"/im connect demo world", " /CONNECT   demo  world "} {
		if !rt.IsSlashCommand(text) {
			t.Fatalf("not recognized: %q", text)
		}
		id, err := rt.StartRun(t.Context(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: text})
		if err != nil {
			t.Fatal(err)
		}
		if err := rt.WaitRun(t.Context(), id); err != nil {
			t.Fatal(err)
		}
		run, ok := rt.LookupRun(id)
		if !ok || run.Status != core.RunDone || run.Input != "" {
			t.Fatalf("command run = %+v", run)
		}
		events := rt.EventHistory(core.EventFilter{RunID: id, Types: []core.EventType{core.EventSystemMessage}})
		if len(events) != 1 || events[0].Payload.(core.MessagePayload).Content != "hello world" {
			t.Fatalf("messages=%+v", events)
		}
	}
}

func TestManagerCommandCatalogDerivesRootMenu(t *testing.T) {
	rt := newTestRuntime(&testBot{
		commands: []string{"/help", "$review", "model"},
	})

	got := rt.CommandCatalog()
	for _, want := range []string{"/help", "/model", "$review"} {
		if !hasString(got, want) {
			t.Fatalf("CommandCatalog() missing %q in %v", want, got)
		}
	}
}

func TestManagerRootMenuDoesNotAutoSubmitRuntimeCommands(t *testing.T) {
	rt := newTestRuntime(&testBot{})
	menu, ok := rt.CommandMenu(context.Background(), "/")
	if !ok {
		t.Fatal("root menu unavailable")
	}
	for _, item := range menu.Items {
		if item.Submit {
			t.Fatalf("runtime root item %q auto-submits", item.Value)
		}
	}
}

func TestManagerExposesStructuredCommandMenu(t *testing.T) {
	rt := newTestRuntime(&testBot{menu: func(input string) (api.CommandMenu, bool) {
		if input != "/model" {
			return api.CommandMenu{}, false
		}
		return api.CommandMenu{Title: "Models", Items: []api.CommandMenuItem{{Value: "/model fast", Submit: true}}}, true
	}})

	menu, ok := rt.CommandMenu(context.Background(), "/model")
	if !ok || menu.Title != "Models" || len(menu.Items) != 1 || !menu.Items[0].Submit {
		t.Fatalf("command menu = %+v, %v", menu, ok)
	}
}

type connectorMenuStub struct {
	statusPublishingConnector
	calls int
}

func (c *connectorMenuStub) CommandMenu(_ context.Context, args []string) (api.CommandMenu, bool) {
	c.calls++
	if len(args) == 0 {
		return api.CommandMenu{Title: "Demo actions", Items: []api.CommandMenuItem{{Value: "/connect demo use", Label: "use"}}}, true
	}
	if len(args) == 1 && args[0] == "use" {
		return api.CommandMenu{Title: "Demo profiles", Items: []api.CommandMenuItem{{Value: "/connect demo use personal", Label: "personal", Submit: true}}}, true
	}
	return api.CommandMenu{}, false
}

func TestManagerDelegatesNestedConnectorMenusButNotDirectArguments(t *testing.T) {
	rt := newTestRuntime(&testBot{})
	conn := &connectorMenuStub{}
	rt.RegisterConnector("demo", func(runtime core.ConnectorRuntime) connectors.Connector {
		conn.statusPublishingConnector = statusPublishingConnector{rt: runtime}
		return conn
	})
	menu, ok := rt.CommandMenu(context.Background(), "/im connect demo")
	if !ok || len(menu.Items) != 1 || menu.Items[0].Value != "/im connect demo use" || menu.Items[0].Submit {
		t.Fatalf("actions menu = %+v, ok=%v", menu, ok)
	}
	menu, ok = rt.CommandMenu(context.Background(), "/im connect demo use")
	if !ok || len(menu.Items) != 1 || menu.Items[0].Value != "/im connect demo use personal" || !menu.Items[0].Submit {
		t.Fatalf("profiles menu = %+v, ok=%v", menu, ok)
	}
	if menu, ok := rt.CommandMenu(context.Background(), "/im connect demo token super-secret"); ok {
		t.Fatalf("direct credentials returned a menu: %+v", menu)
	}
	if conn.calls != 2 {
		t.Fatalf("menu provider calls = %d, want 2", conn.calls)
	}
}

func TestManagerBuildsConnectorMenusFromRuntimeState(t *testing.T) {
	rt := newTestRuntime(&testBot{})
	rt.RegisterConnector("demo", func(runtime core.ConnectorRuntime) connectors.Connector {
		return statusPublishingConnector{rt: runtime}
	})

	root, ok := rt.CommandMenu(t.Context(), "/")
	if !ok {
		t.Fatal("missing command directory")
	}
	found := false
	for _, row := range root.Items {
		switch row.Value {
		case "/connect", "/disconnect":
			t.Fatalf("duplicate IM entry %s", row.Value)
		case "/im":
			found = true
		}
	}
	if !found {
		t.Fatal("missing /im")
	}
	im, ok := rt.CommandMenu(t.Context(), "/im")
	if !ok || len(im.Items) != 2 || im.Items[0].Value != "/im connect" || im.Items[1].Value != "/im disconnect" {
		t.Fatalf("IM actions = %+v", im)
	}

	menu, ok := rt.CommandMenu(context.Background(), "/im connect")
	if !ok || menu.Title != "Choose connector" || len(menu.Items) != 1 || menu.Items[0].Value != "/im connect demo" || menu.Items[0].Submit {
		t.Fatalf("connect menu = %+v, %v", menu, ok)
	}
	menu, ok = rt.CommandMenu(context.Background(), "/im disconnect")
	if !ok || len(menu.Items) != 0 || menu.Empty != "No active connectors" {
		t.Fatalf("disconnect menu = %+v, %v", menu, ok)
	}
}

func TestManagerCommandMenuHonorsCancellationBeforeRuntimeFallback(t *testing.T) {
	bot := &testBot{}
	rt := newTestRuntime(bot)
	defer testutil.Cleanup(t, rt.Close)
	registerDemo(rt)
	for _, input := range []string{"/", "/connect", "/im connect demo"} {
		ctx, cancel := context.WithCancel(t.Context())
		bot.menu = func(string) (api.CommandMenu, bool) { cancel(); return api.CommandMenu{}, false }
		if _, ok := rt.CommandMenu(ctx, input); ok {
			t.Errorf("%q: cancellation in host callback fell through to runtime choices", input)
		}
		cancel()
		if _, ok := rt.CommandMenu(ctx, input); ok {
			t.Errorf("%q: already cancelled menu returned choices", input)
		}
	}
}

func TestManagerRuntimeCommandsRequireSlash(t *testing.T) {
	agentInput := make(chan string, 1)
	bot := &testBot{
		run: func(input string, _ api.RunHost) (string, error) {
			agentInput <- input
			return "agent ran", nil
		},
	}
	rt := newTestRuntime(bot)
	defer testutil.Cleanup(t, rt.Close)
	registerDemo(rt)

	runID, err := rt.StartRun(context.Background(), core.Input{
		Source: core.SourceRef{Kind: "test"},
		Text:   "im connect demo world",
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	waitForRun(t, rt, runID)

	select {
	case got := <-agentInput:
		if got != "im connect demo world" {
			t.Fatalf("agent input = %q, want im connect demo world", got)
		}
	default:
		t.Fatal("bare runtime command text should run the agent")
	}
}

type cancellationRecorder struct {
	coordination.Tasks
	calls []string
}

func (r *cancellationRecorder) CancelBackgroundTask(_ context.Context, session, id string) error {
	r.calls = append(r.calls, session+"/"+id)
	return nil
}

func TestRunHostRejectsBackgroundCancellationAfterSessionSwitch(t *testing.T) {
	tasks := &cancellationRecorder{}
	rt := &Runtime{background: tasks}
	session := "first"
	rt.services.Sessions.CurrentSessionID = func() string { return session }
	lease := runcontrol.NewLease()
	host := rt.newRunHost("run", lease, nil)
	if err := host.CancelBackground(t.Context(), "child"); err != nil {
		t.Fatal(err)
	}
	lease.Deactivate()
	session = "second"
	if err := host.CancelBackground(t.Context(), "child"); err == nil || !reflect.DeepEqual(tasks.calls, []string{"first/child"}) {
		t.Fatalf("inactive host cancellation: calls=%v err=%v", tasks.calls, err)
	}
}

func TestRunHostRejectsEventsAfterRunFinishes(t *testing.T) {
	var retained api.RunHost
	bot := &testBot{run: func(_ string, host api.RunHost) (string, error) {
		retained = host
		host.Text("before")
		return "done", nil
	}}
	rt := newTestRuntime(bot)
	runID, err := rt.StartRun(context.Background(), core.Input{Source: core.SourceRef{Kind: "test"}, Text: "run"})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, runID)

	retained.Text("after")
	retained.Step(protocol.StepEvent{Action: protocol.StepActionToolStart, CallID: "late", ToolName: "read"})
	if reply := retained.Confirm(protocol.ConfirmRequest{Approval: (&protocol.ApprovalContext{Scope: protocol.ApprovalScopeProject}).WithDecisionOptions("late"), ToolName: "late"}); reply.Allowed {
		t.Fatalf("stale host confirmation = %+v", reply)
	}

	deltas := rt.events.History(core.EventFilter{RunID: runID, Types: []core.EventType{core.EventAssistantDelta}})
	if len(deltas) != 1 {
		t.Fatalf("assistant deltas = %d, want only the in-run event", len(deltas))
	}
	tools := rt.events.History(core.EventFilter{RunID: runID, Types: []core.EventType{core.EventToolStarted}})
	if len(tools) != 0 {
		t.Fatalf("stale host published tool events: %#v", tools)
	}
}

func TestManagerRecoversFromRunPanic(t *testing.T) {
	bot := &testBot{
		run: func(string, api.RunHost) (string, error) {
			panic("intentional runner panic")
		},
	}
	rt := newTestRuntime(bot)

	_, err := rt.StartRun(context.Background(), core.Input{
		Source: core.SourceRef{Kind: "test"},
		Text:   "trigger panic",
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}

	var failedRun core.RunSnapshot
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if run, ok := rt.LookupRun(rt.currentRunID()); ok && run.Status == core.RunFailed {
			failedRun = run
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if failedRun.Status != core.RunFailed {
		t.Fatalf("expected run to fail after panic, got status %q", failedRun.Status)
	}
	if !strings.Contains(failedRun.Error, "panicked") {
		t.Fatalf("expected error to mention panic, got %q", failedRun.Error)
	}
}

func TestToolCompletionEvidenceIsDetachedAndNotInventedForOtherSteps(t *testing.T) {
	rt := newTestRuntime(&testBot{})
	defer testutil.Cleanup(t, rt.Close)
	evidence := protocol.ToolEvidence{Schema: 1, Executions: []protocol.ExecutionReceipt{{ID: "physical", Tool: "shell", Status: "cancelled", Execution: protocol.ExecutionIdentity{RunID: "run", TaskID: "child", AttemptID: "attempt"}}}}
	for _, action := range []protocol.StepAction{protocol.StepActionToolStart, protocol.StepActionToolPreview, protocol.StepActionToolBlocked, protocol.StepActionExecuteTool} {
		rt.publishStep("run", protocol.StepEvent{Action: action, CallID: "same-call", ToolName: "shell", SubAgentID: "child", SubAgentAttemptID: "attempt", Evidence: evidence})
	}
	evidence.Executions[0].ID = "caller-mutated"
	events := rt.events.History(core.EventFilter{RunID: "run", SubAgentID: "child"})
	if len(events) != 4 {
		t.Fatalf("events=%d", len(events))
	}
	for _, event := range events {
		payload := event.Payload.(core.ToolPayload)
		if event.Type != core.EventToolCompleted {
			if payload.Evidence.Schema != 0 {
				t.Fatal("nonexecution step claimed evidence")
			}
			continue
		}
		if payload.Evidence.Executions[0].ID != "physical" || payload.Evidence.Executions[0].Execution.AttemptID != payload.AttemptID {
			t.Fatalf("receipt detached/identity: %+v", payload)
		}
	}
}

func TestRuntimeCommandFailureProducesFailedRun(t *testing.T) {
	rt := newTestRuntime(&testBot{})
	defer testutil.Cleanup(t, rt.Close)
	registerDemo(rt)
	id, err := rt.StartRun(t.Context(), core.Input{Text: "/im connect demo"})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, id)
	run, _ := rt.LookupRun(id)
	if run.Status != core.RunFailed {
		t.Fatalf("command failure status = %s", run.Status)
	}
	events := rt.events.History(core.EventFilter{RunID: id, Types: []core.EventType{core.EventRunFailed}})
	if len(events) != 1 || events[0].Payload.(core.RunResult).Error != "connector unavailable" {
		t.Fatalf("failure events = %+v", events)
	}
}

func TestTerminalRunSettlesOpenTools(t *testing.T) {
	for _, terminal := range []core.RunStatus{core.RunCancelled, core.RunFailed, core.RunDone} {
		t.Run(string(terminal), func(t *testing.T) {
			ready := make(chan struct{})
			rt := New(api.RunnerFunc(func(ctx context.Context, _ string, host api.RunHost) (string, error) {
				host.Step(protocol.StepEvent{Action: protocol.StepActionToolStart, CallID: "closed", ToolName: "read"})
				host.Step(protocol.StepEvent{Action: protocol.StepActionExecuteTool, CallID: "closed", ToolName: "read", Output: "finished"})
				host.Step(protocol.StepEvent{Action: protocol.StepActionToolStart, CallID: "open", ToolName: "read", Output: "preview"})
				close(ready)
				switch terminal {
				case core.RunCancelled:
					<-ctx.Done()
					return "", ctx.Err()
				case core.RunFailed:
					return "", fmt.Errorf("runner stopped")
				default:
					return "done", nil
				}
			}), api.ServiceGroups{})
			defer testutil.Cleanup(t, rt.Close)
			archive := t.TempDir()
			if err := rt.EnableEventRecording(archive); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			id, err := rt.StartRun(ctx, core.Input{Text: "run"})
			if err != nil {
				t.Fatal(err)
			}
			if terminal == core.RunCancelled {
				select {
				case <-ready:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				if err := rt.CancelRun(ctx, id); err != nil {
					t.Fatal(err)
				}
			}
			if err := rt.WaitRun(ctx, id); err != nil {
				t.Fatal(err)
			}
			run, ok := rt.LookupRun(id)
			if !ok || run.Status != terminal || run.FinishedAt == nil || len(run.Tools) != 2 {
				t.Fatalf("terminal snapshot = %+v", run)
			}
			closed, open := run.Tools[0], run.Tools[1]
			if closed.Status != core.ToolDone || closed.Output != "finished" || closed.FinishedAt == nil {
				t.Fatalf("completed tool = %+v", closed)
			}
			if open.Status != core.ToolInterrupted || open.FinishedAt == nil || !open.FinishedAt.Equal(*run.FinishedAt) ||
				open.Preview != "preview" || open.Output != "" || open.IsError {
				t.Fatalf("unfinished tool after %s = %+v", terminal, open)
			}
			testutil.Cleanup(t, rt.Close)
			restarted := newTestRuntime(&testBot{})
			defer testutil.Cleanup(t, restarted.Close)
			if err := restarted.EnableEventRecording(archive); err != nil {
				t.Fatal(err)
			}
			replay, ok := restarted.LookupRun(id)
			if !ok || len(replay.Tools) != 2 || replay.Tools[1].Status != core.ToolInterrupted ||
				replay.Tools[1].FinishedAt == nil || !replay.Tools[1].FinishedAt.Equal(*open.FinishedAt) {
				t.Fatalf("replayed tools = %+v", replay.Tools)
			}
		})
	}
}

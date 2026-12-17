package foreground

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

func TestNewerPersistedAttemptWinsOverOldRuntimeTerminal(t *testing.T) {
	for _, status := range []string{"running", "interrupted"} {
		bot := &testBot{}
		services := testBotServices(bot)
		services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) {
			return []api.SubagentSummary{{ID: "saved", Status: status, RunCount: 2, LatestAttempt: &api.SubagentAttemptSummary{ID: "newer", Seq: 2, Status: status}, UpdatedAt: time.Now().Add(time.Second)}}, nil
		}
		rt := New(bot, services)
		bot.run = func(_ string, host api.RunHost) (string, error) {
			host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentID: "saved", SubAgentAttemptID: "saved-attempt", SubAgentAttemptSeq: 1})
			host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentID: "saved", SubAgentAttemptID: "saved-attempt", SubAgentAttemptSeq: 1, SubAgentStatus: "completed"})
			return "done", nil
		}
		id, err := rt.StartRun(context.Background(), core.Input{Text: "work"})
		if err != nil {
			t.Fatal(err)
		}
		waitForRun(t, rt, id)
		page, err := rt.Subagents(api.SubagentFilter{Limit: 10})
		testutil.Cleanup(t, rt.Close)
		if err != nil || len(page.Items) != 1 || page.Items[0].Status != status {
			t.Fatalf("new %s attempt masked by cached completion: %+v err=%v", status, page, err)
		}
	}
}

// A live row that never reached a terminal state must not pin the list to a
// stale running status once the persisted task reports its own terminal one.
func TestLiveUnsettledRowYieldsToNewerPersistedTerminal(t *testing.T) {
	for _, persisted := range []string{"completed", "interrupted"} {
		t.Run(persisted, func(t *testing.T) {
			bot := &testBot{}
			services := testBotServices(bot)
			now := time.Now()
			services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) {
				return []api.SubagentSummary{{ID: "saved", Status: persisted, LatestAttempt: &api.SubagentAttemptSummary{ID: "newer", Seq: 2, Status: persisted}, UpdatedAt: now.Add(time.Hour)}}, nil
			}
			rt := New(bot, services)
			defer testutil.Cleanup(t, rt.Close)
			bot.run = func(_ string, host api.RunHost) (string, error) {
				host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentID: "saved", SubAgentAttemptID: "saved-attempt", SubAgentAttemptSeq: 1})
				return "done", nil
			}
			id, err := rt.StartRun(context.Background(), core.Input{Text: "work"})
			if err != nil {
				t.Fatal(err)
			}
			waitForRun(t, rt, id)
			page, err := rt.Subagents(api.SubagentFilter{Limit: 10})
			if err != nil || len(page.Items) != 1 || page.Items[0].Status != persisted {
				t.Fatalf("stale running row masked persisted %s: %+v err=%v", persisted, page, err)
			}
		})
	}
}

func TestAttemptIdentityArbitratesInsteadOfTimestamps(t *testing.T) {
	bot := &testBot{}
	services := testBotServices(bot)
	services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) {
		return []api.SubagentSummary{{ID: "saved", Status: "running", RunCount: 2, UpdatedAt: time.Unix(1, 0), LatestAttempt: &api.SubagentAttemptSummary{ID: "new", Seq: 2, Status: "running"}}}, nil
	}
	rt := New(bot, services)
	defer testutil.Cleanup(t, rt.Close)
	bot.run = func(_ string, host api.RunHost) (string, error) {
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentID: "saved", SubAgentAttemptID: "old", SubAgentAttemptSeq: 1})
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentID: "saved", SubAgentAttemptID: "new", SubAgentAttemptSeq: 2})
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentID: "saved", SubAgentAttemptID: "old", SubAgentAttemptSeq: 1, SubAgentStatus: "failed"})
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentID: "saved", SubAgentAttemptID: "new", SubAgentAttemptSeq: 2, SubAgentStatus: "completed"})
		return "done", nil
	}
	id, err := rt.StartRun(context.Background(), core.Input{Text: "work"})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, id)
	page, err := rt.Subagents(api.SubagentFilter{Limit: 10})
	if err != nil || len(page.Items) != 1 || page.Items[0].Status != "completed" || page.Items[0].LatestAttempt.ID != "new" {
		t.Fatalf("late old attempt polluted new attempt: %+v err=%v", page, err)
	}
}

func TestSameAttemptCommittedTerminalCannotBeDowngraded(t *testing.T) {
	bot := &testBot{}
	services := testBotServices(bot)
	services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) {
		return []api.SubagentSummary{{ID: "saved", Status: "completed", Result: "saved result", RunCount: 1, LatestAttempt: &api.SubagentAttemptSummary{ID: "attempt", Seq: 1, Status: "completed", Result: "saved result"}}}, nil
	}
	rt := New(bot, services)
	defer testutil.Cleanup(t, rt.Close)
	bot.run = func(_ string, host api.RunHost) (string, error) {
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentID: "saved", SubAgentAttemptID: "attempt", SubAgentAttemptSeq: 1})
		return "done", nil
	}
	id, err := rt.StartRun(context.Background(), core.Input{Text: "work"})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, id)
	page, err := rt.Subagents(api.SubagentFilter{Limit: 10})
	if err != nil || page.Items[0].Status != "completed" || page.Items[0].LatestAttempt.Status != "completed" {
		t.Fatalf("stale live start downgraded committed result: %+v err=%v", page, err)
	}
}

func TestResumedTaskLatestLifecycleWinsAcrossParentRuns(t *testing.T) {
	bot := &testBot{}
	services := testBotServices(bot)
	services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) {
		return []api.SubagentSummary{{ID: "saved", SessionID: "parent", Status: "completed"}}, nil
	}
	rt := New(bot, services)
	defer testutil.Cleanup(t, rt.Close)
	for i, status := range []string{"failed", "completed"} {
		bot.run = func(_ string, host api.RunHost) (string, error) {
			host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentID: "saved", SubAgentAttemptID: fmt.Sprint(i), SubAgentAttemptSeq: i + 1})
			host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentID: "saved", SubAgentAttemptID: fmt.Sprint(i), SubAgentAttemptSeq: i + 1, SubAgentStatus: status})
			return "done", nil
		}
		id, err := rt.StartRun(context.Background(), core.Input{Text: "continue"})
		if err != nil {
			t.Fatal(err)
		}
		waitForRun(t, rt, id)
	}
	page, err := rt.Subagents(api.SubagentFilter{Limit: 10})
	if err != nil || len(page.Items) != 1 || page.Items[0].Status != "completed" {
		t.Fatalf("old attempt masked resume: %+v err=%v", page, err)
	}
}

func TestNewerSavedCompletionWinsOverCachedFailure(t *testing.T) {
	bot := &testBot{}
	services := testBotServices(bot)
	services.Sessions.Subagents = func(string) ([]api.SubagentSummary, error) {
		return []api.SubagentSummary{{ID: "saved", Status: "completed", LatestAttempt: &api.SubagentAttemptSummary{ID: "newer", Seq: 2, Status: "completed"}, UpdatedAt: time.Now().Add(time.Hour)}}, nil
	}
	rt := New(bot, services)
	defer testutil.Cleanup(t, rt.Close)
	bot.run = func(_ string, host api.RunHost) (string, error) {
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentID: "saved", SubAgentAttemptID: "saved-attempt", SubAgentAttemptSeq: 1})
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentID: "saved", SubAgentAttemptID: "saved-attempt", SubAgentAttemptSeq: 1, SubAgentStatus: "failed"})
		return "done", nil
	}
	id, err := rt.StartRun(context.Background(), core.Input{Text: "work"})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, id)
	page, err := rt.Subagents(api.SubagentFilter{Limit: 10})
	if err != nil || len(page.Items) != 1 || page.Items[0].Status != "completed" {
		t.Fatalf("newer saved completion masked: %+v err=%v", page, err)
	}
}

func TestSubagentListMergesLifecycleWithoutCrossingSessions(t *testing.T) {
	bot := &testBot{}
	services := testBotServices(bot)
	services.Sessions = api.SessionsServices{
		CurrentSessionID: func() string { return "parent" }, ListSessions: func() []api.SessionMeta { return nil }, SessionMessages: func() []api.DisplayMessage { return nil },
		Subagents: func(id string) ([]api.SubagentSummary, error) {
			return []api.SubagentSummary{{ID: "saved", SessionID: id, Status: "running", Profile: "explore"}}, nil
		},
	}
	rt := New(bot, services)
	defer testutil.Cleanup(t, rt.Close)
	bot.run = func(_ string, host api.RunHost) (string, error) {
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentID: "saved", SubAgentAttemptID: "saved-attempt", SubAgentAttemptSeq: 1, SubAgentProfile: "explore"})
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentUpdate, SubAgentID: "saved", SubAgentAttemptID: "saved-attempt", SubAgentAttemptSeq: 1, SubAgentPhase: "Running read", SubAgentStatus: "running"})
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentID: "saved", SubAgentAttemptID: "saved-attempt", SubAgentAttemptSeq: 1, SubAgentStatus: "completed"})
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentID: "live", SubAgentAttemptID: "live-attempt", SubAgentAttemptSeq: 1, SubAgentProfile: "coder", SubAgentPrompt: strings.Repeat("任务", 2000)})
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentID: "live", SubAgentAttemptID: "live-attempt", SubAgentAttemptSeq: 1, SubAgentStatus: "failed"})
		return "done", nil
	}
	id, err := rt.StartRun(context.Background(), core.Input{Text: "work"})
	if err != nil {
		t.Fatal(err)
	}
	waitForRun(t, rt, id)
	for _, ev := range rt.EventHistory(core.EventFilter{RunID: id, SubAgentID: "saved"}) {
		if ev.SessionID != "parent" {
			t.Fatalf("%s lost its task's parent session: %q", ev.Type, ev.SessionID)
		}
	}
	page, err := rt.Subagents(api.SubagentFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 {
		t.Fatalf("lost live or saved row: %+v", page)
	}
	for _, item := range page.Items {
		if item.ID == "saved" && item.Status != "completed" {
			t.Fatalf("stale disk status overrode completion: %+v", item)
		}
		if item.ID == "live" && (item.Status != "failed" || len(item.Prompt) > 1024) {
			t.Fatalf("invalid live summary: %+v", item)
		}
	}
	other, err := rt.Subagents(api.SubagentFilter{SessionID: "other", Limit: 100})
	if err != nil || other.Total != 1 {
		t.Fatalf("cross-session live leak: %+v %v", other, err)
	}
}

func TestSubagentListFiltersAndPaginatesHundredTasks(t *testing.T) {
	services := api.ServiceGroups{Sessions: api.SessionsServices{Subagents: func(parent string) ([]api.SubagentSummary, error) {
		items := make([]api.SubagentSummary, 100)
		for i := range items {
			items[i] = api.SubagentSummary{ID: fmt.Sprintf("agent-%03d", i), SessionID: parent, Profile: "explore", Prompt: "inspect module", Status: "completed", CreatedAt: time.Unix(int64(i), 0)}
		}
		items[99].Title = "Release audit"
		return items, nil
	}}}
	rt := New(&testBot{}, services)
	defer testutil.Cleanup(t, rt.Close)
	page, err := rt.Subagents(api.SubagentFilter{SessionID: "parent", Offset: 20, Limit: 10, Status: "completed"})
	if err != nil || page.Total != 100 || len(page.Items) != 10 || page.Items[0].ID != "agent-020" || page.NextOffset != 30 || !page.HasMore {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	page, err = rt.Subagents(api.SubagentFilter{SessionID: "parent", Query: "AGENT-099", Limit: 10})
	if err != nil || page.Total != 1 || page.Items[0].ID != "agent-099" {
		t.Fatalf("search=%+v err=%v", page, err)
	}
	page, err = rt.Subagents(api.SubagentFilter{SessionID: "parent", Query: "RELEASE AUDIT", Limit: 10})
	if err != nil || page.Total != 1 || page.Items[0].ID != "agent-099" {
		t.Fatalf("title search=%+v err=%v", page, err)
	}
}

func TestSubagentReadersValidateBeforeCallingService(t *testing.T) {
	called := false
	rt := New(&testBot{}, api.ServiceGroups{Sessions: api.SessionsServices{
		Subagents: func(string) ([]api.SubagentSummary, error) { called = true; return nil, nil },
		SubagentHistory: func(parent, id string, before, limit int) (api.SubagentHistoryPage, error) {
			called = true
			return api.SubagentHistoryPage{SessionID: parent, SubagentID: id}, nil
		},
	}})
	for _, filter := range []api.SubagentFilter{{Limit: 0}, {Offset: -1, Limit: 1}, {Limit: 1001}} {
		if _, err := rt.Subagents(filter); err == nil {
			t.Fatal("accepted invalid list arguments")
		}
	}
	for _, args := range [][2]int{{-1, 1}, {0, 0}, {0, 1001}} {
		if _, err := rt.SubagentHistory("parent", "child", args[0], args[1]); err == nil {
			t.Fatal("accepted invalid history arguments")
		}
	}
	if called {
		t.Fatal("invalid input reached services")
	}
	page, err := rt.SubagentHistory("parent", "child", 0, 100)
	if err != nil || page.SessionID != "parent" {
		t.Fatalf("history=%+v err=%v", page, err)
	}
	testutil.Cleanup(t, rt.Close)
	if _, err := rt.Subagents(api.SubagentFilter{Limit: 1}); err == nil {
		t.Fatal("closed runtime accepted observation")
	}
	if _, err := rt.SubagentHistory("parent", "child", 0, 1); err == nil {
		t.Fatal("closed runtime accepted history")
	}
}

func TestTaskReadsStopIfSessionSelectionClosesRuntime(t *testing.T) {
	for _, op := range []string{"subagents", "subagent_history", "subagent_attempts", "subagent_output"} {
		t.Run(op, func(t *testing.T) {
			var rt *Runtime
			called := false
			rt = New(&testBot{}, api.ServiceGroups{Sessions: api.SessionsServices{
				CurrentSessionID: func() string { testutil.Check(t, rt.Close()); return "closed" },
				Subagents:        func(string) ([]api.SubagentSummary, error) { called = true; return nil, nil },
				SubagentHistory: func(string, string, int, int) (api.SubagentHistoryPage, error) {
					called = true
					return api.SubagentHistoryPage{}, nil
				},
				SubagentAttempts: func(string, string, int, int) (api.SubagentAttemptPage, error) {
					called = true
					return api.SubagentAttemptPage{}, nil
				},
				SubagentToolOutput: func(string, string, int, int64) (api.SubagentOutputPage, error) {
					called = true
					return api.SubagentOutputPage{}, nil
				},
			}})
			var err error
			switch op {
			case "subagents":
				_, err = rt.Subagents(api.SubagentFilter{Limit: 1})
			case "subagent_history":
				_, err = rt.SubagentHistory("", "child", 0, 1)
			case "subagent_attempts":
				_, err = rt.SubagentAttempts("", "child", 0, 1)
			case "subagent_output":
				_, err = rt.SubagentToolOutput("", "child", 1, 0)
			}
			var problem *api.ProtocolError
			if called || !errors.As(err, &problem) || problem.Code != api.ErrorClosed || problem.Operation != op {
				t.Fatalf("read after close: called=%v err=%v", called, err)
			}
		})
	}
}

func TestSubagentObservationRequiresConfiguredServices(t *testing.T) {
	rt := New(&testBot{}, api.ServiceGroups{})
	defer testutil.Cleanup(t, rt.Close)
	if rt.SubagentObservationAvailable() {
		t.Fatal("optional methods advertised observation without services")
	}
	if _, err := rt.SubagentToolOutput("parent", "child", 1, 0); err == nil {
		t.Fatal("missing output service accepted request")
	}
}

func TestSubagentOutputValidatesAndStopsAfterClose(t *testing.T) {
	calls := 0
	rt := New(&testBot{}, api.ServiceGroups{Sessions: api.SessionsServices{
		SubagentToolOutput: func(parent, id string, sequence int, offset int64) (api.SubagentOutputPage, error) {
			calls++
			return api.SubagentOutputPage{Content: "stored output"}, nil
		},
	}})
	for _, args := range []struct {
		id       string
		sequence int
		offset   int64
	}{{"", 1, 0}, {"child", 0, 0}, {"child", 1, -1}} {
		if _, err := rt.SubagentToolOutput("parent", args.id, args.sequence, args.offset); err == nil {
			t.Fatal("invalid output cursor accepted")
		}
	}
	if calls != 0 {
		t.Fatal("invalid input reached output service")
	}
	page, err := rt.SubagentToolOutput("parent", "child", 1, 0)
	if err != nil || page.Content != "stored output" || calls != 1 {
		t.Fatalf("output=%+v calls=%d err=%v", page, calls, err)
	}
	testutil.Cleanup(t, rt.Close)
	if _, err := rt.SubagentToolOutput("parent", "child", 1, 0); err == nil || calls != 1 {
		t.Fatal("closed runtime invoked output service")
	}
}

func TestSubagentReferenceOrderPrioritizesUnsettledThenRecent(t *testing.T) {
	rt := New(&testBot{}, api.ServiceGroups{Sessions: api.SessionsServices{Subagents: func(parent string) ([]api.SubagentSummary, error) {
		items := make([]api.SubagentSummary, 1000)
		for i := range items {
			items[i] = api.SubagentSummary{ID: fmt.Sprintf("task-%04d", i), SessionID: parent, Status: "completed", CreatedAt: time.Unix(int64(i), 0), UpdatedAt: time.Unix(int64(i), 0)}
		}
		items[0].Status = "failed"
		items[0].UpdatedAt = time.Unix(2000, 0)
		items[1].Status = "running"
		return items, nil
	}}})
	defer testutil.Cleanup(t, rt.Close)
	page, err := rt.Subagents(api.SubagentFilter{SessionID: "parent", PrioritizeActive: true, Limit: 16})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1000 || len(page.Items) != 16 || page.Items[0].ID != "task-0001" || page.Items[1].ID != "task-0000" || page.Items[2].ID != "task-0999" || !page.HasMore {
		t.Fatalf("incorrect reference order: %+v", page)
	}
	original, err := rt.Subagents(api.SubagentFilter{SessionID: "parent", Limit: 16})
	if err != nil || original.Items[0].ID != "task-0000" {
		t.Fatal("default chronological pagination changed")
	}
}

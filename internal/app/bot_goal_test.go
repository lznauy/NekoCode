package app

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"nekocode/agent"
	"nekocode/agent/contextmgr"
	"nekocode/agent/mode"
	"nekocode/internal/command"
	"nekocode/internal/config"
	"nekocode/internal/i18n"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/session"
	toolcore "nekocode/tools/core"
	"nekocode/tools/shell"
	"nekocode/tools/workspace"
)

func TestGoalCommandPersistsAndPreservesObjective(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := &Bot{sessions: sessionState{ctxMgr: contextmgr.New(contextmgr.Config{}), store: session.New(t.TempDir())}}
	b.cmd = command.New(command.Deps{CtxMgr: b.sessions.ctxMgr})
	b.registerSessionCommands(b.cmd.Parser)
	cmd := func(input string) protocol.CommandResult {
		t.Helper()
		out, err := b.ExecuteCommand(t.Context(), input, nil)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	const objective = "让  搜索\n快一点"
	if r := cmd("/goal " + objective); r.Action != protocol.CommandContinue {
		t.Fatal(r)
	}
	if text, status := b.ExecuteLocalCommand(t.Context(), "/GOAL"); status != protocol.LocalCommandExecuted || !strings.Contains(text, objective) {
		t.Fatalf("local goal query: status=%v output=%q", status, text)
	}
	if _, status := b.ExecuteLocalCommand(t.Context(), "/goal pause"); status != protocol.LocalCommandRequiresIdle {
		t.Fatalf("local goal mutation: status=%v", status)
	}
	menu, ok := b.CommandMenu(i18n.WithLanguage(t.Context(), i18n.English), "/goal")
	if !ok || menu.Title != "Session goal · active" || menu.Items[0].Description != objective {
		t.Fatalf("English goal menu = %+v", menu)
	}
	id := b.sessions.store.CurrentID()
	saved, err := b.sessions.store.Load(id)
	if err != nil || saved.Goal == nil || saved.Goal.Objective != objective {
		t.Fatalf("fresh session: %v, %v", saved, err)
	}
	cmd("/goal refine 首先改善首次搜索")
	cmd("/GOAL  PAUSE")
	if g := b.sessions.store.CurrentGoal(); g.Criteria == "" || g.Status != "paused" || g.Objective != objective {
		t.Fatal(g)
	}
	cmd("/goal RESUME")
	if got := b.sessions.store.CurrentGoal(); got.Objective != objective || got.Status != "active" {
		t.Fatalf("resume replaced goal: %+v", got)
	}
	cmd("/goal accept")
	if b.sessions.store.CurrentGoal().Status != "active" {
		t.Fatal("accepted before review")
	}
	g := b.sessions.store.CurrentGoal()
	a := &goalAudit{goal: g}
	a.review(agent.ParseGoalDecision("建议用 1 秒作为目标。\nGOAL DONE"))
	a.finish(&agent.RunResult{StopReason: "completed", FinalOutput: "proposed threshold"}, nil, nil)
	if g.Status != "review" {
		t.Fatal(g)
	}
	if err := b.saveGoal(g); err != nil {
		t.Fatal(err)
	}
	cmd("/goal accept")
	if b.sessions.store.CurrentGoal().Status != "completed" {
		t.Fatal("acceptance not persisted")
	}
	menu, ok = b.CommandMenu(t.Context(), "/goal")
	if !ok {
		t.Fatal("no actions for a completed goal")
	}
	for _, item := range menu.Items {
		switch item.Value {
		case "/goal accept", "/goal confirm", "/goal pause", "/goal resume":
			t.Errorf("menu offers unavailable action %q", item.Value)
		case "/goal refine", "/goal check", "/goal set":
			if item.Submit {
				t.Errorf("menu submits %q without its argument", item.Value)
			}
		}
	}
	for _, input := range []string{"pause", "resume", "clear extra", "check --test TestA ./a ./b"} {
		if r := cmd("/goal " + input); r.Action == protocol.CommandContinue || b.sessions.store.CurrentGoal().Status != "completed" {
			t.Fatalf("invalid action %q changed the goal", input)
		}
	}
	cmd("/goal clear")
	if b.sessions.store.CurrentGoal() != nil {
		t.Fatal("goal survived clear")
	}
}

func TestGoalVerificationRequiresCurrentMatchingReceipt(t *testing.T) {
	const check = "go test ./..."
	const run = "run-1"
	const call = "call-1"
	input := toolcore.JSONArgs(map[string]any{"command": check})
	receipt := protocol.ExecutionReceipt{ID: "receipt", CallID: call, Tool: "shell", Execution: protocol.ExecutionIdentity{RunID: run}, ArgumentsHash: toolcore.EvidenceHash(input), Status: "success", Process: protocol.ProcessObservation{State: "exited", ExitCodeKnown: true}}
	for _, tc := range []struct {
		name               string
		change             func(*protocol.ExecutionReceipt)
		progress, complete bool
	}{
		{"success", func(*protocol.ExecutionReceipt) {}, true, true},
		{"unreadable report", func(r *protocol.ExecutionReceipt) { r.Process.TestReportState = "unreadable" }, true, false},
		{"unknown exit", func(r *protocol.ExecutionReceipt) { r.Process.ExitCodeKnown = false }, true, false},
		{"failed", func(r *protocol.ExecutionReceipt) { r.Process.ExitCode = 1 }, true, false},
		{"another run", func(r *protocol.ExecutionReceipt) { r.Execution.RunID = "old" }, false, false},
		{"child attempt", func(r *protocol.ExecutionReceipt) { r.Execution.AttemptID = "child" }, false, false},
		{"another tool", func(r *protocol.ExecutionReceipt) { r.Tool = "read" }, false, false},
		{"another call", func(r *protocol.ExecutionReceipt) { r.CallID = "other" }, false, false},
		{"changed arguments", func(r *protocol.ExecutionReceipt) { r.ArgumentsHash = "other" }, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := receipt
			tc.change(&r)
			a := goalAudit{goal: &session.Goal{Check: check}, runID: run}
			got := a.observe(protocol.StepEvent{Action: protocol.StepActionExecuteTool, ToolName: "shell", CallID: call, ToolInput: input, Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{r}}})
			if got != tc.progress || a.progress != got || (len(a.goal.RecentObservations) > 0) != got {
				t.Errorf("progress=%t, audit=%t, observations=%v", got, a.progress, a.goal.RecentObservations)
			}
			next := a
			next.goal, next.external = &session.Goal{Check: check, Attempts: 1}, true
			next.review(agent.ParseGoalDecision("Continue.\nGOAL NEXT"))
			if (next.disposition == goalPending) != tc.progress {
				t.Errorf("mismatched continuation for progress=%t, disposition=%v", tc.progress, next.disposition)
			}
			a.review(agent.ParseGoalDecision("Tests passed"))
			a.finish(&agent.RunResult{StopReason: "completed"}, nil, nil)
			if (a.goal.Status == "completed") != tc.complete {
				t.Fatal(a.goal)
			}
		})
	}
}

func TestGoalContinuationAndInterruption(t *testing.T) {
	g := &session.Goal{}
	a := goalAudit{external: true, goal: g, runID: "previous", progress: true}
	a.review(agent.ParseGoalDecision("profiled slow path\nGOAL NEXT"))
	a.finish(&agent.RunResult{FinalOutput: "profiled slow path", StopReason: "completed"}, nil, nil)
	if g.PendingFrom != "previous" || g.Attempts != 1 || g.Status != "active" {
		t.Fatal(g)
	}
	next := goalAudit{external: true, goal: g, runID: "next"}
	next.review(agent.ParseGoalDecision("GOAL NEXT"))
	next.finish(&agent.RunResult{StopReason: "completed"}, nil, nil)
	if g.Status != "blocked" || g.PendingFrom != "" {
		t.Fatal(g)
	}
	next.finish(&agent.RunResult{Interrupted: true}, context.Canceled, nil)
	if g.Status != "paused" {
		t.Fatal(g)
	}
}

func TestGoalAgentProposesCriteriaAndWaitsForAcceptance(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(data), "propose concrete acceptance criteria") {
			t.Error("goal absent from model context")
		}
		step := calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if step == 1 {
			_, _ = fmt.Fprint(w, "data: "+`{"choices":[{"index":0,"delta":{"content":"Next examine the cold-start baseline.\nGOAL NEXT"}}]}`+"\n\ndata: [DONE]\n\n")
			return
		}
		if !strings.Contains(string(data), "Next examine the cold-start baseline.") {
			t.Error("in-run continuation lost the previous progress report")
		}
		_, _ = fmt.Fprint(w, "data: "+`{"choices":[{"index":0,"delta":{"content":"I propose measuring first-search latency.\nGOAL PROPOSE: Measure first-search latency.\nGOAL REVIEW"}}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()
	cfg := config.Config{Active: "test/model", Providers: []config.ProviderConfig{{Name: "test", Protocol: "openai", APIKey: "fixture-secret", BaseURL: server.URL + "/v1", Models: []config.ModelDefinition{{Name: "model", Model: "gpt-4o-mini", ContextWindow: 128000}}}}}
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	b, err := NewAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, b.Close)
	host := &subagentDemoHost{}
	r, err := b.ExecuteCommand(t.Context(), "/goal Make search faster", host)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = b.Run(t.Context(), r.AgentInput, nil, host); err != nil {
		t.Fatal(err)
	}
	saved, err := b.sessions.store.Load(b.CurrentSessionID())
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 || saved.Goal.Attempts != 1 || saved.Goal.Status != "review" || saved.Goal.Criteria != "" || saved.Goal.Proposal != "Measure first-search latency." || !strings.Contains(saved.Goal.Evidence, "latency") {
		t.Fatalf("calls=%d goal=%+v", calls.Load(), saved.Goal)
	}
}

func TestGoalProposalNeedsConfirmation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	b := &Bot{sessions: sessionState{ctxMgr: contextmgr.New(contextmgr.Config{}), store: session.New(t.TempDir())}}
	b.cmd = command.New(command.Deps{CtxMgr: b.sessions.ctxMgr})
	b.registerSessionCommands(b.cmd.Parser)
	g := &session.Goal{Objective: "improve performance", Status: "review", Proposal: "first search below 1 second"}
	if err := b.saveGoal(g); err != nil {
		t.Fatal(err)
	}
	out, err := b.ExecuteCommand(t.Context(), "/goal confirm", nil)
	if err != nil || out.Action != protocol.CommandContinue {
		t.Fatalf("%+v %v", out, err)
	}
	curr := b.sessions.store.CurrentGoal()
	if curr.Objective != g.Objective || curr.Criteria != g.Proposal || curr.Proposal != "" {
		t.Fatal(curr)
	}
}

func TestGoalFinalCheckMustRunAloneAndSurviveUntilCloseout(t *testing.T) {
	const cmd = "go test ./..."
	a := goalAudit{goal: &session.Goal{Check: cmd}, runID: "run"}
	event := func(name string, args map[string]any, state string) protocol.StepEvent {
		input := toolcore.JSONArgs(args)
		r := protocol.ExecutionReceipt{ID: "physical-" + name, Execution: protocol.ExecutionIdentity{RunID: "run"}, Tool: name, CallID: "call", ArgumentsHash: toolcore.EvidenceHash(input), Status: "success", Process: protocol.ProcessObservation{Task: "job", State: state, ExitCodeKnown: state == "exited"}}
		return protocol.StepEvent{Action: protocol.StepActionExecuteTool, ToolName: name, CallID: "call", ToolInput: input, Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{r}}}
	}
	shell := event("shell", map[string]any{"command": cmd}, "running")
	wait := event("process", map[string]any{"action": "wait", "task": "job"}, "exited")
	a.observe(shell)
	a.observe(wait)
	if a.receipt == "" {
		t.Fatal("verified process exit missing")
	}
	a.observe(event("edit", map[string]any{}, ""))
	if a.receipt != "" {
		t.Fatal("stale verification after edit")
	}
	a.observe(protocol.StepEvent{Action: protocol.StepActionToolStart})
	a.observe(protocol.StepEvent{Action: protocol.StepActionToolStart})
	a.observe(event("edit", map[string]any{}, ""))
	a.observe(event("shell", map[string]any{"command": cmd}, "exited"))
	if a.receipt != "" {
		t.Fatal("accepted parallel final check")
	}
	t.Run("wait for exited process report", func(t *testing.T) {
		audit := goalAudit{goal: &session.Goal{Check: cmd}, runID: "run"}
		pending := event("shell", map[string]any{"command": cmd}, "exited")
		pending.Evidence.Executions[0].Process.TestReportState = "pending"
		audit.observe(pending)
		if audit.receipt != "" || audit.task != "job" || audit.checkIssue == "" {
			t.Fatalf("pending: %+v", audit)
		}
		audit.observe(wait)
		if audit.receipt == "" || audit.checkIssue != "" {
			t.Fatalf("drained: %+v", audit)
		}
	})
	t.Run("empty selection then corrected discovery", func(t *testing.T) {
		audit := goalAudit{goal: &session.Goal{Check: cmd}, runID: "run"}
		audit.observe(shell)
		empty := event("process", map[string]any{"action": "wait", "task": "job"}, "exited")
		empty.Evidence.Executions[0].Process.NoTestsRun = true
		audit.observe(empty)
		audit.review(agent.ParseGoalDecision("All tests passed.\nGOAL DONE"))
		audit.finish(&agent.RunResult{StopReason: "completed"}, nil, nil)
		if audit.goal.Status != "review" || !strings.Contains(audit.goal.Evidence, "zero tests") {
			t.Fatalf("empty selection accepted: %+v", audit.goal)
		}
		audit.observe(shell)
		audit.observe(wait)
		audit.review(agent.ParseGoalDecision("The selected test ran."))
		audit.finish(&agent.RunResult{StopReason: "completed"}, nil, nil)
		if audit.goal.Status != "completed" {
			t.Fatalf("fresh verification ignored: %+v", audit.goal)
		}
	})
	t.Run("adopting a process started before an edit", func(t *testing.T) {
		audit := goalAudit{goal: &session.Goal{Check: cmd}, runID: "run"}
		audit.observe(shell)
		audit.observe(event("edit", map[string]any{}, ""))
		reused := event("shell", map[string]any{"command": cmd}, "running")
		reused.Evidence.Executions[0].Process.Reason = "reused_running"
		audit.observe(reused)
		audit.observe(wait)
		if audit.receipt != "" {
			t.Fatal("accepted exit from a process launched before the edit")
		}
	})
	t.Run("argument names match the executed tool", func(t *testing.T) {
		audit := goalAudit{goal: &session.Goal{Check: cmd}, runID: "run"}
		audit.observe(event("shell", map[string]any{"Command": cmd}, "exited"))
		if audit.receipt != "" {
			t.Fatal("accepted a missing command through a case variant")
		}
		audit.observe(shell)
		audit.observe(event("process", map[string]any{"Action": "wait", "task": "job"}, "exited"))
		if audit.receipt != "" {
			t.Fatal("accepted a missing action through a case variant")
		}
	})
	t.Run("execution-normalized arguments", func(t *testing.T) {
		audit := goalAudit{goal: &session.Goal{Check: cmd}, runID: "run"}
		audit.observe(event("shell", map[string]any{"command": " " + cmd + "\n"}, "running"))
		audit.observe(event("process", map[string]any{"action": " WAIT ", "task": "job"}, "exited"))
		if audit.receipt == "" {
			t.Fatal("missed the exit of the requested command")
		}
	})
}

func TestGoalProposalBelongsToLatestReview(t *testing.T) {
	for _, tt := range []struct{ label, answer, want string }{
		{"withdrawn", "Need your opinion.\nGOAL REVIEW", ""},
		{"new", "GOAL PROPOSE: 保留完整条件\nGOAL REVIEW", "保留完整条件"},
		{"long", "GOAL PROPOSE: " + strings.Repeat("条件", 400) + "，并保持兼容\nGOAL REVIEW", strings.Repeat("条件", 400) + "，并保持兼容"},
	} {
		t.Run(tt.label, func(t *testing.T) {
			g := &session.Goal{Proposal: "old"}
			a := goalAudit{goal: g}
			a.review(agent.ParseGoalDecision(tt.answer))
			if g.Proposal != tt.want {
				t.Fatalf("proposal bytes=%d want %d", len(g.Proposal), len(tt.want))
			}
		})
	}
}

func TestGoalCloseWithoutReviewedAnswerPauses(t *testing.T) {
	g := &session.Goal{Evidence: "last confirmed observation"}
	a := goalAudit{goal: g}
	a.finish(&agent.RunResult{StopReason: "completed"}, nil, nil)
	if g.Status != "paused" || g.Evidence != "last confirmed observation" {
		t.Fatal(g)
	}
}

func TestGoalProgressExcludesBookkeepingAndEmptyPolls(t *testing.T) {
	for _, tc := range []struct {
		tool     string
		process  protocol.ProcessObservation
		progress bool
	}{
		{"todo_create", protocol.ProcessObservation{}, false},
		{"todo_update", protocol.ProcessObservation{}, false},
		{"process", protocol.ProcessObservation{State: "running", UnchangedWaits: 2}, false},
		{"process", protocol.ProcessObservation{State: "running", NewOutputBytes: 10}, true},
		{"shell", protocol.ProcessObservation{State: "exited", ExitCodeKnown: true, ExitCode: 1}, true},
	} {
		a := goalAudit{goal: &session.Goal{}, runID: "run"}
		input := toolcore.JSONArgs(map[string]any{"action": "wait"})
		r := protocol.ExecutionReceipt{ID: "receipt", CallID: "call", Tool: tc.tool, Execution: protocol.ExecutionIdentity{RunID: a.runID}, Process: tc.process, ArgumentsHash: toolcore.EvidenceHash(input)}
		a.observe(protocol.StepEvent{Action: protocol.StepActionExecuteTool, ToolName: tc.tool, CallID: r.CallID, ToolInput: input, Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{r}}})
		if a.progress != tc.progress {
			t.Fatalf("%+v: progress=%v", tc, a.progress)
		}
	}
}

func TestGoalRepeatedPairAcrossRunsDoesNotEarnContinuation(t *testing.T) {
	input := func(path string) []byte { return toolcore.JSONArgs(map[string]any{"path": path}) }
	g := &session.Goal{RecentObservations: []string{"read " + toolcore.EvidenceHash(input("A")) + " first"}}
	a := goalAudit{goal: g, runID: "run"}
	read := func(path, output string) bool {
		args := input(path)
		r := protocol.ExecutionReceipt{ID: "id", CallID: "call", Execution: protocol.ExecutionIdentity{RunID: a.runID}, Tool: "read", ArgumentsHash: toolcore.EvidenceHash(args), OutputHash: output}
		return a.observe(protocol.StepEvent{Action: protocol.StepActionExecuteTool, ToolName: r.Tool, CallID: r.CallID, ToolInput: args, Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{r}}})
	}
	if read("A", "first") || !read("B", "second") {
		t.Fatal("persisted observation lost or first read ignored")
	}
	a = goalAudit{goal: g, runID: "next"}
	if read("A", "first") || read("B", "second") || a.progress {
		t.Fatal("repeated pair counted as progress")
	}
	if !read("A", "changed") || !read("A", "first") {
		t.Fatal("actual changes ignored")
	}
	for i := 0; i < 100; i++ {
		read(fmt.Sprint(i), "output")
	}
	if n := len(g.RecentObservations); n != 64 {
		t.Fatalf("history length %d", n)
	}
}

func TestGoalProcessObservationIgnoresHandleAndTracksResult(t *testing.T) {
	g := &session.Goal{}
	for index, tt := range []struct {
		text string
		exit int
		want bool
	}{{"ok", 0, true}, {"ok", 0, false}, {"ok", 1, true}, {"new diagnostic", 1, true}} {
		p := protocol.ProcessObservation{State: "exited", ExitCodeKnown: true, ExitCode: tt.exit, OutputComplete: true, SampleHash: toolcore.EvidenceHash([]byte(tt.text))}
		p.Task = fmt.Sprintf("process_%d", index)
		r := protocol.ExecutionReceipt{Tool: "shell", ArgumentsHash: "args", Process: p, OutputHash: toolcore.OutputHash(toolcore.ToolOutput{Text: tt.text, Process: p})}
		if got := rememberGoalObservation(g, &r); got != tt.want {
			t.Fatalf("%+v: got progress %v", tt, got)
		}
	}
}

func TestRunGoalOnlyUpdatesItsOriginalSessionAndCriteria(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	store := session.New(t.TempDir())
	b := &Bot{sessions: sessionState{ctxMgr: contextmgr.New(contextmgr.Config{}), store: store}}
	original := store.StartNew()
	original.Goal = &session.Goal{Status: "active", Objective: "verify", Criteria: "keep original"}
	testutil.Check(t, store.Save(original))
	notify := protocol.WithCoordination(t.Context(), protocol.Coordination{Notification: true})
	if b.sessions.goalForRun(notify, original.ID, mode.Standard) != nil || b.sessions.goalForRun(t.Context(), original.ID, mode.Plan) != nil {
		t.Fatal("non-goal turn acquired a goal audit")
	}
	audit := b.sessions.goalForRun(t.Context(), original.ID, mode.Standard)
	b.sessions.ctxMgr.Add("user", "uncommitted turn")
	testutil.Check(t, audit.preservation.Save([]protocol.PreservedFile{{Path: "original"}}))
	saved, err := session.New(original.CWD).Load(original.ID)
	testutil.Check(t, err)
	if len(saved.Goal.PreservedFiles) != 1 || len(saved.Messages) != 0 || len(saved.Transcript) != 0 {
		t.Fatal("preservation must commit only the baseline before execution")
	}
	reject := func() {
		t.Helper()
		if err := audit.preservation.Save([]protocol.PreservedFile{{Path: "stale"}}); err == nil {
			t.Fatal("saved a stale baseline")
		}
		err := b.commitGoalRun(audit, &agent.RunResult{StopReason: "completed"}, nil, nil)
		if err == nil || !protocol.EvidenceIncomplete(err) {
			t.Fatalf("stale closeout error = %v", err)
		}
		if g := store.CurrentGoal(); g != nil && (g.Status != "active" || len(g.PreservedFiles) != 0) {
			t.Fatalf("stale audit changed the current goal: %+v", g)
		}
		if current := store.Current(); len(current.Messages) != 0 || len(current.Transcript) != 0 {
			t.Fatal("stale closeout published the old turn")
		}
	}
	replacement := store.Current()
	replacement.Goal.PreservedFiles = nil
	replacement.Goal.Criteria = "new criterion"
	testutil.Check(t, store.Save(replacement))
	reject()
	other := store.StartNew()
	reject()
	other.Goal = original.Goal
	testutil.Check(t, store.Save(other))
	reject()
}

func TestGoalPreservesFilesAcrossScheduledRuns(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	sessionID := make(chan string, 1)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		answer := "GOAL REVIEW"
		if calls.Add(1) == 1 {
			saved, err := session.New(dir).Load(<-sessionID)
			if err != nil || saved.Goal == nil || len(saved.Goal.PreservedFiles) != 1 || saved.Goal.PreservedFiles[0].SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte("original"))) {
				t.Errorf("missing original digest on disk before first model call (load error %v)", err)
			}
			answer = "GOAL NEXT"
		}
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\ndata: [DONE]\n\n", answer)
	}))
	defer server.Close()
	if err := config.Save(config.Config{Active: "test/model", Providers: []config.ProviderConfig{{Name: "test", Protocol: "openai", APIKey: "fixture-secret", BaseURL: server.URL + "/v1", Models: []config.ModelDefinition{{Name: "model", Model: "gpt-4o-mini", ContextWindow: 128000}}}}}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "source.txt")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	b, err := NewAt(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, b.Close)
	host := &subagentDemoHost{}
	if _, err := b.ExecuteCommand(t.Context(), "/goal Maintain the originals", host); err != nil {
		t.Fatal(err)
	}
	cmd, err := b.ExecuteCommand(t.Context(), "/goal refine Preserve files: source.txt", host)
	if err != nil {
		t.Fatal(err)
	}
	sessionID <- b.CurrentSessionID()
	ctx := protocol.WithGoalScheduling(t.Context())
	if _, err := b.Run(ctx, cmd.AgentInput, nil, host); err != nil {
		t.Fatal(err)
	}
	saved, err := b.sessions.store.Load(b.CurrentSessionID())
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.Goal.PreservedFiles) != 1 || saved.Goal.PreservedFiles[0].SHA256 == "" || saved.Goal.PendingFrom == "" {
		t.Fatalf("no durable baseline or pending continuation: %+v", saved.Goal)
	}
	if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	answer, err := b.Run(protocol.WithGoalContinuation(ctx), "Continue the active session goal from the last verified result.", nil, host)
	if err != nil || !strings.Contains(answer, `原件校验未通过："source.txt"`) {
		t.Fatalf("answer=%q err=%v", answer, err)
	}
	if g := b.sessions.store.CurrentGoal(); g.Status != "review" || !strings.Contains(g.Evidence, "原件校验未通过") {
		t.Fatalf("preservation verdict lost: %+v", g)
	}
	if _, err := b.ExecuteCommand(t.Context(), "/goal different objective", host); err != nil {
		t.Fatal(err)
	}
	if len(b.sessions.store.CurrentGoal().PreservedFiles) != 0 {
		t.Fatal("replacement goal inherited baseline")
	}
}

func TestPreservationIssueOverridesAcceptance(t *testing.T) {
	for _, marker := range []string{"GOAL NEXT", "GOAL DONE", "GOAL REVIEW"} {
		audit := goalAudit{goal: &session.Goal{Check: "true"}, receipt: "success"}
		audit.preservation.NeedsReview = true
		if hint := audit.review(agent.ParseGoalDecision("Original changed.\n" + marker)); hint != "" {
			t.Fatal(hint)
		}
		audit.finish(&agent.RunResult{StopReason: "completed", FinalOutput: "Original changed."}, nil, nil)
		if audit.goal.Status != "review" || audit.goal.Evidence != "Original changed." {
			t.Fatal(audit.goal)
		}
	}
}

func TestGoalNamedGoTestAcceptance(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	// The fixture is self-contained and has no external dependencies.
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOCACHE", filepath.Join(t.TempDir(), "cache"))
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module payments\n\ngo 1.24\n"), 0600); err != nil {
		t.Fatal(err)
	}
	b := &Bot{sessions: sessionState{ctxMgr: contextmgr.New(contextmgr.Config{}), store: session.New(dir)}}
	b.cmd = command.New(command.Deps{CtxMgr: b.sessions.ctxMgr})
	b.cmd.RegisterAction("goal", "", b.goalCommand)
	setup := func(input string) *session.Goal {
		t.Helper()
		r, err := b.cmd.Parse(input).Execute(t.Context())
		if err != nil || r.Action != protocol.CommandContinue {
			t.Fatalf("command %s: %+v %v", input, r, err)
		}
		return b.sessions.store.CurrentGoal()
	}
	setup("/goal Verify payments")
	named := setup("/goal check --test TestPaymentRetry")
	shellTool := &shell.ShellTool{}
	defer testutil.Cleanup(t, shellTool.Shutdown)
	for _, tc := range []struct{ target, body, expected, status string }{
		{"TestPaymentRetry", "t.Skip()", "skip", "review"},
		{"TestOther", "", "missing", "review"},
		{"TestPaymentRetry", "", "pass", "completed"},
		{"TestPaymentRetry", "t.Skip()", "", "completed"},
	} {
		if tc.expected == "" {
			named = setup("/goal check go test -json -count=1 .")
			if named.CheckTest != "" {
				t.Fatal("stale target on whole-suite check")
			}
		}
		source := "package payments\nimport \"testing\"\nfunc TestNeighbor(t *testing.T) {}\nfunc " + tc.target + "(t *testing.T){" + tc.body + "}\n"
		if err := os.WriteFile(filepath.Join(dir, "payments_test.go"), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		ctx := workspace.WithManager(t.Context(), workspace.New(dir, nil))
		ctx = protocol.WithGoalTest(ctx, named.Check, named.CheckTest)
		args := map[string]any{"command": named.Check, "sandbox_mode": "host"}
		out, err := shellTool.ExecuteWithPermission(ctx, args, toolcore.PermissionRequest{Capabilities: []string{toolcore.CapProcessHost}})
		if err != nil {
			t.Fatal(err)
		}
		tool := "shell"
		audit := goalAudit{goal: named, runID: "run"}
		observe := func() {
			input := toolcore.JSONArgs(args)
			r := protocol.ExecutionReceipt{ID: "receipt", CallID: "call", Tool: tool, Execution: protocol.ExecutionIdentity{RunID: "run"}, ArgumentsHash: toolcore.EvidenceHash(input), Status: "success", Process: out.Process}
			audit.observe(protocol.StepEvent{Action: protocol.StepActionExecuteTool, CallID: "call", ToolName: tool, ToolInput: input, Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{r}}})
		}
		observe()
		for out.Process.State == "running" {
			tool = "process"
			args = map[string]any{"action": "wait", "task": out.Process.Task, "wait_timeout_ms": 10000}
			out, err = shell.NewProcessTool(shellTool).Execute(ctx, args)
			if err != nil {
				t.Fatal(err)
			}
			observe()
		}
		if out.Process.ExitCode != 0 || out.Process.TestOutcome != tc.expected {
			t.Fatalf("expected %s: %+v\n%s", tc.expected, out.Process, out.Text)
		}
		audit.review(agent.ParseGoalDecision("All tests passed.\nGOAL DONE"))
		audit.finish(&agent.RunResult{StopReason: "completed"}, nil, nil)
		if named.Status != tc.status || named.CheckTest != "" && !strings.Contains(named.Evidence, "TestPaymentRetry") {
			t.Fatalf("goal: %+v", named)
		}
	}
}

func TestLatePreservationPreventsGoalAcceptance(t *testing.T) {
	a := goalAudit{goal: &session.Goal{Check: "true"}, receipt: "success"}
	a.review(agent.ParseGoalDecision("Verified."))
	a.preservation.NeedsReview = true
	a.finish(&agent.RunResult{StopReason: "completed", FinalOutput: "Verified."}, nil, nil)
	if a.goal.Status != "review" || !strings.Contains(a.goal.Evidence, "after the final check") {
		t.Fatalf("late requirement lost: %+v", a.goal)
	}
}

func TestDelegatedGoalRequiresCurrentSuccessfulEvidence(t *testing.T) {
	input := toolcore.JSONArgs(map[string]any{"command": "go test ./..."})
	event := func(status string) protocol.StepEvent {
		r := protocol.ExecutionReceipt{ID: "id", Tool: "shell", CallID: "call", Status: status,
			Execution: protocol.ExecutionIdentity{RunID: "run"}, ArgumentsHash: toolcore.EvidenceHash(input),
			Process: protocol.ProcessObservation{State: "exited", ExitCodeKnown: true}}
		return protocol.StepEvent{Action: protocol.StepActionExecuteTool, ToolName: r.Tool, CallID: r.CallID,
			ToolInput: input, Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{r}}}
	}
	stale := event("success")
	stale.Evidence.Executions[0].Execution.RunID = "old"
	failedTest := event("success")
	failedTest.Evidence.Executions[0].Process.TestOutcome = "fail"
	empty := event("success")
	empty.Evidence.Executions[0].Process.NoTestsRun = true
	pending, unreadable := event("success"), event("success")
	pending.Evidence.Executions[0].Process.TestReportState = "pending"
	unreadable.Evidence.Executions[0].Process.TestReportState = "unreadable"
	start := protocol.StepEvent{Action: protocol.StepActionToolStart, ToolName: "shell"}
	ok, fail := event("success"), event("error")
	todo := protocol.StepEvent{Action: protocol.StepActionExecuteTool, ToolName: "todo_update"}
	for _, tc := range []struct {
		name   string
		want   string
		events []protocol.StepEvent
	}{
		{"claim only", "review", nil}, {"stale", "review", []protocol.StepEvent{stale}},
		{"failed test with zero exit", "review", []protocol.StepEvent{failedTest}},
		{"pending report", "review", []protocol.StepEvent{pending}},
		{"unreadable report", "review", []protocol.StepEvent{unreadable}},
		{"zero tests", "review", []protocol.StepEvent{empty}}, {"failed last", "review", []protocol.StepEvent{ok, fail}},
		{"todo alone", "review", []protocol.StepEvent{todo}}, {"pending", "review", []protocol.StepEvent{ok, start}},
		{"blocked", "review", []protocol.StepEvent{ok, {Action: protocol.StepActionToolBlocked, ToolName: "shell"}}},
		{"parallel failure", "review", []protocol.StepEvent{start, start, fail, ok}},
		{"retry", "completed", []protocol.StepEvent{start, fail, start, ok, todo}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := goalAudit{goal: &session.Goal{Delegated: true}, runID: "run"}
			for _, e := range tc.events {
				a.observe(e)
			}
			answer := "All tests passed.\nGOAL DONE"
			a.review(agent.ParseGoalDecision(answer))
			a.finish(&agent.RunResult{StopReason: "completed", FinalOutput: answer}, nil, nil)
			if a.goal.Status != tc.want || a.goal.Evidence == "" {
				t.Fatalf("%+v", a.goal)
			}
		})
	}
}

func TestGoalReviewReplacesPriorDisposition(t *testing.T) {
	g := &session.Goal{}
	a := goalAudit{goal: g, runID: "r", external: true, progress: true}
	a.review(agent.ParseGoalDecision("in progress\nGOAL NEXT"))
	a.review(agent.ParseGoalDecision("need decision\nGOAL REVIEW"))
	a.finish(&agent.RunResult{StopReason: "completed", FinalOutput: "need decision"}, nil, nil)
	if g.PendingFrom != "" || g.Status != "review" || g.Attempts != 0 {
		t.Fatalf("stale continuation: %+v", g)
	}
}

func TestGoalCannotFinishWithRevokedReceipt(t *testing.T) {
	for _, g := range []*session.Goal{{Check: "true"}, {Delegated: true}} {
		a := goalAudit{goal: g, disposition: goalVerified}
		a.finish(&agent.RunResult{StopReason: "completed"}, nil, nil)
		if g.Status != "review" {
			t.Fatalf("verified without receipt: %+v", g)
		}
	}
}

func TestGoalScheduleChargesOnlyAcceptedContinuation(t *testing.T) {
	for _, tc := range []struct {
		name            string
		result          agent.RunResult
		cancel, persist error
	}{
		{"interrupted", agent.RunResult{Interrupted: true}, nil, nil},
		{"cancelled", agent.RunResult{StopReason: "completed"}, context.Canceled, nil},
		{"checkpoint", agent.RunResult{StopReason: "completed"}, nil, os.ErrPermission},
		{"partial", agent.RunResult{StopReason: "incomplete"}, nil, nil},
		{"failed", agent.RunResult{StopReason: "completed", Error: os.ErrInvalid}, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &session.Goal{Attempts: 1}
			a := goalAudit{external: true, goal: g, runID: "run", progress: true}
			a.review(agent.ParseGoalDecision("GOAL NEXT"))
			a.finish(&tc.result, tc.cancel, tc.persist)
			if g.Status != "paused" || g.PendingFrom != "" || g.Attempts != 1 {
				t.Fatalf("discarded continuation charged: %+v", g)
			}
		})
	}
}

func TestGoalScheduleRequiresRunIdentity(t *testing.T) {
	g := &session.Goal{}
	a := goalAudit{goal: g, external: true}
	a.review(agent.ParseGoalDecision("GOAL NEXT"))
	a.finish(&agent.RunResult{StopReason: "completed"}, nil, nil)
	if g.Status != "paused" || g.PendingFrom != "" || g.Attempts != 0 {
		t.Fatal(g)
	}
}

func TestGoalAcceptanceIdentityAndMarkers(t *testing.T) {
	const check = "go test ./..."
	input := toolcore.JSONArgs(map[string]any{"command": check})
	for _, delegated := range []bool{false, true} {
		for _, tc := range []struct {
			name, run, call, marker, want string
			lateStart                     bool
		}{
			{"verified", "run", "call", agent.GoalDone, "completed", false},
			{"missing run", "", "call", agent.GoalDone, "review", false},
			{"missing call", "run", "", agent.GoalDone, "review", false},
			{"review overrides success", "run", "call", agent.GoalReview, "review", false},
			{"next overrides success", "run", "call", agent.GoalNext, "active", false},
			{"late start", "run", "call", agent.GoalDone, "review", true},
		} {
			t.Run(fmt.Sprintf("delegated=%t/%s", delegated, tc.name), func(t *testing.T) {
				g := &session.Goal{Delegated: delegated}
				if !delegated {
					g.Check = check
				}
				a := goalAudit{goal: g, runID: tc.run, external: true}
				r := protocol.ExecutionReceipt{ID: "id", Tool: "shell", CallID: tc.call, Status: "success", Execution: protocol.ExecutionIdentity{RunID: tc.run}, ArgumentsHash: toolcore.EvidenceHash(input), Process: protocol.ProcessObservation{State: "exited", ExitCodeKnown: true}}
				a.observe(protocol.StepEvent{Action: protocol.StepActionExecuteTool, ToolName: r.Tool, CallID: tc.call, ToolInput: input, Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{r}}})
				answer := "Tests passed.\n" + tc.marker
				a.review(agent.ParseGoalDecision(answer))
				if tc.lateStart {
					a.observe(protocol.StepEvent{Action: protocol.StepActionToolStart, ToolName: "edit"})
				}
				a.finish(&agent.RunResult{StopReason: "completed", FinalOutput: answer}, nil, nil)
				if g.Status != tc.want || (g.PendingFrom != "") != (tc.want == "active") {
					t.Fatalf("want %s, got %+v", tc.want, g)
				}
			})
		}
	}
}

func TestGoalReceiptBelongsToReviewedAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, check, answer string
		replace             bool
	}{
		{"delegation needs a report", "", "GOAL DONE", false},
		{"delegation needs a marker", "", "Tests passed.", false},
		{"explicit check takes precedence", "go test ./...", "Tests passed.\nGOAL DONE", false},
		{"replacement requires another review", "", "Tests passed.\nGOAL DONE", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &session.Goal{Delegated: true, Check: tc.check}
			a := goalAudit{goal: g, runID: "run", external: true}
			input := toolcore.JSONArgs(map[string]any{"path": "result"})
			observe := func(id string) {
				r := protocol.ExecutionReceipt{ID: id, Tool: "read", CallID: id, Status: "success", Execution: protocol.ExecutionIdentity{RunID: "run"}, ArgumentsHash: toolcore.EvidenceHash(input)}
				a.observe(protocol.StepEvent{Action: protocol.StepActionExecuteTool, ToolName: r.Tool, CallID: id, ToolInput: input, Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{r}}})
			}
			observe("original")
			a.review(agent.ParseGoalDecision(tc.answer))
			if tc.replace {
				observe("replacement")
			}
			a.finish(&agent.RunResult{StopReason: "completed", FinalOutput: tc.answer}, nil, nil)
			want := "review"
			if tc.check != "" {
				want = "active"
			}
			if g.Status != want {
				t.Fatalf("want %s, got %+v", want, g)
			}
		})
	}
}

func TestGoalBlockedSiblingCannotBeHiddenBySuccess(t *testing.T) {
	const check = "go test ./..."
	input := toolcore.JSONArgs(map[string]any{"command": check})
	r := protocol.ExecutionReceipt{ID: "receipt", CallID: "check", Tool: "shell", Status: "success",
		Execution: protocol.ExecutionIdentity{RunID: "run"}, ArgumentsHash: toolcore.EvidenceHash(input),
		Process: protocol.ProcessObservation{State: "exited", ExitCodeKnown: true}}
	success := protocol.StepEvent{Action: protocol.StepActionExecuteTool, ToolName: r.Tool, CallID: r.CallID,
		ToolInput: input, Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{r}}}
	for _, tc := range []struct {
		tool      string
		delegated bool
	}{
		{"edit", false}, {"edit", true}, {"todo_update", false},
	} {
		for _, blockedFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/delegated=%t/blockedFirst=%t", tc.tool, tc.delegated, blockedFirst), func(t *testing.T) {
				g := &session.Goal{Delegated: tc.delegated}
				if !tc.delegated {
					g.Check = check
				}
				a := goalAudit{goal: g, runID: "run"}
				start := protocol.StepEvent{Action: protocol.StepActionToolStart, ToolName: r.Tool, CallID: r.CallID}
				block := protocol.StepEvent{Action: protocol.StepActionToolBlocked, ToolName: tc.tool, CallID: "blocked"}
				first, second := start, block
				if blockedFirst {
					first, second = block, start
				}
				second.ToolBatchIndex = 1
				a.observe(first)
				a.observe(second)
				a.observe(success)
				answer := "Checked.\nGOAL DONE"
				a.review(agent.ParseGoalDecision(answer))
				if a.receipt != "" || a.disposition == goalVerified {
					t.Fatal("blocked sibling disappeared from acceptance")
				}
				a.observe(start)
				a.observe(success)
				a.review(agent.ParseGoalDecision(answer))
				a.finish(&agent.RunResult{StopReason: "completed", FinalOutput: answer}, nil, nil)
				if g.Status != "completed" || g.Attempts != 0 {
					t.Fatalf("standalone retry lost: %+v", g)
				}
			})
		}
	}
}

func TestGoalContinuationStopsAtReviewBoundary(t *testing.T) {
	for _, external := range []bool{false, true} {
		for _, tc := range []struct {
			attempts int
			progress bool
			want     string
		}{
			{1, false, "blocked"},
			{goalContinuationLimit, true, "budget_limited"},
			{goalContinuationLimit, false, "budget_limited"},
		} {
			g := &session.Goal{Attempts: tc.attempts}
			a := goalAudit{goal: g, external: external, runID: "run", progress: tc.progress}
			if hint := a.review(agent.ParseGoalDecision(agent.GoalNext)); hint != "" {
				t.Fatalf("unexpected retry: %s", hint)
			}
			a.finish(&agent.RunResult{StopReason: "completed"}, nil, nil)
			if g.Status != tc.want || g.Attempts != tc.attempts || g.PendingFrom != "" {
				t.Fatalf("external=%t case=%+v: %+v", external, tc, g)
			}
		}
	}
}

func TestGoalNormalizedFileBindsRequestAndDeduplicatesExecution(t *testing.T) {
	a := goalAudit{goal: &session.Goal{}, runID: "run"}
	read := func(path, request string) bool {
		input := func(p string) []byte { return toolcore.JSONArgs(map[string]any{"path": p}) }
		r := protocol.ExecutionReceipt{ID: "id", CallID: "call", Execution: protocol.ExecutionIdentity{RunID: a.runID}, Tool: "read", ArgumentsHash: toolcore.EvidenceHash(input("/w/a")), RequestHash: toolcore.EvidenceHash(input(request)), OutputHash: "output"}
		return a.observe(protocol.StepEvent{Action: protocol.StepActionExecuteTool, ToolName: r.Tool, CallID: r.CallID, ToolInput: input(path), Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{r}}})
	}
	if read("b", "a") || !read("a", "a") || read("./a", "./a") {
		t.Fatal("request binding or canonical deduplication failed")
	}
}

func TestGoalRelativeFilesAcrossScheduledRuns(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "source.txt"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		n := calls.Add(1)
		if n == 1 || n == 3 {
			name, args := "read", `{"path":"source.txt"}`
			if n == 3 {
				name, args = "write", `{"path":"copy.txt","content":"original"}`
			}
			fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c%d","type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`, n, name, args)
			return
		}
		answer := "GOAL REVIEW"
		if n == 2 {
			answer = "GOAL NEXT"
		}
		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}}]}\n\ndata: [DONE]\n\n", answer)
	}))
	defer server.Close()
	if err := config.Save(config.Config{Active: "test/model", Providers: []config.ProviderConfig{{Name: "test", Protocol: "openai", APIKey: "fixture-secret", BaseURL: server.URL + "/v1", Models: []config.ModelDefinition{{Name: "model", Model: "gpt-4o-mini", ContextWindow: 128000}}}}}); err != nil {
		t.Fatal(err)
	}
	b, err := NewAt(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, b.Close)
	b.SetFullAccess(true)
	host := &subagentDemoHost{}
	cmd, err := b.ExecuteCommand(t.Context(), "/goal Copy source.txt to copy.txt", host)
	if err != nil {
		t.Fatal(err)
	}
	ctx := protocol.WithGoalScheduling(t.Context())
	if _, err = b.Run(ctx, cmd.AgentInput, nil, host); err != nil {
		t.Fatal(err)
	}
	g := b.sessions.store.CurrentGoal()
	if g.PendingFrom == "" || len(g.RecentObservations) != 1 {
		t.Fatalf("missing read progress: %+v", g)
	}
	if _, err = b.Run(protocol.WithGoalContinuation(ctx), "Continue the active session goal from the last checkpoint.", nil, host); err != nil {
		t.Fatal(err)
	}
	g = b.sessions.store.CurrentGoal()
	data, err := os.ReadFile(filepath.Join(dir, "copy.txt"))
	if err != nil || string(data) != "original" || g.Status != "review" || len(g.RecentObservations) != 2 {
		t.Fatalf("missing write progress: %+v, %v", g, err)
	}
}

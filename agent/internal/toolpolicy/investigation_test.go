package toolpolicy

import (
	"strconv"
	"testing"

	"nekocode/protocol"
	"nekocode/tools/core"
)

func TestInvestigationUsesOnlyMatchingEvidenceAndResetsAfterChanges(t *testing.T) {
	batch := func(name, args, out string) []core.ToolCallResult {
		x := protocol.ExecutionReceipt{Tool: name, ArgumentsHash: args, OutputHash: out, Status: "success"}
		return []core.ToolCallResult{{Name: name, Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{x}}}}
	}
	var h Investigation
	for _, input := range [][]core.ToolCallResult{
		batch("read", "A", "v1"), batch("read", "B", "v1"), batch("read", "A", "v2"),
		batch("edit", "C", "ok"), batch("read", "A", "v2"), batch("grep", "A", "v2"),
	} {
		if h.Observe(input) != nil {
			t.Fatal("new evidence treated as repetition")
		}
	}
	if h.Observe(batch("read", "A", "v2")) != nil || h.Observe(batch("read", "A", "v2")) == nil {
		t.Fatal("repeated lookup missed")
	}
	if h.Observe(batch("read", "A", "v2")) != nil {
		t.Fatal("repeated hint consumed context")
	}
	for _, bad := range []string{"truncated", "failed", "denied", "incomplete", "unverified shell"} {
		var check Investigation
		input := batch("read", "A", "v1")
		switch bad {
		case "truncated":
			input[0].Evidence.Bounded = true
		case "failed":
			input[0].Evidence.Executions[0].Status = "error"
		case "denied":
			input[0].Evidence.Executions = nil
		case "incomplete":
			input[0].Evidence.Executions[0].Artifact.Incomplete = true
		case "unverified shell":
			input = batch("shell", "A", "v1")
		}
		for range 3 {
			if check.Observe(input) != nil {
				t.Fatal(bad)
			}
		}
	}
	var check Investigation
	test := batch("shell", "A", "out")
	receipt := &test[0].Evidence.Executions[0]
	receipt.RawComplete = true
	receipt.Process = protocol.ProcessObservation{State: "exited", TestOutcome: "pass", ExitCodeKnown: true}
	for range 2 {
		if check.Observe(test) != nil {
			t.Fatal("duplicate successful test missed")
		}
	}
	if check.Observe(test) == nil {
		t.Fatal("duplicate successful test missed")
	}
}

func TestInvestigationOrdinaryShellRequiresCompleteExit(t *testing.T) {
	p := protocol.ProcessObservation{State: "exited", ExitCodeKnown: true, OutputComplete: true}
	for _, tc := range []struct {
		name   string
		change func(*protocol.ProcessObservation)
	}{
		{"ok", nil},
		{"partial", func(p *protocol.ProcessObservation) { p.OutputComplete = false }},
		{"failed", func(p *protocol.ProcessObservation) { p.ExitCode = 1 }},
		{"running", func(p *protocol.ProcessObservation) { p.State = "running" }},
		{"missing test result", func(p *protocol.ProcessObservation) { p.TestName = "suite" }},
		{"empty suite", func(p *protocol.ProcessObservation) { p.NoTestsRun = true }},
		{"contradictory pass", func(p *protocol.ProcessObservation) { p.TestOutcome, p.NoTestsRun = "pass", true }},
		{"unreadable pass", func(p *protocol.ProcessObservation) { p.TestOutcome, p.TestReportState = "pass", "unreadable" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := protocol.ExecutionReceipt{Tool: "shell", ArgumentsHash: "git-status", OutputHash: "files", Status: "success", RawComplete: true, Process: p}
			if tc.change != nil {
				tc.change(&x.Process)
			}
			batch := []core.ToolCallResult{{Name: "shell", Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{x}}}}
			var h Investigation
			for range 2 {
				if h.Observe(batch) != nil {
					t.Fatal("unexpected repetition hint")
				}
			}
			if (h.Observe(batch) != nil) != (tc.change == nil) || h.Observe(batch) != nil {
				t.Fatal("unexpected repetition hint")
			}
		})
	}
}

func TestInvestigationWaitsForSustainedRepetition(t *testing.T) {
	read := func(path string) core.ToolCallResult {
		return core.ToolCallResult{Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{
			{Tool: "read", ArgumentsHash: path, OutputHash: "v1", Status: "success"},
		}}}
	}
	a, b := read("a"), read("b")
	var h Investigation
	for i, batch := range [][]core.ToolCallResult{{a}, {a}, {a, b}, {b}, {a}, {a}} {
		if got := h.Observe(batch) != nil; got != (i == 4) {
			t.Fatalf("batch %d hint=%t", i, got)
		}
	}
}

func TestInvestigationMixedFailureRestartsReadHistory(t *testing.T) {
	read := core.ToolCallResult{Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{
		{Tool: "read", ArgumentsHash: "file", OutputHash: "text", Status: "success"},
	}}}
	failed := core.ToolCallResult{Name: "grep", Error: "failed"}
	var h Investigation
	for range 3 {
		if h.Observe([]core.ToolCallResult{read, failed}) != nil {
			t.Fatal("hint from failed batch")
		}
	}
	for step := 1; step <= 4; step++ {
		want := step == 3
		if got := h.Observe([]core.ToolCallResult{read}) != nil; got != want {
			t.Fatalf("clean batch=%d hint=%t", step, got)
		}
	}
}

func TestInvestigationRecheckAtCapacity(t *testing.T) {
	var h Investigation
	read := func(i int) []core.ToolCallResult {
		x := protocol.ExecutionReceipt{Tool: "read", ArgumentsHash: strconv.Itoa(i), OutputHash: "same", Status: "success"}
		return []core.ToolCallResult{{Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{x}}}}
	}
	for i := range 64 {
		h.Observe(read(i))
	}
	if h.Observe(read(0)) != nil || h.Observe(read(1)) == nil {
		t.Fatal("rechecking known files cleared history")
	}
}

func TestLatestTaskReadRequiresUnmodifiedCurrentLookup(t *testing.T) {
	target := func(calls []core.ToolCallItem, results []core.ToolCallResult) string {
		var g Guidance
		_, id, complete := g.ObserveBatch(calls, results)
		if id != "" && !complete {
			t.Fatal("read must require complete handoff")
		}
		return id
	}
	calls := []core.ToolCallItem{{ID: "lookup", Name: "task_result", Args: map[string]any{"id": "worker"}}}
	receipt := protocol.ExecutionReceipt{CallID: "lookup", Tool: "task_result", ArgumentsHash: "args", OutputHash: "output", Status: "success"}
	results := []core.ToolCallResult{{ID: "lookup", Name: "task_result", Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{receipt}}}}
	if got := target(calls, results); got != "worker" {
		t.Fatal(got)
	}
	for _, key := range []string{"cursor", "offset", "limit", "result_ref", "attempt_id"} {
		calls[0].Args[key] = "explicit"
		if target(calls, results) != "" {
			t.Fatal(key)
		}
		delete(calls[0].Args, key)
	}
	results[0].Evidence.Bounded = true
	if target(calls, results) != "" {
		t.Fatal("bounded or redacted result allowed early yield")
	}
}

func TestTaskReadUsesEffectiveTargetAndArguments(t *testing.T) {
	call := core.ToolCallItem{ID: "lookup", Name: "proxy", Args: map[string]any{"id": "outer"}, EffectiveName: "task_result", EffectiveArgs: map[string]any{"id": "owner"}}
	receipt := protocol.ExecutionReceipt{CallID: call.ID, Tool: call.EffectiveName, Status: "success", ArgumentsHash: "args", OutputHash: "output"}
	result := core.ToolCallResult{ID: call.ID, Name: call.EffectiveName, Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{receipt}}}
	check := func(want string) {
		t.Helper()
		var g Guidance
		_, id, complete := g.ObserveBatch([]core.ToolCallItem{call}, []core.ToolCallResult{result})
		if id != want || complete != (want != "") {
			t.Fatalf("got id=%q complete=%v, want %q", id, complete, want)
		}
	}
	check("owner")
	call.EffectiveArgs["attempt_id"] = "past"
	check("")
	delete(call.EffectiveArgs, "attempt_id")
	result.PermissionDenied = true
	check("")
	result.PermissionDenied = false
	result.Evidence.Executions[0].CallID = "foreign"
	check("")
}

func TestGuidanceDetectsTruncatedShellLoopAndResetsOnProgress(t *testing.T) {
	truncShell := func(id string) ([]core.ToolCallItem, []core.ToolCallResult) {
		return []core.ToolCallItem{{ID: id, Name: "shell", Args: map[string]any{"command": "cat big.log"}}},
			[]core.ToolCallResult{{
				ID:     id,
				Name:   "shell",
				Output: "[Tool output truncated. Full result: /tmp/out.txt]",
				Evidence: protocol.ToolEvidence{
					Bounded: true,
					Executions: []protocol.ExecutionReceipt{{
						CallID: id, Tool: "shell", Status: "success",
						Process: protocol.ProcessObservation{State: "exited", ExitCodeKnown: true, OutputComplete: false},
					}},
				},
			}}
	}
	cleanEdit := func(id string) ([]core.ToolCallItem, []core.ToolCallResult) {
		return []core.ToolCallItem{{ID: id, Name: "edit"}},
			[]core.ToolCallResult{{
				ID:   id,
				Name: "edit",
				Evidence: protocol.ToolEvidence{
					FileChanged: true,
					Executions:  []protocol.ExecutionReceipt{{CallID: id, Tool: "edit", Status: "success"}},
				},
			}}
	}

	var g Guidance
	// 3 consecutive truncated shell probes should not trigger yet; 4th triggers.
	for i := 1; i <= 3; i++ {
		calls, results := truncShell(strconv.Itoa(i))
		if hint, _, _ := g.ObserveBatch(calls, results); hint != nil {
			t.Fatalf("batch %d triggered early: %+v", i, hint)
		}
	}
	calls, results := truncShell("4")
	hint, _, _ := g.ObserveBatch(calls, results)
	if hint == nil || hint.Type != "truncated_shell_loop" {
		t.Fatalf("expected truncated_shell_loop hint on 4th consecutive batch, got %+v", hint)
	}
	// An edit resets the streak.
	ec, er := cleanEdit("edit-1")
	if h, _, _ := g.ObserveBatch(ec, er); h != nil {
		t.Fatalf("unexpected hint on edit: %+v", h)
	}
	// Second reminder requires the larger repeat gap (8 consecutive batches).
	for i := 1; i <= 7; i++ {
		c, r := truncShell("r2-" + strconv.Itoa(i))
		if h, _, _ := g.ObserveBatch(c, r); h != nil {
			t.Fatalf("second cycle batch %d triggered early: %+v", i, h)
		}
	}
	c, r := truncShell("r2-8")
	if h, _, _ := g.ObserveBatch(c, r); h == nil || h.Type != "truncated_shell_loop" {
		t.Fatalf("expected second truncated_shell_loop hint, got %+v", h)
	}
	// Capped at 2 reminders per run: further batches must not spam.
	for i := 1; i <= 10; i++ {
		c, r := truncShell("cap-" + strconv.Itoa(i))
		if h, _, _ := g.ObserveBatch(c, r); h != nil && h.Type == "truncated_shell_loop" {
			t.Fatalf("exceeded reminder cap at batch %d", i)
		}
	}
}

func TestGuidanceDetectsProlongedShellOnlyLoop(t *testing.T) {
	shellCall := func(i int) ([]core.ToolCallItem, []core.ToolCallResult) {
		id := strconv.Itoa(i)
		return []core.ToolCallItem{{ID: id, Name: "shell", Args: map[string]any{"command": "echo " + id}}},
			[]core.ToolCallResult{{
				ID:     id,
				Name:   "shell",
				Output: id,
				Evidence: protocol.ToolEvidence{
					Executions: []protocol.ExecutionReceipt{{
						CallID: id, Tool: "shell", ArgumentsHash: "args-" + id, OutputHash: "out-" + id, Status: "success", RawComplete: true,
						Process: protocol.ProcessObservation{State: "exited", ExitCodeKnown: true, OutputComplete: true},
					}},
				},
			}}
	}
	var g Guidance
	// 11 shell-only batches followed by a read resets the streak.
	for i := range 11 {
		c, r := shellCall(i)
		if h, _, _ := g.ObserveBatch(c, r); h != nil {
			t.Fatalf("shell %d triggered early: %+v", i, h)
		}
	}
	readCall := []core.ToolCallItem{{ID: "rd", Name: "read"}}
	readRes := []core.ToolCallResult{{ID: "rd", Name: "read", Evidence: protocol.ToolEvidence{Executions: []protocol.ExecutionReceipt{{CallID: "rd", Tool: "read", ArgumentsHash: "f", OutputHash: "o", Status: "success"}}}}}
	if h, _, _ := g.ObserveBatch(readCall, readRes); h != nil {
		t.Fatalf("unexpected hint on read: %+v", h)
	}
	// 12 consecutive shell-only batches trigger prolonged_shell_loop once.
	for i := 100; i < 111; i++ {
		c, r := shellCall(i)
		if h, _, _ := g.ObserveBatch(c, r); h != nil {
			t.Fatalf("shell %d triggered early after reset: %+v", i, h)
		}
	}
	c, r := shellCall(111)
	if h, _, _ := g.ObserveBatch(c, r); h == nil || h.Type != "prolonged_shell_loop" {
		t.Fatalf("expected prolonged_shell_loop hint, got %+v", h)
	}
	// Does not repeat after reminding once.
	c, r = shellCall(112)
	if h, _, _ := g.ObserveBatch(c, r); h != nil {
		t.Fatalf("expected no duplicate prolonged_shell_loop hint, got %+v", h)
	}
}

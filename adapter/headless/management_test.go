package headless

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"nekocode/agent/mode"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	rt "nekocode/runtime"
)

func rpc(t *testing.T, h *harness, method string, fields map[string]any) map[string]any {
	t.Helper()
	if fields == nil {
		fields = map[string]any{}
	}
	fields["subtype"] = method
	h.send(t, map[string]any{"type": "control_request", "request_id": method, "request": fields})
	return h.until(t, "control_response")["response"].(map[string]any)
}

func TestManagementModelPermissionsAndDiscovery(t *testing.T) {
	model := "first"
	full := false
	h := newHarnessWithServices(t, func(context.Context, string, rt.RunHost) (string, error) { return "done", nil }, Options{}, rt.ServiceGroups{
		Commands: rt.CommandsServices{
			ExecuteCommand: func(context.Context, string, rt.RunHost) (rt.CommandResult, error) {
				return rt.CommandResult{Action: rt.CommandIgnored}, nil
			},
			CommandMenu: func(context.Context, string) (rt.CommandMenu, bool) {
				return rt.CommandMenu{Items: []rt.CommandMenuItem{{Value: "/help", Label: "Help"}}}, true
			},
		},
		Models: rt.ModelsServices{
			CurrentModel: func() rt.ModelSelection { return rt.ModelSelection{Model: model} },
			ModelOptions: func() ([]rt.ModelOption, string) { return []rt.ModelOption{{Name: "first"}, {Name: "second"}}, model },
			SelectSessionModel: func(name string, _ *string) (rt.ModelSelection, error) {
				model = name
				return rt.ModelSelection{Model: name}, nil
			},
		},
		Permissions: rt.PermissionsServices{
			SetFullAccess: func(on bool) { full = on },
			PermissionMode: func() string {
				if full {
					return "full"
				}
				return "manual"
			},
		},
		Skills: rt.SkillsServices{
			SkillManagementView: func() rt.SkillManagementView {
				return rt.SkillManagementView{MCP: []rt.MCPServerView{{Name: "test", Args: []string{"secret-token"}, Command: "private-command"}}}
			},
		},
		Tools: rt.ToolsServices{
			ToolNames: func() []string { return []string{"read", "shell"} },
		},
	})
	info := rpc(t, h, "server.info", nil)["response"].(map[string]any)
	if len(info["tools"].([]any)) != 2 || len(info["commands"].([]any)) != 1 || info["protocol_version"] != ProtocolVersion {
		t.Fatal(info)
	}
	if f := rpc(t, h, "models.list", nil); f["subtype"] != "success" {
		t.Fatal(f)
	}
	if f := rpc(t, h, "model.set", map[string]any{"model": "second"}); f["response"].(map[string]any)["model"] != "second" {
		t.Fatal(f)
	}
	if f := rpc(t, h, "permissions.set", map[string]any{"full_access": true}); f["response"].(map[string]any)["permission_mode"] != "full" {
		t.Fatal(f)
	}
	f := rpc(t, h, "extensions.list", nil)
	if _, ok := f["response"].(map[string]any)["plugins"]; ok {
		t.Fatal("unexpected plugins field")
	}
	data, _ := json.Marshal(f)
	if strings.Contains(string(data), "secret-token") || strings.Contains(string(data), "private-command") {
		t.Fatal(string(data))
	}
	h.finish(t)
}

func TestManagementBusySteerAndShutdown(t *testing.T) {
	steered := make(chan string, 1)
	h := newHarnessWithServices(t, func(ctx context.Context, _ string, _ rt.RunHost) (string, error) { <-ctx.Done(); return "", ctx.Err() }, Options{}, rt.ServiceGroups{
		Commands: rt.CommandsServices{
			Steer: func(_ context.Context, text string) error { steered <- text; return nil },
		},
		Models: rt.ModelsServices{
			SelectSessionModel: func(string, *string) (rt.ModelSelection, error) {
				t.Error("model switched during run")
				return rt.ModelSelection{}, nil
			},
		},
	})
	h.send(t, user("one", "run"))
	// input_queued acknowledges the frame before the run is eligible for steering.
	for h.until(t, "system")["subtype"] != "init" {
	}
	if f := rpc(t, h, "text", nil); f["subtype"] != "error" || f["error"] != `unsupported method "text"` {
		t.Fatalf("feature name reached idle-only dispatch: %v", f)
	}
	if f := rpc(t, h, "model.set", map[string]any{"model": "other"}); f["subtype"] != "error" {
		t.Fatal(f)
	}
	if f := rpc(t, h, "run.steer", map[string]any{"text": "change direction"}); f["subtype"] != "success" {
		t.Fatal(f)
	}
	if text := <-steered; text != "change direction" {
		t.Fatal(text)
	}
	if f := rpc(t, h, "shutdown", map[string]any{"mode": "cancel"}); f["subtype"] != "success" {
		t.Fatal(f)
	}
	if f := h.until(t, "result"); f["stop_reason"] != "cancelled" {
		t.Fatal(f)
	}
	if err := <-h.done; err != nil {
		t.Fatal(err)
	}
}

func TestInteractionModeSelection(t *testing.T) {
	selected := mode.Standard
	h := newHarnessWithServices(t, func(context.Context, string, rt.RunHost) (string, error) { return "", nil }, Options{}, rt.ServiceGroups{
		Sessions: rt.SessionsServices{CurrentSessionID: func() string { return "current" }},
		Modes: rt.ModesServices{
			Current: func() mode.ID { return selected },
			Options: mode.Definitions,
			Set: func(id mode.ID) error {
				if _, err := mode.Resolve(id); err != nil {
					return err
				}
				selected = id
				return nil
			},
			Resolve: func(string) (mode.Snapshot, error) { d, err := mode.Resolve(selected); return d.Snapshot, err },
		},
	})
	info := rpc(t, h, "server.info", nil)["response"].(map[string]any)
	view := info["interaction_mode"].(map[string]any)
	if view["selected"] != "standard" || len(view["options"].([]any)) != len(mode.Definitions()) || !slices.Contains(info["capabilities"].([]any), any("mode.set")) {
		t.Fatal(info)
	}
	for _, req := range []map[string]any{{"session_id": "old", "mode": "plan"}, {"mode": "plan"}, {"session_id": "current", "mode": "unknown"}} {
		if f := rpc(t, h, "mode.set", req); f["subtype"] != "error" || selected != mode.Standard {
			t.Fatal(f)
		}
	}
	for _, option := range mode.Definitions() {
		f := rpc(t, h, "mode.set", map[string]any{"session_id": "current", "mode": option.ID})
		if f["subtype"] != "success" || f["response"].(map[string]any)["selected"] != string(option.ID) || selected != option.ID {
			t.Fatal(f)
		}
	}
}

func TestSessionRename(t *testing.T) {
	var target, name string
	h := newHarnessWithServices(t, func(context.Context, string, rt.RunHost) (string, error) { return "", nil }, Options{}, rt.ServiceGroups{
		Sessions: rt.SessionsServices{
			RenameSession: func(id, value string) error { target, name = id, value; return nil },
		},
	})
	for _, req := range []map[string]any{{"session_id": "other"}, {"name": "label"}, {"session_id": "other", "name": nil}} {
		if f := rpc(t, h, "session.rename", req); f["subtype"] != "error" || target != "" {
			t.Fatal(f)
		}
	}
	for _, value := range []string{" 审查 ", ""} {
		f := rpc(t, h, "session.rename", map[string]any{"session_id": "other", "name": value})
		if f["subtype"] != "success" || target != "other" || name != strings.TrimSpace(value) {
			t.Fatal(f, target, name)
		}
	}
}

func TestManagementSessionsAndRewind(t *testing.T) {
	session := ""
	rewound := ""
	h := newHarnessWithServices(t, func(context.Context, string, rt.RunHost) (string, error) { return "done", nil }, Options{}, rt.ServiceGroups{
		Commands: rt.CommandsServices{
			ExecuteCommand: func(context.Context, string, rt.RunHost) (rt.CommandResult, error) {
				return rt.CommandResult{Action: rt.CommandIgnored}, nil
			},
			CommandMenu: func(context.Context, string) (rt.CommandMenu, bool) {
				return rt.CommandMenu{Items: []rt.CommandMenuItem{{Value: "/rewind checkpoint-1", Label: "First"}}}, true
			},
		},
		Sessions: rt.SessionsServices{
			NewSession:       func() (rt.SessionMeta, error) { session = "new-session"; return rt.SessionMeta{ID: session}, nil },
			CurrentSessionID: func() string { return session },
			ResumeSession:    func(id string) error { session = id; return nil },
			ListSessions:     func() []rt.SessionMeta { return []rt.SessionMeta{{ID: session}} },
			SessionMessagesPage: func(_, _ int) (rt.SessionMessagePage, error) {
				return rt.SessionMessagePage{Messages: []rt.DisplayMessage{{Role: "user", Content: session}}, NextOffset: 1, Total: 1}, nil
			},
			DeleteSession: func(string) error { return nil },
		},
		Tools: rt.ToolsServices{
			Checkpoints: func() ([]rt.CheckpointInfo, error) {
				return []rt.CheckpointInfo{{ID: "checkpoint-1", Label: "First"}}, nil
			},
			Rewind: func(_ context.Context, id string) (string, error) { rewound = id; return "restored", nil },
		},
	})
	for _, method := range []string{"sessions.list", "session.history", "workspace.checkpoints"} {
		if f := rpc(t, h, method, nil); f["subtype"] != "success" {
			t.Fatal(f)
		}
	}
	if f := rpc(t, h, "session.resume", map[string]any{"session_id": "restored"}); f["subtype"] != "success" {
		t.Fatal(f)
	}
	if f := rpc(t, h, "session.history", nil); f["response"].(map[string]any)["session_id"] != "restored" {
		t.Fatal(f)
	}
	if f := rpc(t, h, "session.delete", map[string]any{"session_id": "restored"}); f["subtype"] != "error" {
		t.Fatal(f)
	}
	if f := rpc(t, h, "workspace.rewind", map[string]any{"checkpoint_id": "checkpoint-1"}); f["subtype"] != "success" || rewound != "checkpoint-1" {
		t.Fatal(f)
	}
	h.send(t, user("one", "run"))
	if f := h.until(t, "result"); f["session_id"] != "restored" {
		t.Fatal(f)
	}
	h.finish(t)
}

func TestRunSummaryDenialsAndSubagentOutput(t *testing.T) {
	h := newHarness(t, func(_ context.Context, _ string, host rt.RunHost) (string, error) {
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentText, SubAgentID: "child", Output: "pre"})
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentMessage, SubAgentID: "child", Output: "child answer"})
		host.Confirm(rt.ConfirmRequest{Approval: (&rt.ApprovalContext{Scope: rt.ApprovalScopeProject}).WithDecisionOptions("shell"), ToolName: "shell", CallID: "denied"})
		host.Step(protocol.StepEvent{Action: protocol.StepActionRunSummary, Summary: &protocol.RunSummary{StepCount: 150, StopReason: "step_limit"}})
		return "partial", nil
	}, Options{IncludePartialMessages: true})
	h.send(t, user("one", "run"))
	f := h.until(t, "subagent")
	if f["subagent_id"] != "child" || f["event"] != "text_delta" || f["user_message_uuid"] != "one" || f["run_id"] == nil {
		t.Fatal(f)
	}
	f = h.until(t, "subagent")
	if f["text"] != "child answer" {
		t.Fatal(f)
	}
	p := h.until(t, "control_request")
	h.send(t, reply(p["request_id"], map[string]any{"behavior": "deny"}))
	f = h.until(t, "result")
	if f["stop_reason"] != "step_limit" || f["step_count"] != float64(150) || f["is_error"] != true || len(f["permission_denials"].([]any)) != 1 {
		t.Fatal(f)
	}
	h.finish(t)
}

func TestSummaryTerminalPrecedence(t *testing.T) {
	for _, reason := range []string{"completed", "step_limit", "cancelled", "execution_error", "incomplete"} {
		for _, failed := range []bool{false, true} {
			t.Run(reason+fmt.Sprint(failed), func(t *testing.T) {
				h := newHarness(t, func(_ context.Context, _ string, host rt.RunHost) (string, error) {
					host.Step(protocol.StepEvent{Action: protocol.StepActionRunSummary, Summary: &protocol.RunSummary{StepCount: 2, StopReason: reason}})
					if failed {
						return "", errors.New("cleanup failed")
					}
					return "answer", nil
				}, Options{})
				h.send(t, user("one", "run"))
				f := h.until(t, "result")
				want := reason
				if failed {
					want = "execution_error"
				}
				if f["stop_reason"] != want || f["is_error"] != (want != "completed") {
					t.Fatal(f)
				}
				h.finish(t)
			})
		}
	}
}

func TestHistoryLimitsAndFailedResumeBinding(t *testing.T) {
	session := ""
	h := newHarnessWithServices(t, func(context.Context, string, rt.RunHost) (string, error) { return "ok", nil }, Options{}, rt.ServiceGroups{
		Sessions: rt.SessionsServices{
			NewSession:       func() (rt.SessionMeta, error) { session = "initial"; return rt.SessionMeta{ID: session}, nil },
			CurrentSessionID: func() string { return session },
			ResumeSession:    func(id string) error { session = id; return errors.New("checkpoint recovery failed") },
			SessionMessagesPage: func(offset, limit int) (rt.SessionMessagePage, error) {
				messages := []rt.DisplayMessage{{Content: strings.Repeat("x", 5<<20)}, {Content: strings.Repeat("y", 5<<20)}}
				end := min(offset+limit, len(messages))
				return rt.SessionMessagePage{Messages: messages[offset:end], NextOffset: end, HasMore: end < len(messages), Total: len(messages)}, nil
			},
		},
	})
	if f := rpc(t, h, "session.resume", map[string]any{"session_id": "restored"}); f["subtype"] != "error" {
		t.Fatal(f)
	}
	if f := rpc(t, h, "session.history", nil); f["subtype"] != "error" {
		t.Fatal(f)
	}
	f := rpc(t, h, "session.history", map[string]any{"limit": 1})["response"].(map[string]any)
	if f["session_id"] != "restored" || f["has_more"] != true || f["next_offset"] != float64(1) {
		t.Fatal(f)
	}
	if f := rpc(t, h, "server.info", nil); f["subtype"] != "success" {
		t.Fatal(f)
	}
	h.finish(t)
}

func TestInitializeVersion(t *testing.T) {
	h := newHarness(t, func(context.Context, string, rt.RunHost) (string, error) { return "", nil }, Options{})
	if f := rpc(t, h, "initialize", map[string]any{"protocol_version": "unknown"}); f["subtype"] != "error" {
		t.Fatal(f)
	}
	if f := rpc(t, h, "initialize", map[string]any{"protocol_version": ProtocolVersion}); f["subtype"] != "success" {
		t.Fatal(f)
	}
	h.finish(t)
}

func TestShutdownDrainKeepsInteractionsAlive(t *testing.T) {
	h := newHarness(t, func(_ context.Context, _ string, host rt.RunHost) (string, error) {
		if !host.Confirm(rt.ConfirmRequest{Approval: (&rt.ApprovalContext{Scope: rt.ApprovalScopeProject}).WithDecisionOptions("shell"), ToolName: "shell", CallID: "pending"}).Allowed {
			return "", errors.New("approval rejected")
		}
		return "done", nil
	}, Options{})
	h.send(t, user("one", "run"))
	request := h.until(t, "control_request")
	if f := rpc(t, h, "shutdown", map[string]any{"mode": "drain"}); f["subtype"] != "success" {
		t.Fatal(f)
	}
	h.send(t, user("two", "rejected"))
	for {
		f := h.until(t, "system")
		if f["rejected_uuid"] == "two" {
			break
		}
	}
	h.send(t, reply(request["request_id"], map[string]any{"behavior": "allow"}))
	if f := h.until(t, "result"); f["stop_reason"] != "completed" {
		t.Fatal(f)
	}
	if err := <-h.done; err != nil {
		t.Fatal(err)
	}
}

func TestCapabilitiesAreNotControlMethods(t *testing.T) {
	h := newHarness(t, func(context.Context, string, rt.RunHost) (string, error) { return "ok", nil }, Options{})
	for _, method := range []string{"text", "fifo_turns", "subagent_output", "run_summary", "permission_denials", "can_use_tool", "nekocode_question"} {
		if f := rpc(t, h, method, nil); f["subtype"] != "error" {
			t.Fatalf("%s incorrectly accepted: %v", method, f)
		}
	}
	if f := rpc(t, h, "server.info", nil); f["subtype"] != "success" {
		t.Fatal(f)
	}
	h.finish(t)
}

func TestManagementCapabilitiesMatchIndividualServices(t *testing.T) {
	cases := []struct {
		name     string
		services rt.ServiceGroups
		want     []string
	}{
		{"current_model_only", rt.ServiceGroups{
			Models: rt.ModelsServices{
				CurrentModel: func() rt.ModelSelection { return rt.ModelSelection{Model: "x"} },
			},
		}, nil},
		{"model_catalog_only", rt.ServiceGroups{
			Models: rt.ModelsServices{
				ModelOptions: func() ([]rt.ModelOption, string) { return nil, "" },
			},
		}, []string{"models.list"}},
		{"read_only_sessions", rt.ServiceGroups{
			Sessions: rt.SessionsServices{
				CurrentSessionID: func() string { return "current" },
				ListSessions:     func() []rt.SessionMeta { return nil },
				SessionMessages:  func() []rt.DisplayMessage { return nil },
			},
		}, []string{"sessions.list"}},
		{"paged_history_only", rt.ServiceGroups{
			Sessions: rt.SessionsServices{
				SessionMessagesPage: func(int, int) (rt.SessionMessagePage, error) { return rt.SessionMessagePage{}, nil },
			},
		}, []string{"session.history"}},
		{"session_create_only", rt.ServiceGroups{
			Sessions: rt.SessionsServices{
				NewSession: func() (rt.SessionMeta, error) { return rt.SessionMeta{}, nil },
			},
		}, []string{"session.new"}},
		{"session_resume_only", rt.ServiceGroups{
			Sessions: rt.SessionsServices{
				ResumeSession: func(string) error { return nil },
			},
		}, []string{"session.resume"}},
		{"session_rename_only", rt.ServiceGroups{
			Sessions: rt.SessionsServices{
				RenameSession: func(string, string) error { return nil },
			},
		}, []string{"session.rename"}},
		{"session_delete_only", rt.ServiceGroups{
			Sessions: rt.SessionsServices{
				DeleteSession: func(string) error { return nil },
			},
		}, []string{"session.delete"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			backend := rt.New(rt.RunnerFunc(func(context.Context, string, rt.RunHost) (string, error) { return "", nil }), tc.services)
			defer testutil.Cleanup(t, backend.Close)
			s := &server{backend: backend}
			got := s.capabilities(s.manifest())
			for _, method := range []string{"models.list", "sessions.list", "session.history", "session.new", "session.resume", "session.rename", "session.delete"} {
				if slices.Contains(got, method) != slices.Contains(tc.want, method) {
					t.Errorf("%s: capabilities=%v want management methods=%v", method, got, tc.want)
				}
			}
		})
	}
}

func TestContextSnapshotExposesComposition(t *testing.T) {
	contexts := rt.ServiceGroups{
		Context: rt.ContextServices{
			ContextSnapshot: func() rt.ContextSnapshot {
				return rt.ContextSnapshot{
					Budget: 128_000, Used: 62_400, Free: 65_600,
					SystemPrompt: 11_200, ToolDefTokens: 4_000, MessageTokens: 47_200,
					CompactCount: 1, CacheHitTokens: 20_500, CacheMissTokens: 1_300,
					Segments: []rt.ContextSegment{{Key: "system", Label: "系统提示", Tokens: 11_200, Tone: "muted"}},
				}
			},
		},
	}
	h := newHarnessWithBackend(t, func(context.Context, string, rt.RunHost) (string, error) { return "", nil }, Options{}, contexts, func(r *rt.Runtime) Backend {
		return struct {
			Backend
			contextReader
			backgroundTaskReader
		}{r, r, coordinatorOwnershipBackend{current: "session-test"}}
	})

	info := rpc(t, h, "server.info", nil)["response"].(map[string]any)
	var methods []string
	for _, value := range info["capabilities"].([]any) {
		methods = append(methods, value.(string))
	}
	if !slices.Contains(methods, "context.snapshot") {
		t.Fatalf("capabilities = %v", methods)
	}

	body := rpc(t, h, "context.snapshot", nil)["response"].(map[string]any)
	if body["session_id"] != "session-test" {
		t.Fatalf("session_id = %v", body["session_id"])
	}
	if _, ok := body["background_task_count"]; ok {
		t.Fatal("background inspection should be opt-in")
	}
	withCount := rpc(t, h, "context.snapshot", map[string]any{"include_background": true})["response"].(map[string]any)
	if withCount["background_task_count"] != float64(0) || withCount["background_settlement"] != "settled" {
		t.Fatalf("empty scheduler not identified: %v", withCount)
	}
	snapshot := body["context"].(map[string]any)
	if snapshot["budget"].(float64) != 128_000 || snapshot["used"].(float64) != 62_400 {
		t.Fatalf("context = %v", snapshot)
	}
	if segments := snapshot["segments"].([]any); len(segments) != 1 || segments[0].(map[string]any)["label"] != "系统提示" {
		t.Fatalf("segments = %v", segments)
	}
	// No active turn yet, so the snapshot must not claim one.
	if _, ok := body["run_id"]; ok {
		t.Fatalf("idle snapshot must omit run_id: %v", body)
	}

	// Without the service the method is not advertised and must be rejected.
	bare := newHarness(t, func(context.Context, string, rt.RunHost) (string, error) { return "", nil }, Options{})
	if f := rpc(t, bare, "context.snapshot", nil); f["subtype"] != "error" {
		t.Fatalf("unsupported context.snapshot reported success: %v", f)
	}
	bare.finish(t)
	h.finish(t)
}

func TestObserveControlMethods(t *testing.T) {
	h := newHarnessWithBackend(t, func(_ context.Context, _ string, host rt.RunHost) (string, error) {
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentStart, SubAgentID: "child", SubAgentPrompt: "Count the examples."})
		host.Step(protocol.StepEvent{Action: protocol.StepActionSubAgentEnd, SubAgentID: "child", SubAgentStatus: "completed"})
		return "ok", nil
	}, Options{}, rt.ServiceGroups{}, func(r *rt.Runtime) Backend {
		return struct {
			Backend
			runObserver
		}{r, r}
	})
	info := rpc(t, h, "server.info", nil)["response"].(map[string]any)
	var methods []string
	for _, value := range info["capabilities"].([]any) {
		methods = append(methods, value.(string))
	}
	for _, method := range []string{"observe.overview", "observe.runs", "observe.run"} {
		if !slices.Contains(methods, method) {
			t.Fatalf("capability %s missing from %v", method, methods)
		}
	}

	// Publish a run into the runtime's store through its public events path.
	h.send(t, map[string]any{"type": "user", "uuid": "u-obs", "message": map[string]any{"role": "user", "content": "hi"}})
	h.until(t, "result")

	overview := rpc(t, h, "observe.overview", nil)["response"].(map[string]any)
	if overview["window"] == "" || overview["capabilities"] == nil {
		t.Fatalf("overview = %v", overview)
	}
	runs := rpc(t, h, "observe.runs", map[string]any{"limit": 10})["response"].(map[string]any)["runs"].([]any)
	if len(runs) == 0 {
		t.Fatal("observe.runs returned no runs")
	}
	first := runs[0].(map[string]any)
	runID, _ := first["id"].(string)
	if runID == "" || first["state"] == "" {
		t.Fatalf("run summary = %v", first)
	}
	detail := rpc(t, h, "observe.run", map[string]any{"run_id": runID})["response"].(map[string]any)
	if detail["run"] == nil {
		t.Fatalf("run detail = %v", detail)
	}
	if _, ok := detail["tools"]; !ok {
		t.Fatalf("run detail must carry tools: %v", detail)
	}
	// Privacy: no prompt or output text in the observation payloads.
	raw, _ := json.Marshal([]any{overview, runs, detail})
	if strings.Contains(string(raw), `"input"`) || strings.Contains(string(raw), `"output"`) || strings.Contains(string(raw), `"prompt"`) {
		t.Fatalf("observation leaked run content: %s", raw)
	}

	if f := rpc(t, h, "observe.run", nil); f["subtype"] != "error" {
		t.Fatalf("missing run_id reported success: %v", f)
	}
	if f := rpc(t, h, "observe.run", map[string]any{"run_id": "run_missing"}); f["subtype"] != "error" {
		t.Fatalf("unknown run reported success: %v", f)
	}
	h.finish(t)
}

func TestObserveUnavailableWithoutReader(t *testing.T) {
	bare := newHarnessWithBackend(t, func(context.Context, string, rt.RunHost) (string, error) { return "", nil }, Options{}, rt.ServiceGroups{}, func(r *rt.Runtime) Backend {
		return struct{ Backend }{r}
	})
	info := rpc(t, bare, "server.info", nil)["response"].(map[string]any)
	for _, value := range info["capabilities"].([]any) {
		if value == "observe.overview" {
			t.Fatal("observe capability advertised without run observer")
		}
	}
	if f := rpc(t, bare, "observe.overview", nil); f["subtype"] != "error" {
		t.Fatalf("observe.overview without capability = %v", f)
	}
	bare.finish(t)
}

func TestCheckpointsUnavailableReturnsError(t *testing.T) {
	h := newHarnessWithServices(t, func(context.Context, string, rt.RunHost) (string, error) { return "", nil }, Options{}, rt.ServiceGroups{
		Tools: rt.ToolsServices{
			Rewind: func(context.Context, string) (string, error) { return "ok", nil },
		},
	})
	if f := rpc(t, h, "workspace.checkpoints", nil); f["subtype"] != "error" {
		t.Fatalf("missing checkpoint query reported success: %v", f)
	}
	h.finish(t)
}

func TestCheckpointLookupFailureIsControlError(t *testing.T) {
	h := newHarnessWithServices(t, func(context.Context, string, rt.RunHost) (string, error) { return "", nil }, Options{}, rt.ServiceGroups{
		Tools: rt.ToolsServices{
			Checkpoints: func() ([]rt.CheckpointInfo, error) { return nil, errors.New("checkpoint manifest unreadable") },
		},
	})
	info := rpc(t, h, "server.info", nil)["response"].(map[string]any)
	var methods []string
	for _, value := range info["capabilities"].([]any) {
		methods = append(methods, value.(string))
	}
	if !slices.Contains(methods, "workspace.checkpoints") || slices.Contains(methods, "workspace.rewind") {
		t.Fatal(methods)
	}
	if f := rpc(t, h, "workspace.checkpoints", nil); f["subtype"] != "error" || !strings.Contains(f["error"].(string), "manifest unreadable") {
		t.Fatal(f)
	}
	if f := rpc(t, h, "server.info", nil); f["subtype"] != "success" {
		t.Fatal(f)
	}
	h.finish(t)
}

func TestHistoryUsesPageCallbackWithoutFullProjection(t *testing.T) {
	session := ""
	pages := 0
	h := newHarnessWithServices(t, func(context.Context, string, rt.RunHost) (string, error) { return "ok", nil }, Options{}, rt.ServiceGroups{
		Sessions: rt.SessionsServices{
			NewSession:       func() (rt.SessionMeta, error) { session = "initial"; return rt.SessionMeta{ID: session}, nil },
			CurrentSessionID: func() string { return session }, ListSessions: func() []rt.SessionMeta { return nil },
			SessionMessages: func() []rt.DisplayMessage { t.Error("full projection called for a page"); return nil },
			SessionMessagesPage: func(offset, limit int) (rt.SessionMessagePage, error) {
				pages++
				if offset != 20 || limit != 5 {
					return rt.SessionMessagePage{}, fmt.Errorf("unexpected page %d/%d", offset, limit)
				}
				return rt.SessionMessagePage{Messages: []rt.DisplayMessage{{Content: "page"}}, NextOffset: 21, HasMore: true, Total: 100}, nil
			},
		},
	})
	response := rpc(t, h, "session.history", map[string]any{"offset": 20, "limit": 5})
	if response["subtype"] != "success" {
		t.Fatal(response)
	}
	page := response["response"].(map[string]any)
	if page["total"] != float64(100) || page["next_offset"] != float64(21) || page["has_more"] != true || pages != 1 {
		t.Fatal(page, pages)
	}
	if result := rpc(t, h, "session.history", map[string]any{"limit": 1001}); result["subtype"] != "error" || pages != 1 {
		t.Fatal("invalid page reached callback", result, pages)
	}
	h.finish(t)
}

type pendingReportBackend struct {
	*rt.Runtime
	owner protocol.RoleIdentity
}

func (b pendingReportBackend) BackgroundTasks(string) ([]rt.BackgroundTask, error) {
	return []rt.BackgroundTask{{Owner: b.owner, Status: "completed", Result: "private evidence"}}, nil
}

func TestSnapshotExplainsPendingRoleMismatch(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		scope := protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "reader", Revision: "new"}}
		if allowed {
			scope.ReportRevisions[0] = "old"
		}
		h := newHarnessWithBackend(t, func(context.Context, string, rt.RunHost) (string, error) { return "", nil }, Options{}, rt.ServiceGroups{
			Context:  rt.ContextServices{ContextSnapshot: func() rt.ContextSnapshot { return rt.ContextSnapshot{} }},
			Sessions: rt.SessionsServices{TaskRoleScope: func() protocol.TaskRoleScope { return scope }},
		}, func(r *rt.Runtime) Backend {
			return pendingReportBackend{r, protocol.RoleIdentity{ID: "reader", Revision: "old"}}
		})
		view := rpc(t, h, "context.snapshot", map[string]any{"include_background": true})["response"].(map[string]any)
		if (view["background_role_mismatch"] == true) == allowed || strings.Contains(fmt.Sprint(view), "private evidence") {
			t.Fatal(view)
		}
		h.finish(t)
	}
}

type catalogBackend struct{ Backend }

func (catalogBackend) Capabilities() rt.CapabilityManifest {
	return rt.CapabilityManifest{ModelCatalog: true, SessionDelete: true, ToolCatalog: true}
}
func (catalogBackend) ModelOptions() ([]rt.ModelOption, string) { return nil, "catalog-model" }
func (catalogBackend) ToolNames() []string                      { return []string{"inspect"} }

func TestDiscoveryUsesOnlyRequiredBackendMethods(t *testing.T) {
	h := newHarnessWithBackend(t, func(context.Context, string, rt.RunHost) (string, error) { return "", nil }, Options{}, rt.ServiceGroups{}, func(r *rt.Runtime) Backend { return catalogBackend{r} })
	defer h.finish(t)
	info := rpc(t, h, "server.info", nil)["response"].(map[string]any)
	methods := info["capabilities"].([]any)
	if !slices.Contains(methods, any("models.list")) || slices.Contains(methods, any("session.delete")) || fmt.Sprint(info["tools"]) != "[inspect]" {
		t.Errorf("wrong discovery %v", info)
	}
	if resp := rpc(t, h, "models.list", nil); resp["subtype"] != "success" || resp["response"].(map[string]any)["active"] != "catalog-model" {
		t.Error(resp)
	}
	if resp := rpc(t, h, "session.delete", map[string]any{"session_id": "other"}); resp["subtype"] != "error" {
		t.Error(resp)
	}
}

package headless

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"nekocode/internal/secrets"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	rt "nekocode/runtime"
)

type taskBackend struct {
	*rt.Runtime
	stopped chan string
}

func (b *taskBackend) CancelBackgroundTask(ctx context.Context, s, id string) error {
	b.stopped <- s + "/worker:" + id
	return nil
}
func TestTaskControlPagesAndCancellation(t *testing.T) {
	stopped := make(chan string, 2)
	h := newHarnessWithBackend(t, func(context.Context, string, rt.RunHost) (string, error) { return "done", nil }, Options{}, rt.ServiceGroups{
		Sessions: rt.SessionsServices{
			Subagents: func(session string) ([]rt.SubagentSummary, error) {
				return []rt.SubagentSummary{{ID: "same", SessionID: session, Profile: "reader", Status: "waiting_question", LatestAttempt: &rt.SubagentAttemptSummary{ID: "new", Result: "verified", TranscriptEnd: 8}}, {ID: "other", GroupID: "second", SessionID: session, Status: "completed"}}, nil
			},
			SubagentHistory: func(string, string, int, int) (rt.SubagentHistoryPage, error) { return rt.SubagentHistoryPage{}, nil },
		},
		Tools: rt.ToolsServices{
			ShellProcessPage: func(session, detail string, offset, limit int) (protocol.ShellProcessPage, error) {
				if session != "session-test" || detail != "" || offset != 0 || limit != 1 {
					t.Errorf("unexpected shell page request %q / %q @ %d + %d", session, detail, offset, limit)
				}
				return protocol.ShellProcessPage{Total: 1, Rows: []protocol.ShellProcess{{ID: "same", Command: "private", LogTail: "private", Status: "running"}}}, nil
			},
			StopShellProcess: func(s, id string) error { stopped <- s + "/shell:" + id; return nil },
		},
	}, func(r *rt.Runtime) Backend { return &taskBackend{r, stopped} })
	focus, _ := json.Marshal(rpc(t, h, "tasks.list", map[string]any{"kind": "worker", "attention_only": true}))
	if !strings.Contains(string(focus), `"attention":"waiting_question"`) || strings.Contains(string(focus), "worker:other") || strings.Contains(string(focus), `"next":"respond"`) {
		t.Fatal(string(focus))
	}
	filtered, _ := json.Marshal(rpc(t, h, "tasks.list", map[string]any{"kind": "worker", "group_id": "second"}))
	if !strings.Contains(string(filtered), `"group_review"`) || !strings.Contains(string(filtered), `"without_checks":1`) || !strings.Contains(string(filtered), "worker:other") || strings.Contains(string(filtered), "worker:same") {
		t.Fatal(string(filtered))
	}
	for _, kind := range []string{"worker", "shell"} {
		r := rpc(t, h, "tasks.list", map[string]any{"kind": kind, "limit": 1})
		raw, _ := json.Marshal(r)
		if !strings.Contains(string(raw), kind+":same") || strings.Contains(string(raw), "private") {
			t.Fatal(string(raw))
		}
		for _, session := range []string{"", "wrong", "session-test"} {
			answer := rpc(t, h, "tasks.cancel", map[string]any{"session_id": session, "task_id": kind + ":same"})
			if (answer["subtype"] == "success") != (session == "session-test") {
				t.Fatal(answer)
			}
		}
		if got := <-stopped; got != "session-test/"+kind+":same" {
			t.Fatal(got)
		}
	}
	h.finish(t)
}

func TestTaskDecisionsStayWithAttempt(t *testing.T) {
	rt1 := rt.New(rt.RunnerFunc(func(context.Context, string, rt.RunHost) (string, error) { return "", nil }), rt.ServiceGroups{Sessions: rt.SessionsServices{Subagents: func(string) ([]rt.SubagentSummary, error) {
		return []rt.SubagentSummary{{ID: "w", Status: "waiting_approval", LatestAttempt: &rt.SubagentAttemptSummary{ID: "new", TranscriptEnd: 7, Result: "confirmed"}}}, nil
	}}})
	defer testutil.Cleanup(t, rt1.Close)
	s := &server{backend: rt1, sessionID: "s", pending: map[string]pendingRequest{"old-id": {taskID: "w", attemptID: "old"}, "new-id": {taskID: "w", attemptID: "new"}}}
	for range 2 {
		page, err := s.taskPage(s.taskMethods(s.manifest()), "worker", "", false, 0, 1)
		if err != nil {
			t.Fatal(err)
		}
		rows := page.(map[string]any)["items"].([]taskRow)
		if len(rows) != 1 || len(rows[0].Requests) != 1 || rows[0].Requests[0] != "new-id" || rows[0].EvidenceEnd != 7 || rows[0].Next != "respond" {
			t.Fatal(rows)
		}
	}
}

func TestPendingDecisionRedactsBeforePreview(t *testing.T) {
	const secret = "fixture-pending-key-397492"
	secrets.Register(secret)
	s := &server{pending: map[string]pendingRequest{"one": {label: strings.Repeat("a", 150) + secret}}}
	got := s.pendingDecisions()[0].Label
	if strings.Contains(got, "fixture-") || len(got) > 160 {
		t.Fatal("unredacted or oversized pending decision")
	}
}

func TestTaskDiscoveryDoesNotRequireHistoryOrMutations(t *testing.T) {
	services := rt.ServiceGroups{Sessions: rt.SessionsServices{Subagents: func(session string) ([]rt.SubagentSummary, error) {
		return []rt.SubagentSummary{{ID: "visible", SessionID: session, Status: "completed"}}, nil
	}}}
	h := newHarnessWithBackend(t, func(context.Context, string, rt.RunHost) (string, error) { return "", nil }, Options{}, services, func(r *rt.Runtime) Backend {
		return struct {
			Backend
			taskListOnly
		}{r, r}
	})
	defer h.finish(t)
	if got := rpc(t, h, "tasks.list", map[string]any{"kind": "worker"}); got["subtype"] != "success" || !strings.Contains(fmt.Sprint(got), "worker:visible") {
		t.Fatal(got)
	}
	for _, method := range []string{"tasks.cancel", "tasks.list"} {
		got := rpc(t, h, method, map[string]any{"session_id": "session-test", "task_id": "worker:visible", "kind": "shell"})
		if got["subtype"] != "error" {
			t.Fatal(got)
		}
	}
}

type taskListOnly interface {
	Capabilities() rt.CapabilityManifest
	TaskControlScope() protocol.TaskRoleScope
	Subagents(rt.SubagentFilter) (rt.SubagentPage, error)
}

func TestShellOnlyCapabilities(t *testing.T) {
	stopped := make(chan string, 1)
	services := rt.ServiceGroups{Tools: rt.ToolsServices{
		ShellProcessPage: func(string, string, int, int) (protocol.ShellProcessPage, error) {
			return protocol.ShellProcessPage{Total: 1, Rows: []protocol.ShellProcess{{ID: "only"}}}, nil
		},
		StopShellProcess: func(session, id string) error { stopped <- session + "/" + id; return nil },
	}}
	h := newHarnessWithServices(t, func(context.Context, string, rt.RunHost) (string, error) { return "", nil }, Options{}, services)
	defer h.finish(t)
	if got := rpc(t, h, "tasks.list", map[string]any{"kind": "shell"}); got["subtype"] != "success" || !strings.Contains(fmt.Sprint(got), "shell:only") {
		t.Fatal(got)
	}
	if got := rpc(t, h, "tasks.list", map[string]any{"kind": "worker"}); got["subtype"] != "error" {
		t.Fatal(got)
	}
	for _, tc := range []struct{ session, id, want string }{
		{"wrong", "shell:only", "error"},
		{"session-test", "worker:only", "error"},
		{"session-test", "shell:only", "success"},
	} {
		if got := rpc(t, h, "tasks.cancel", map[string]any{"session_id": tc.session, "task_id": tc.id}); got["subtype"] != tc.want {
			t.Fatal(got)
		}
	}
	select {
	case got := <-stopped:
		if got != "session-test/only" {
			t.Fatal(got)
		}
	default:
		t.Fatal("stop was not called")
	}
}

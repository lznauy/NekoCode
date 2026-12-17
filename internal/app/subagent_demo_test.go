package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/internal/config"
	"nekocode/internal/testutil"
	"nekocode/internal/worktree"
	"nekocode/protocol"
	"nekocode/session"
	"nekocode/tools/taskbridge"
)

// Use the shipped role and standard Bot wiring, not a hand-wired Engine.
// Only the model is scripted; filesystem tools and completion handling are real.
func TestSubagentDemoEndToEnd(t *testing.T) {
	t.Run("default_skills", func(t *testing.T) {
		runSubagentDemo(t, "reviewer", nil)
	})
	t.Run("independent_role_package", func(t *testing.T) { runSubagentDemo(t, "project/reviewer", nil) })
	t.Run("alias_and_duplicate_skills", func(t *testing.T) {
		runSubagentDemo(t, "reviewer", []string{"builtin/check", "builtin/check"})
	})
}

func runSubagentDemo(t *testing.T, profile string, skills []string) {
	t.Helper()
	fixture, err := filepath.Abs("../../examples/subagent-demo")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("HOME", filepath.Join(root, "home"))
	expectedID, expectedSkill := "project/reviewer", "builtin/check"
	var scopedMCP *roleTestMCP
	if profile == "project/reviewer" {
		expectedID, expectedSkill = profile, "builtin/check"
		scopedMCP = serveRoleTestMCP(t)
		writeRoleFixture(t, filepath.Join(root, ".nekocode", ".mcp.json"), fmt.Sprintf(`{"mcpServers":{"manual":{"url":%q}}}`, scopedMCP.url))
		writeRoleFixture(t, filepath.Join(root, ".nekocode", "roles", "reviewer", "role.yaml"), "schema_version: 2\nid: reviewer\ninstructions: 只读代码审查\ntools: [builtin/read, builtin/grep, builtin/glob]\nskills: [{use: builtin/check, load: always}]\nmcp: [{use: project/manual, tools: [lookup]}]\n")
	} else {
		data, err := os.ReadFile(filepath.Join(fixture, "reviewer", "role.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		writeRoleFixture(t, filepath.Join(root, ".nekocode", "roles", "reviewer", "role.yaml"), string(data))
	}
	path := filepath.Join(root, "sample.go")
	const source = "package sample\n\nconst Answer = 42\n"
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			http.Error(w, "invalid request", 400)
			return
		}
		messages, _ := json.Marshal(request.Messages)
		contains := func(want string) {
			if !strings.Contains(string(messages), want) {
				t.Errorf("request %d missing %q", calls.Load(), want)
			}
		}
		tool := func(index int, id, name string, args any) map[string]any {
			data, _ := json.Marshal(args)
			return map[string]any{"index": index, "id": id, "type": "function", "function": map[string]any{"name": name, "arguments": string(data)}}
		}
		var delta map[string]any
		finish := "tool_calls"
		switch calls.Add(1) {
		case 1:
			delta = map[string]any{"tool_calls": []any{tool(0, "catalog", "agent_profiles", map[string]any{})}}
		case 2:
			contains(expectedID)
			args := map[string]any{"profile": profile, "prompt": "Read and review " + path}
			if skills != nil {
				args["skills"] = skills
			}
			delta = map[string]any{"tool_calls": []any{tool(0, "delegate", "task", args)}}
		case 3:
			contains("只读代码审查")
			contains("Skill: " + expectedSkill)
			for _, entry := range request.Tools {
				switch entry.Function.Name {
				case "read", "grep", "glob", "nekocode_submit_result":
				case "capability":
					if scopedMCP == nil {
						t.Error("unexpected MCP proxy")
					}
				default:
					t.Errorf("unexpected subagent tool: %s", entry.Function.Name)
				}
			}
			calls := []any{
				tool(0, "read-source", "read", map[string]any{"path": path, "startLine": 1, "endLine": 3}),
				tool(1, "denied-shell", "shell", map[string]any{"command": "echo unexpected-shell"}),
			}
			wantTools := 4
			if scopedMCP != nil {
				wantTools++
				contains("project/manual")
				for i, method := range []string{"lookup", "hidden"} {
					calls = append(calls, tool(i+2, "mcp-"+method, "capability", map[string]any{"action": "call", "server": "project/manual", "tool": method}))
				}
			}
			if len(request.Tools) != wantTools {
				t.Errorf("subagent tool count=%d, want %d", len(request.Tools), wantTools)
			}
			delta = map[string]any{"tool_calls": calls}
		case 4:
			contains("Answer = 42")
			if scopedMCP != nil {
				contains("handbook")
				if got := scopedMCP.methodCalls.Load(); got != 1 {
					t.Errorf("remote method calls=%d, want 1", got)
				}
			}
			contains("disabled by sub-agent profile")
			delta = map[string]any{"tool_calls": []any{tool(0, "handoff", "nekocode_submit_result", map[string]any{
				"outcome": "complete", "summary": "Read sample.go: Answer = 42; no code changes.",
				"evidence": []string{"sample.go:3 defines Answer = 42"}, "files": []string{path},
				"verification_checks": []any{map[string]any{"name": "test", "status": "blocked", "evidence": "Read the file; shell was blocked; no tests executed by the subagent."}},
			})}}
		case 5:
			contains("Read sample.go: Answer = 42")
			contains("shell was blocked")
			text := string(messages)
			start := strings.Index(text, "[Subagent ID: ")
			if start < 0 {
				t.Error("task result did not expose its resumable ID")
				http.Error(w, "missing task ID", 500)
				return
			}
			text = text[start+len("[Subagent ID: "):]
			id, _, _ := strings.Cut(text, "]")
			delta = map[string]any{"tool_calls": []any{tool(0, "resume", "task", map[string]any{
				"resume_id": id, "prompt": "Recheck your earlier conclusion without re-reading the file.",
			})}}
		case 6:
			contains("Read and review")
			contains("Answer = 42")
			contains("Recheck your earlier conclusion")
			contains("Skill: " + expectedSkill)
			delta = map[string]any{"tool_calls": []any{tool(0, "resumed-handoff", "nekocode_submit_result", map[string]any{
				"outcome": "complete", "summary": "Rechecked earlier evidence: Answer = 42.", "evidence": []string{"Previous read result"},
			})}}
		case 7:
			contains("Rechecked earlier evidence")
			finish = "stop"
			delta = map[string]any{"content": "Demo complete: Answer = 42; read-only delegation verified."}
		default:
			t.Error("unexpected extra model request")
			finish = "stop"
			delta = map[string]any{"content": "Unexpected model request."}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, choice := range []any{map[string]any{"index": 0, "delta": delta}, map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}} {
			data, _ := json.Marshal(map[string]any{"id": "demo", "object": "chat.completion.chunk", "choices": []any{choice}})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	if err := config.Save(config.Config{Active: "openai/demo", Providers: []config.ProviderConfig{{Name: "openai", APIKey: "local-test-only", BaseURL: server.URL + "/v1", Protocol: "openai", Models: []config.ModelDefinition{{Name: "demo", Model: "demo"}}}}}); err != nil {
		t.Fatal(err)
	}
	b, err := New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := b.ext.AgentProfile(expectedID); err != nil {
		t.Fatal(err)
	}
	b.SetFullAccess(true)
	host := &subagentDemoHost{}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	out, err := b.Run(ctx, "Use agent_profiles, then delegate a read-only review of "+path, nil, host)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 7 || !strings.Contains(out, "Demo complete") {
		t.Fatalf("calls=%d output=%q", calls.Load(), out)
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	var id string
	var starts int
	var read, blocked, ended bool
	for _, event := range host.events {
		switch event.Action {
		case protocol.StepActionSubAgentStart:
			if event.SubAgentStatus == "queued" {
				continue
			}
			starts++
			if id != "" && id != event.SubAgentID {
				t.Error("resume changed durable subagent identity")
			}
			if event.SubAgentProfile != expectedID {
				t.Errorf("unresolved profile in start event: %+v", event)
			}
			if len(event.SubAgentSkills) != 1 || event.SubAgentSkills[0] != expectedSkill {
				t.Errorf("resolved skills = %v, want [check]", event.SubAgentSkills)
			}
			id = event.SubAgentID
		case protocol.StepActionExecuteTool:
			if event.ToolName == "read" && event.SubAgentID == id && id != "" && !event.IsError && strings.Contains(event.Output, "Answer = 42") {
				read = true
			}
		case protocol.StepActionToolBlocked:
			if event.ToolName == "shell" && event.SubAgentID == id && id != "" {
				blocked = true
			}
		case protocol.StepActionSubAgentEnd:
			ended = event.SubAgentID == id && id != ""
		}
	}
	if starts != 2 || id == "" || !read || !blocked || !ended {
		t.Fatalf("lifecycle: id=%q read=%v blocked=%v ended=%v", id, read, blocked, ended)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != source {
		t.Fatal("demo source changed", err)
	}
	metadata, err := session.ReadSubagentMetadata(b.sessions.store.CurrentID(), id)
	if err != nil || metadata.RunCount != 2 || metadata.Status != "completed" {
		t.Fatalf("resumed metadata=%+v err=%v", metadata, err)
	}
	t.Log("PASS: manifest → task → real read + blocked shell → handoff → resume with saved context and skills → parent result")
}

type subagentDemoHost struct {
	mu     sync.Mutex
	events []protocol.StepEvent
}

func (*subagentDemoHost) Text(string)               {}
func (*subagentDemoHost) Reason(string)             {}
func (*subagentDemoHost) Phase(string)              {}
func (*subagentDemoHost) Todos([]protocol.TodoItem) {}
func (*subagentDemoHost) Confirm(protocol.ConfirmRequest) protocol.ConfirmReply {
	return protocol.Deny()
}
func (*subagentDemoHost) Ask(protocol.QuestionRequest) protocol.QuestionReply {
	return protocol.QuestionReply{}
}
func (h *subagentDemoHost) Step(ev protocol.StepEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, ev)
}

func TestSubagentResumeCannotChangeSavedProfile(t *testing.T) {
	b := newPersistTestBot(t)
	child, err := session.OpenSubagent(b.sessions.store.CurrentID(), "saved-explore", b.cwd, false)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, child.Close)
	if err := child.Begin("builtin/explore", "inspect", nil); err != nil {
		t.Fatal(err)
	}
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", "done"); err != nil {
		t.Fatal(err)
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	tool, err := b.toolbox.Registry.Get("task")
	if err != nil {
		t.Fatal(err)
	}
	_, err = tool.Execute(t.Context(), map[string]any{"resume_id": "saved-explore", "profile": "coder", "prompt": "continue"})
	if err == nil || !strings.Contains(err.Error(), "cannot change subagent profile") {
		t.Fatalf("profile change accepted: %v", err)
	}
	_, err = tool.Execute(t.Context(), map[string]any{"resume_id": "saved-explore", "prompt": "continue"})
	if err == nil || !strings.Contains(err.Error(), "no saved worker binding") {
		t.Fatalf("legacy private history was accepted for an unverified worker: %v", err)
	}
	page, err := session.ReadSynchronousSubagentResult(t.Context(), b.sessions.store.CurrentID(), taskbridge.ResultQuery{ID: "saved-explore", Limit: 50})
	if err != nil || page.Content != "done" {
		t.Fatalf("legacy published result lost: %+v, %v", page, err)
	}
	metadata, err := session.ReadSubagentMetadata(b.sessions.store.CurrentID(), "saved-explore")
	if err != nil {
		t.Fatal(err)
	}
	if metadata.Profile != "builtin/explore" || metadata.RunCount != 1 || metadata.Status != "completed" {
		t.Fatalf("rejected resume mutated saved task: %+v", metadata)
	}
}

func TestSubagentResumeExplainsTaskIdentity(t *testing.T) {
	b := newPersistTestBot(t)
	tool, err := b.toolbox.Registry.Get("task")
	if err != nil {
		t.Fatal(err)
	}
	_, err = tool.Execute(t.Context(), map[string]any{"resume_id": "attempt-id-not-task-id", "prompt": "continue"})
	if err == nil || !strings.Contains(err.Error(), "items[].id") || !strings.Contains(err.Error(), "latest_attempt.id") {
		t.Fatalf("missing actionable task identity error: %v", err)
	}
}

func newWorktreeTestBot(t *testing.T) *Bot {
	t.Helper()
	root := t.TempDir()
	t.Chdir(root)
	b := newPersistTestBot(t)
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-qm", "test"}} {
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	return b
}

func TestForegroundWorktreeRejectedResumeKeepsPreviousAttempt(t *testing.T) {
	b := newWorktreeTestBot(t)
	root := b.cwd
	parent, id := b.sessions.store.CurrentID(), "worktree-task"
	lease, err := worktree.Acquire(parent, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lease.Open(t.Context(), root, id, false); err != nil {
		t.Fatal(err)
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	child, err := session.OpenSubagent(parent, id, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, child.Close)
	if err := child.SetIsolation("worktree"); err != nil {
		t.Fatal(err)
	}
	if err := child.SetWorkspaceKind("head"); err != nil {
		t.Fatal(err)
	}
	// A previous attempt's baseline disagrees with the worktree manifest.
	if err := child.SetWorkspaceBaseline(strings.Repeat("a", 40), ""); err != nil {
		t.Fatal(err)
	}
	if err := child.Begin("builtin/explore", "initial review", nil); err != nil {
		t.Fatal(err)
	}
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", "previous result"); err != nil {
		t.Fatal(err)
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	tool, err := b.toolbox.Registry.Get("task")
	if err != nil {
		t.Fatal(err)
	}
	_, err = tool.Execute(t.Context(), map[string]any{"resume_id": id, "prompt": "follow up"})
	if err == nil || !strings.Contains(err.Error(), "cannot change workspace baseline") {
		t.Fatalf("unexpected resume error: %v", err)
	}
	info, err := session.ReadSubagentMetadata(parent, id)
	if err != nil || info.RunCount != 1 || info.Status != "completed" || info.Result != "previous result" {
		t.Fatalf("rejected resume replaced successful attempt: %+v, %v", info, err)
	}
}

func TestForegroundInvalidSkillDoesNotCreateWorktree(t *testing.T) {
	b := newWorktreeTestBot(t)
	tool, err := b.toolbox.Registry.Get("task")
	if err != nil {
		t.Fatal(err)
	}
	_, err = tool.Execute(t.Context(), map[string]any{"profile": "explore", "prompt": "review", "isolation": "worktree", "skills": []string{"unknown-workflow"}})
	if err == nil || !strings.Contains(err.Error(), "delegated skill") {
		t.Fatalf("unexpected error: %v", err)
	}
	items, err := worktree.List(b.sessions.store.CurrentID())
	if err != nil || len(items) != 0 {
		t.Fatalf("invalid request retained checkout: %+v, err=%v", items, err)
	}
}

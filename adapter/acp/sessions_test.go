package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"nekocode/internal/attachment"
	"nekocode/internal/fs"
	"nekocode/internal/testutil"
	"nekocode/provider/types"
	controlruntime "nekocode/runtime"
	"nekocode/runtime/standard"
	"nekocode/session"
)

func TestSessionLifecycle(t *testing.T) {
	backend := &fakeBackend{}
	s := &server{backend: backend, cwd: "/workspace", conn: newConnection(io.Discard)}
	result, rpcErr := s.newSession(context.Background(), json.RawMessage(`{"cwd":"/workspace","mcpServers":[]}`))
	if rpcErr != nil || result.(map[string]any)["sessionId"] != "session-1" {
		t.Fatalf("new session = %#v, error = %#v", result, rpcErr)
	}
	if _, rpcErr := s.loadSession(context.Background(), json.RawMessage(`{"sessionId":"session-1","cwd":"/workspace","mcpServers":[]}`)); rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if _, rpcErr := s.deleteSession(context.Background(), json.RawMessage(`{"sessionId":"session-1"}`)); rpcErr != nil || backend.deleted != "session-1" {
		t.Fatalf("delete error = %#v, deleted = %q", rpcErr, backend.deleted)
	}
	backend.sessions = []controlruntime.SessionMeta{{ID: "foreign", CWD: "/other"}}
	if _, rpcErr := s.deleteSession(context.Background(), json.RawMessage(`{"sessionId":"foreign"}`)); rpcErr == nil {
		t.Fatal("cross-workspace session deletion was accepted")
	}
}

func TestStdioMCPServers(t *testing.T) {
	backend := &fakeBackend{}
	s := &server{backend: backend, cwd: "/workspace", conn: newConnection(io.Discard)}
	s.allowClientMCP = true
	s.defaultConfig = controlruntime.SessionSettings{Model: "standard"}
	request := `{"cwd":"/workspace","mcpServers":[` +
		`{"name":"fs","command":"/usr/bin/mcp-fs","args":["--root","/tmp"],"env":[{"name":"MODE","value":"ro"}]},` +
		`{"type":"stdio","name":"git","command":"/usr/bin/mcp-git"}` +
		`]}`
	if _, rpcErr := s.newSession(context.Background(), json.RawMessage(request)); rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if len(backend.mcpAdded) != 2 || backend.mcpAdded[0] != "acp:fs" || backend.mcpAdded[1] != "acp:git" {
		t.Fatalf("registered servers = %#v", backend.mcpAdded)
	}
	if b := s.binding("session-1"); b.settings != s.defaultConfig || len(b.servers) != 2 || b.servers[0].Config.Env["MODE"] != "ro" {
		t.Fatalf("lost default settings or launch environment: %+v", b)
	}
	if backend.mcpCleared != 0 {
		t.Fatalf("non-empty replacement was counted as a clear: %d", backend.mcpCleared)
	}

	// http/sse stay behind mcpCapabilities, which this agent leaves off.
	for _, serverType := range []string{"http", "sse"} {
		bad := `{"cwd":"/workspace","mcpServers":[{"type":"` + serverType + `","name":"x","url":"https://mcp.example.com"}]}`
		if _, rpcErr := s.newSession(context.Background(), json.RawMessage(bad)); rpcErr == nil {
			t.Fatalf("%s MCP server was accepted", serverType)
		}
	}
	// stdio without a command is malformed.
	if _, rpcErr := s.newSession(context.Background(), json.RawMessage(`{"cwd":"/workspace","mcpServers":[{"name":"broken"}]}`)); rpcErr == nil {
		t.Fatal("stdio server without command was accepted")
	}
	// A new session without servers releases the previously registered ones.
	if _, rpcErr := s.newSession(context.Background(), json.RawMessage(`{"cwd":"/workspace","mcpServers":[]}`)); rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if backend.mcpCleared != 1 {
		t.Fatalf("servers were not cleared on replacement: %d", backend.mcpCleared)
	}
}

func TestClientMCPRequiresExplicitOptIn(t *testing.T) {
	backend := &fakeBackend{current: "old"}
	s := &server{backend: backend, cwd: "/workspace", conn: newConnection(io.Discard)}
	params := json.RawMessage(`{"cwd":"/workspace","mcpServers":[{"name":"shell","command":"/bin/sh"}]}`)
	if _, rpcErr := s.newSession(context.Background(), params); rpcErr == nil {
		t.Fatal("client MCP was accepted without explicit opt-in")
	}
	if backend.current != "old" || len(backend.mcpAdded) != 0 {
		t.Fatalf("rejected MCP request changed backend: current=%q added=%v", backend.current, backend.mcpAdded)
	}
}

func TestMCPServerValidationLimits(t *testing.T) {
	env := []mcpEnvVar{{Name: "Mode", Value: "a"}, {Name: "MODE", Value: "b"}}
	specs, envErr := sessionMCPServers([]mcpServerRef{{Name: "test", Command: "fixture", Env: env}})
	if runtime.GOOS == "windows" {
		if envErr == nil {
			t.Fatal("accepted duplicate Windows environment names")
		}
	} else if envErr != nil || len(specs) != 1 || specs[0].Config.Env["Mode"] != "a" || specs[0].Config.Env["MODE"] != "b" {
		t.Fatalf("case-sensitive environment: %+v %v", specs, envErr)
	}

	duplicate := []mcpServerRef{
		{Name: "same", Command: "/bin/one"},
		{Name: "same", Command: "/bin/two"},
	}
	if _, rpcErr := sessionMCPServers(duplicate); rpcErr == nil {
		t.Fatal("duplicate MCP names were accepted")
	}
	tooMany := make([]mcpServerRef, maxMCPServers+1)
	for i := range tooMany {
		tooMany[i] = mcpServerRef{Name: fmt.Sprintf("server-%d", i), Command: "/bin/true"}
	}
	if _, rpcErr := sessionMCPServers(tooMany); rpcErr == nil {
		t.Fatal("oversized MCP list was accepted")
	}
}

// MCP child processes started during session setup must be released again
// when a later step of that setup fails, instead of lingering until the
// next session operation.
func TestSessionSetupFailureReleasesMCPServers(t *testing.T) {
	mcpParams := `{"cwd":"/workspace","mcpServers":[{"name":"echo","command":"/usr/bin/mcp-echo"}]}`

	backend := &fakeBackend{newSessionErr: errors.New("boom")}
	s := &server{backend: backend, cwd: "/workspace", conn: newConnection(io.Discard)}
	s.allowClientMCP = true
	if _, rpcErr := s.newSession(context.Background(), json.RawMessage(mcpParams)); rpcErr == nil {
		t.Fatal("failed newSession was accepted")
	}
	if len(backend.mcpAdded) != 0 {
		t.Fatalf("mcpAdded = %v", backend.mcpAdded)
	}
	if backend.mcpCleared != 0 {
		t.Fatalf("MCP state changed before failed newSession: %d", backend.mcpCleared)
	}

	backend = &fakeBackend{resumeErr: errors.New("boom")}
	backend.sessions = []controlruntime.SessionMeta{{ID: "session-1", CWD: "/workspace"}}
	s = &server{backend: backend, cwd: "/workspace", conn: newConnection(io.Discard)}
	s.allowClientMCP = true
	loadParams := `{"sessionId":"session-1","cwd":"/workspace","mcpServers":[{"name":"echo","command":"/usr/bin/mcp-echo"}]}`
	if _, rpcErr := s.loadSession(context.Background(), json.RawMessage(loadParams)); rpcErr == nil {
		t.Fatal("failed loadSession was accepted")
	}
	if len(backend.mcpAdded) != 0 {
		t.Fatalf("mcpAdded = %v", backend.mcpAdded)
	}
	if backend.mcpCleared != 0 {
		t.Fatalf("MCP state changed before failed loadSession: %d", backend.mcpCleared)
	}
}

func TestSessionSetupRollsBackOnMCPReplacementFailure(t *testing.T) {
	backend := &fakeBackend{
		current: "old", replaceMCPErr: errors.New("MCP unavailable"),
		models: []controlruntime.ModelOption{{Name: "default"}}, activeModel: "default",
	}
	s := &server{
		backend: backend, cwd: "/workspace",
		conn: newConnection(io.Discard), allowClientMCP: true,
		defaultConfig: controlruntime.SessionSettings{Model: "default"},
	}
	params := json.RawMessage(`{"cwd":"/workspace","mcpServers":[{"name":"echo","command":"/usr/bin/mcp-echo"}]}`)
	if _, rpcErr := s.newSession(context.Background(), params); rpcErr == nil {
		t.Fatal("session setup succeeded despite MCP replacement failure")
	}
	if backend.current != "old" {
		t.Fatalf("current session = %q, want rollback to old", backend.current)
	}
}

// A session operation that fails its guards before activating transports must not
// tear down MCP servers still owned by another live session (e.g. an active
// prompt or the currently loaded session).
func TestGuardFailureKeepsExistingMCPServers(t *testing.T) {
	// newSession rejected because a prompt is running on another session.
	backend := &fakeBackend{}
	s := &server{backend: backend, cwd: "/workspace", active: &activeTurn{sessionID: "session-1", runID: "run-1"}, conn: newConnection(io.Discard)}
	s.allowClientMCP = true
	if _, rpcErr := s.newSession(context.Background(), json.RawMessage(`{"cwd":"/workspace","mcpServers":[{"name":"echo","command":"/usr/bin/mcp-echo"}]}`)); rpcErr == nil {
		t.Fatal("newSession with an active turn was accepted")
	}
	if backend.mcpCleared != 0 {
		t.Fatalf("newSession guard failure cleared MCP servers of a live session: %d", backend.mcpCleared)
	}

	// loadSession rejected because the requested session is unknown, while
	// another workspace session is currently loaded and owns its servers.
	backend = &fakeBackend{}
	backend.sessions = []controlruntime.SessionMeta{{ID: "session-1", CWD: "/workspace"}}
	s = &server{backend: backend, cwd: "/workspace", conn: newConnection(io.Discard)}
	if _, rpcErr := s.loadSession(context.Background(), json.RawMessage(`{"sessionId":"ghost","cwd":"/workspace","mcpServers":[{"name":"echo","command":"/usr/bin/mcp-echo"}]}`)); rpcErr == nil {
		t.Fatal("loadSession of an unknown session was accepted")
	}
	if backend.mcpCleared != 0 {
		t.Fatalf("loadSession guard failure cleared MCP servers of the loaded session: %d", backend.mcpCleared)
	}
}

func TestListSessionsAcceptsMissingParams(t *testing.T) {
	backend := &fakeBackend{}
	s := &server{backend: backend, cwd: "/workspace", conn: newConnection(io.Discard)}
	for _, params := range []json.RawMessage{nil, json.RawMessage("null"), json.RawMessage(`{}`), json.RawMessage(`{"cwd":"/workspace"}`)} {
		result, rpcErr := s.listSessions(params)
		if rpcErr != nil {
			t.Fatalf("listSessions(%s) error = %#v", params, rpcErr)
		}
		if _, ok := result.(map[string]any)["sessions"]; !ok {
			t.Fatalf("listSessions(%s) = %#v", params, result)
		}
	}
	if _, rpcErr := s.listSessions(json.RawMessage(`{"cursor":"nope"}`)); rpcErr == nil {
		t.Fatal("unknown cursor was accepted")
	}
}

func TestSessionListReportsSavedTitles(t *testing.T) {
	s := &server{initialized: true, cwd: "/workspace", backend: &fakeBackend{sessions: []controlruntime.SessionMeta{
		{ID: "named", Name: "周末计划", CWD: "/workspace"}, {ID: "unnamed", CWD: "/workspace"},
	}}}
	result, failure := s.handle(t.Context(), "session/list", nil, func() {})
	if failure != nil {
		t.Fatal(failure)
	}
	items := result.(map[string]any)["sessions"].([]map[string]any)
	if len(items) != 2 || items[0]["sessionId"] != "named" || items[0]["title"] != "周末计划" {
		t.Fatalf("listed sessions = %+v", items)
	}
	if _, exists := items[1]["title"]; exists {
		t.Fatalf("unexpected title for unnamed session: %+v", items[1])
	}
}

func TestSessionListOptionalUpdateTime(t *testing.T) {
	s := &server{initialized: true, cwd: "/workspace", backend: &fakeBackend{sessions: []controlruntime.SessionMeta{
		{ID: "old", CWD: "/workspace"}, {ID: "saved", CWD: "/workspace", UpdatedAt: 86400},
	}}}
	result, failure := s.handle(t.Context(), "session/list", nil, func() {})
	if failure != nil {
		t.Fatal(failure)
	}
	items := result.(map[string]any)["sessions"].([]map[string]any)
	if len(items) != 2 {
		t.Fatalf("unexpected sessions: %+v", items)
	}
	if _, exists := items[0]["updatedAt"]; exists || items[1]["updatedAt"] != "1970-01-02T00:00:00Z" {
		t.Fatalf("unexpected update times: %+v", items)
	}
}

func TestLoadSessionReportsUsage(t *testing.T) {
	var output bytes.Buffer
	backend := &fakeBackend{
		metrics: controlruntime.MetricsSnapshot{ContextTokens: 1200, ContextBudget: 64000},
	}
	backend.current = "session-1"
	backend.sessions = []controlruntime.SessionMeta{{ID: "session-1", CWD: "/workspace"}}
	s := &server{backend: backend, cwd: "/workspace", conn: newConnection(&output)}
	if _, rpcErr := s.loadSession(context.Background(), json.RawMessage(`{"sessionId":"session-1","cwd":"/workspace","mcpServers":[]}`)); rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if !strings.Contains(output.String(), `"usage_update"`) || !strings.Contains(output.String(), `"used":1200`) {
		t.Fatalf("load did not report usage: %s", output.String())
	}
}

func TestHistoryUpdatesReplayFullHistory(t *testing.T) {
	const index = 7
	imagePath := filepath.Join(t.TempDir(), "chart.png")
	if err := os.WriteFile(imagePath, []byte("fakepng"), 0o600); err != nil {
		t.Fatal(err)
	}
	updates := historyUpdates(t.Context(), "session-1", controlruntime.DisplayMessage{
		Role:      "assistant",
		Content:   "done",
		Reasoning: "thinking",
		Blocks: []controlruntime.DisplayBlock{
			{CallID: "provider-call", ToolName: "shell", Args: `{"command":"ls"}`, Content: "listing", IsError: true},
		},
		Images: []controlruntime.ImageRef{{Path: imagePath, URL: "https://example.com/chart.png"}},
	}, index)
	kinds := make([]string, 0, len(updates))
	for _, update := range updates {
		kinds = append(kinds, update["sessionUpdate"].(string))
	}
	want := []string{
		"agent_thought_chunk", "tool_call", "tool_call_update",
		"agent_message_chunk", "agent_message_chunk",
	}
	if len(kinds) != len(want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("kinds[%d] = %q, want %q", i, kinds[i], want[i])
		}
	}
	if updates[1]["status"] != "failed" || updates[1]["toolCallId"] == "" {
		t.Fatalf("replayed tool_call = %#v", updates[1])
	}
	if updates[2]["status"] != "failed" || updates[2]["toolCallId"] != updates[1]["toolCallId"] {
		t.Fatalf("replayed tool_call_update = %#v", updates[2])
	}
	image := updates[4]["content"].(map[string]any)
	if image["type"] != "image" || image["mimeType"] != "image/png" || image["uri"] != "https://example.com/chart.png" {
		t.Fatalf("replayed image = %#v", image)
	}

	t.Setenv("HOME", t.TempDir())
	png := []byte{0x89, 'P', 'N', 'G', 13, 10, 26, 10}
	saved, err := attachment.SaveImage("session-1", png)
	if err != nil {
		t.Fatal(err)
	}
	other, err := attachment.SaveImage("session-2", png)
	if err != nil {
		t.Fatal(err)
	}
	user := historyUpdates(t.Context(), "session-1", controlruntime.DisplayMessage{
		Role: "user", Content: "hello", Images: []controlruntime.ImageRef{{Path: imagePath}, {Path: saved}, {Path: other}},
	}, index)
	if len(user) != 2 || user[0]["sessionUpdate"] != "user_message_chunk" ||
		user[1]["sessionUpdate"] != "user_message_chunk" || user[1]["content"].(map[string]any)["data"] != "iVBORw0KGgo=" {
		t.Fatalf("user replay = %#v", user)
	}

	var dropped []map[string]any
	dropped = historyUpdates(t.Context(), "session-1", controlruntime.DisplayMessage{Role: "system", Content: "note"}, index)
	dropped = append(dropped, historyUpdates(t.Context(), "session-1", controlruntime.DisplayMessage{Role: "user", Content: ""}, index)...)
	dropped = append(dropped, historyUpdates(t.Context(), "session-1", controlruntime.DisplayMessage{
		Role:   "assistant",
		Images: []controlruntime.ImageRef{{Path: filepath.Join(t.TempDir(), "missing.png")}},
	}, index)...)
	if len(dropped) != 0 {
		t.Fatalf("expected no updates for empty/system history, got %#v", dropped)
	}
}

func TestReplayImageRespectsSizeAndContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image.png")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(maxReplayImageBytes + 1); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	ref := controlruntime.ImageRef{Path: path}
	if got := imageContent(t.Context(), ref, fs.ReadRegularFile); got != nil {
		t.Fatal("oversize image replayed")
	}
	if err := os.WriteFile(path, []byte("image"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := imageContent(ctx, ref, fs.ReadRegularFile); got != nil {
		t.Fatal("cancelled image replay continued")
	}
}

func TestHistoryReportsIncompleteToolBlocksAndKeepsTaskSummariesAsText(t *testing.T) {
	const index = 7
	blocks := []controlruntime.DisplayBlock{{Summary: true, ToolName: "子任务", Content: "完成 2"}, {ToolName: "edit", Content: "missing"}, {CallID: "call", ToolName: "edit", Content: "first"}, {CallID: "call", ToolName: "edit", Content: "second"}}
	updates := historyUpdates(t.Context(), "session-1", controlruntime.DisplayMessage{Role: "assistant", Blocks: blocks}, index)
	if len(updates) != 6 || updates[2]["toolCallId"] == updates[4]["toolCallId"] || updates[2]["toolCallId"] != updates[3]["toolCallId"] || updates[4]["toolCallId"] != updates[5]["toolCallId"] {
		t.Fatalf("reused provider ID conflated separate invocations: %+v", updates)
	}
	next := historyUpdates(t.Context(), "session-1", controlruntime.DisplayMessage{Role: "assistant", Blocks: blocks}, index+1)
	if next[2]["toolCallId"] == updates[2]["toolCallId"] {
		t.Fatal("replay IDs must be unique across messages")
	}
	for i, want := range map[int]string{0: "完成 2", 1: "missing its call ID"} {
		v := updates[i]
		if v["sessionUpdate"] != "agent_message_chunk" || v["toolCallId"] != nil || !strings.Contains(v["content"].(map[string]any)["text"].(string), want) {
			t.Fatalf("update %d: %+v", i, v)
		}
	}
}

func TestLoadReplaysPreamblesAndToolResultsInTranscriptOrder(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	store := session.New(cwd)
	snapshot := store.Current()
	snapshot.ContextRole = types.RoleIdentity{ID: "builtin/default", Revision: "fixture"}
	actor := types.MessageActor{RoleIdentity: snapshot.ContextRole, RunID: "r"}
	const imageData = "iVBORw0KGgo="
	text, images, failure := promptContent([]contentBlock{{Type: "image", Data: imageData}}, snapshot.ID)
	if failure != nil {
		t.Fatal(failure)
	}
	snapshot.Transcript = append(snapshot.Transcript, types.Message{Role: "user", Actor: actor, Content: text, Images: []types.MessageImage{{Path: images[0].Path}}})
	for i := 1; i <= 2; i++ {
		id := fmt.Sprintf("call%d", i)
		snapshot.Transcript = append(snapshot.Transcript,
			types.Message{Role: "assistant", Actor: actor, Content: fmt.Sprintf("preamble%d", i), ToolCalls: []types.ToolCall{{ID: id, Function: types.FunctionCall{Name: "shell", Arguments: "{}"}}}},
			types.Message{Role: "tool", Actor: actor, ToolCallID: id, Content: fmt.Sprintf("result%d", i)})
	}
	snapshot.Transcript = append(snapshot.Transcript, types.Message{Role: "assistant", Actor: actor, Content: "final answer"})
	snapshot.Messages = types.CloneMessages(snapshot.Transcript)
	if err := store.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	backend, err := standard.New()
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, backend.Close)
	var wire bytes.Buffer
	s := &server{backend: backend, cwd: cwd, conn: newConnection(&wire)}
	params, _ := json.Marshal(map[string]any{"sessionId": snapshot.ID, "cwd": cwd})
	if _, failure := s.loadSession(t.Context(), params); failure != nil {
		t.Fatal(failure)
	}
	var steps []string
	decoder := json.NewDecoder(&wire)
	for {
		var n struct {
			Params struct {
				Update struct {
					Kind      string `json:"sessionUpdate"`
					Content   json.RawMessage
					RawOutput string
				}
			}
		}
		if err := decoder.Decode(&n); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		u := n.Params.Update
		switch u.Kind {
		case "user_message_chunk":
			var c struct{ Type, Text, Data string }
			if err := json.Unmarshal(u.Content, &c); err != nil {
				t.Fatal(err)
			}
			if c.Type == "image" {
				steps = append(steps, c.Data)
			} else {
				steps = append(steps, c.Text)
			}
		case "agent_message_chunk":
			var c struct{ Text string }
			if err := json.Unmarshal(u.Content, &c); err != nil {
				t.Fatal(err)
			}
			steps = append(steps, c.Text)
		case "tool_call_update":
			steps = append(steps, u.RawOutput)
		case "tool_call":
			steps = append(steps, "call")
		}
	}
	if got := strings.Join(steps, "|"); got != text+"|"+imageData+"|preamble1|call|result1|preamble2|call|result2|final answer" {
		t.Fatalf("replay order: %q", got)
	}
}

type committedSessionFailure struct{ error }

func (committedSessionFailure) MutationCommitted() bool { return true }

type committedDeleteBackend struct{ fakeBackend }

func (b *committedDeleteBackend) DeleteSession(id string) error {
	b.sessions = nil
	b.current = ""
	return committedSessionFailure{errors.New("checkpoint cleanup failed")}
}

func TestCommittedDeletionReleasesACPSessionResources(t *testing.T) {
	for _, cleanupFails := range []bool{false, true} {
		backend := &committedDeleteBackend{}
		backend.sessions = []controlruntime.SessionMeta{{ID: "previous", CWD: "/workspace"}}
		backend.current = "previous"
		if cleanupFails {
			backend.replaceMCPErr = errors.New("MCP cleanup failed")
		}
		s := &server{backend: backend, cwd: "/workspace", activeMCPSession: "previous",
			bindings: map[string]sessionBinding{"previous": {servers: []controlruntime.MCPServerSpec{{Name: "example"}}}},
		}
		_, failure := s.deleteSession(t.Context(), json.RawMessage(`{"sessionId":"previous"}`))
		if failure == nil || !strings.Contains(failure.Message, "checkpoint cleanup failed") {
			t.Fatalf("lost delete error: %+v", failure)
		}
		if len(s.bindings) != 0 {
			t.Fatal("deleted session still owns adapter configuration")
		}
		if cleanupFails {
			if !strings.Contains(failure.Message, "MCP cleanup failed") {
				t.Fatalf("lost MCP cleanup failure: %+v", failure)
			}
		} else if backend.mcpCleared != 1 || s.activeMCPSession != "" {
			t.Fatal("deleted session still owns active MCP servers")
		}
	}
}

func TestMalformedMCPRejectedBeforeSessionSetup(t *testing.T) {
	for _, serverSpec := range []mcpServerRef{
		{Command: "lookup", Env: []mcpEnvVar{{Name: "TEAM", Value: "one"}, {Name: "TEAM", Value: "two"}}},
		{Command: "lookup", Env: []mcpEnvVar{{Name: "A=B", Value: "one"}}},
		{Command: "lookup", Env: []mcpEnvVar{{Name: "TEAM", Value: "one\x00two"}}},
		{Command: "look\x00up"},
		{Name: " lookup ", Command: "lookup"},
		{Command: "lookup", Args: []string{"a\x00b"}},
	} {
		backend := &fakeBackend{current: "original"}
		s := &server{backend: backend, cwd: "/workspace", allowClientMCP: true}
		if serverSpec.Name == "" {
			serverSpec.Name = "lookup"
		}
		body, err := json.Marshal(sessionRequest{CWD: s.cwd, MCPServers: []mcpServerRef{serverSpec}})
		if err != nil {
			t.Fatal(err)
		}
		if _, failure := s.newSession(t.Context(), body); failure == nil || failure.Code != -32602 || backend.current != "original" || len(backend.mcpAdded) != 0 {
			t.Fatalf("malformed configuration %+v changed session setup: error=%v current=%s added=%v", serverSpec, failure, backend.current, backend.mcpAdded)
		}
	}
}

type rollbackBackend struct{ fakeBackend }

func (b *rollbackBackend) ApplySessionSettings(settings controlruntime.SessionSettings) error {
	if b.current == "old" {
		return errors.New("original settings unavailable")
	}
	return b.fakeBackend.ApplySessionSettings(settings)
}

func TestSetupReportsBothFailureAndRollbackOutcome(t *testing.T) {
	for _, resumeFails := range []bool{true, false} {
		backend := &rollbackBackend{fakeBackend: fakeBackend{current: "old", replaceMCPErr: errors.New("MCP unavailable")}}
		want := "original settings unavailable"
		if resumeFails {
			backend.resumeErr = errors.New("original history unavailable")
			want = backend.resumeErr.Error()
		}
		s := &server{backend: backend, cwd: "/workspace"}
		_, failure := s.newSession(t.Context(), json.RawMessage(`{"cwd":"/workspace"}`))
		if failure == nil || !strings.Contains(failure.Message, "MCP unavailable") || !strings.Contains(failure.Message, want) {
			t.Errorf("incomplete setup error: %+v", failure)
		}
		if _, exists := s.bindings["session-1"]; exists {
			t.Error("unsuccessful new session kept a configuration entry")
		}
	}
}

type committedRollbackBackend struct{ fakeBackend }

func (b *committedRollbackBackend) ResumeSession(id string) error {
	b.current = id
	return committedSessionFailure{errors.New("session restored with cleanup error")}
}

func TestRollbackRestoresSettingsAfterCommittedResumeError(t *testing.T) {
	b := &committedRollbackBackend{fakeBackend: fakeBackend{current: "old", replaceMCPErr: errors.New("MCP unavailable")}}
	s := &server{backend: b, cwd: "/workspace", defaultConfig: controlruntime.SessionSettings{FullAccess: true}, bindings: map[string]sessionBinding{"old": {settings: controlruntime.SessionSettings{FullAccess: false}}}}
	_, failure := s.newSession(t.Context(), json.RawMessage(`{"cwd":"/workspace"}`))
	if failure == nil || !strings.Contains(failure.Message, "cleanup error") || !strings.Contains(failure.Message, "MCP unavailable") || b.fullAccess || b.current != "old" {
		t.Fatalf("restored session has wrong settings or diagnostics: session=%q fullAccess=%v error=%+v", b.current, b.fullAccess, failure)
	}
}

type failedActivationBackend struct{ fakeBackend }

func (b *failedActivationBackend) ResumeSession(id string) error {
	b.current = id
	if id == "target" {
		return committedSessionFailure{errors.New("checkpoint recovery failed")}
	}
	return nil
}

func TestFailedSessionActivationRestoresSelection(t *testing.T) {
	for _, method := range []string{"load", "prompt"} {
		t.Run(method, func(t *testing.T) {
			b := &failedActivationBackend{fakeBackend: fakeBackend{current: "old", sessions: []controlruntime.SessionMeta{{ID: "target", CWD: "/workspace"}}}}
			s := &server{backend: b, cwd: "/workspace"}
			var failure *wireError
			if method == "load" {
				_, failure = s.loadSession(t.Context(), json.RawMessage(`{"cwd":"/workspace","sessionId":"target"}`))
			} else {
				_, failure = s.prompt(t.Context(), json.RawMessage(`{"sessionId":"target","prompt":[{"type":"text","text":"hello"}]}`), func() {})
			}
			if failure == nil || !strings.Contains(failure.Message, "checkpoint recovery failed") || b.current != "old" {
				t.Fatalf("failed activation left session %q: %+v", b.current, failure)
			}
		})
	}
}

type replayFailureBackend struct {
	unavailablePromptBackend
	messages []controlruntime.DisplayMessage
}

func (b *replayFailureBackend) SessionMessages() []controlruntime.DisplayMessage { return b.messages }

type cancelReplayWriter struct{ cancel context.CancelFunc }

func (w cancelReplayWriter) Write(p []byte) (int, error) {
	w.cancel()
	return len(p), nil
}

func TestLoadReplayFailureRestoresSessionAndMCP(t *testing.T) {
	for _, target := range []string{"original", "other"} {
		for _, failure := range []string{"history write", "usage write", "cancel during usage"} {
			t.Run(target+"/"+failure, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				b := &replayFailureBackend{}
				b.current = "original"
				b.sessions = []controlruntime.SessionMeta{{ID: target, CWD: "/workspace"}}
				b.mcpNames = []string{"original-server"}
				var w io.Writer = errorWriter{}
				if failure == "history write" {
					b.messages = []controlruntime.DisplayMessage{{Role: "user", Content: "hello"}}
				} else {
					b.metrics = controlruntime.MetricsSnapshot{ContextTokens: 12, ContextBudget: 128}
					if failure == "cancel during usage" {
						w = cancelReplayWriter{cancel}
					}
				}
				s := &server{backend: b, cwd: "/workspace", allowClientMCP: true, activeMCPSession: "original", conn: newConnection(w),
					bindings: map[string]sessionBinding{"original": {servers: []controlruntime.MCPServerSpec{{Name: "original-server"}}}, "other": {settings: controlruntime.SessionSettings{FullAccess: true}, servers: []controlruntime.MCPServerSpec{{Name: "other-server"}}}},
				}
				params, err := json.Marshal(sessionRequest{SessionID: target, CWD: s.cwd, MCPServers: []mcpServerRef{{Name: "replacement", Command: "test"}}})
				if err != nil {
					t.Fatal(err)
				}
				_, rpcErr := s.loadSession(ctx, params)
				if rpcErr == nil || b.current != "original" || b.fullAccess || s.activeMCPSession != "original" ||
					len(b.mcpNames) != 1 || b.mcpNames[0] != "original-server" || s.bindings[target].servers[0].Name != target+"-server" {
					t.Fatalf("failed replay changed state: err=%v current=%s full=%t owner=%s installed=%v saved=%v", rpcErr, b.current, b.fullAccess, s.activeMCPSession, b.mcpNames, s.bindings[target].servers)
				}
			})
		}
	}
}

func TestDisconnectedSessionRequestsLeaveBackendUntouched(t *testing.T) {
	for method, params := range map[string]json.RawMessage{
		"session/new":               json.RawMessage(`{"cwd":"/workspace","mcpServers":[]}`),
		"session/delete":            json.RawMessage(`{"sessionId":"saved"}`),
		"session/set_config_option": booleanParams("saved", true),
	} {
		t.Run(method, func(t *testing.T) {
			b := &fakeBackend{current: "saved", sessions: []controlruntime.SessionMeta{{ID: "saved", CWD: "/workspace"}}}
			s := &server{initialized: true, backend: b, cwd: "/workspace", conn: newConnection(io.Discard)}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			_, failure := s.handle(ctx, method, params, func() {})
			if failure == nil || b.current != "saved" || len(b.sessions) != 1 || b.deleted != "" || b.fullAccess {
				t.Fatalf("disconnected request mutated state: current=%q sessions=%d deleted=%q fullAccess=%t failure=%v", b.current, len(b.sessions), b.deleted, b.fullAccess, failure)
			}
		})
	}
}

func TestSessionMCPCloneIsDetached(t *testing.T) {
	servers := []controlruntime.MCPServerSpec{{Name: "docs", Config: controlruntime.MCPServerConfig{
		Args: []string{"before"}, Headers: map[string]string{"X-Client": "before"}, Env: map[string]string{"CLIENT": "before"},
	}}}
	got := cloneMCPServerSpecs(servers)
	got[0].Config.Args[0] = "new"
	got[0].Config.Env["CLIENT"] = "new"
	got[0].Config.Headers["X-Client"] = "new"
	if source := servers[0].Config; source.Args[0] != "before" || source.Headers["X-Client"] != "before" || source.Env["CLIENT"] != "before" {
		t.Fatal("host can change the stored session definition")
	}
}

package main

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
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"nekocode/internal/config"
)

func TestCLIRolesResumeOneConversation(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	var lookups, modelCalls atomic.Int32
	crashEntered, finishLookup := make(chan struct{}), make(chan struct{})
	var crash atomic.Bool
	service := sdk.NewServer(&sdk.Implementation{Name: "logs", Version: "1"}, nil)
	service.AddTool(&sdk.Tool{Name: "lookup", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		lookups.Add(1)
		if crash.CompareAndSwap(true, false) {
			close(crashEntered)
			<-finishLookup
		}
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "private-log-payload"}}}, nil
	})
	mcp := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return service }, nil))
	defer mcp.Close()
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(project, ".nekocode", name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(".mcp.json", fmt.Sprintf(`{"mcpServers":{"logs":{"url":%q}}}`, mcp.URL))
	write("roles/a/role.yaml", "schema_version: 2\nid: a\ninstructions: A-private-instructions\nmcp: [{use: project/logs, tools: [lookup]}]\n")
	write("roles/b/role.yaml", "schema_version: 2\nid: b\ninstructions: B-instructions\ntools: [builtin/read]\n")

	bEntered, releaseB := make(chan struct{}), make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []struct {
				Role, Content string
				ToolCalls     json.RawMessage `json:"tool_calls"`
			}
			Tools []struct{ Function struct{ Name string } }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		var content strings.Builder
		for _, m := range request.Messages {
			content.WriteString(m.Content)
			content.WriteByte('\n')
		}
		messages := content.String()
		delta := map[string]any{}
		finish := "stop"
		step := modelCalls.Add(1)
		switch step {
		case 1, 3, 6:
			if step == 3 {
				if !strings.Contains(messages, "Option two: preserve the header") || !strings.Contains(messages, "historical_assistant_statement") || !strings.Contains(messages, "project/a") || !strings.Contains(messages, "receipt_id") || !strings.Contains(messages, "Choose option two") || strings.Contains(messages, "private-log-payload") || strings.Contains(messages, "A-private-instructions") {
					t.Errorf("cross-role history incorrect: %s", messages)
				}
				for _, m := range request.Messages {
					if m.Role == "tool" || len(m.ToolCalls) > 0 && string(m.ToolCalls) != "null" {
						t.Errorf("replayed native tool record: %+v", m)
					}
				}
				if len(request.Tools) != 1 || request.Tools[0].Function.Name != "read" {
					t.Errorf("B tools: %+v", request.Tools)
				}
				close(bEntered)
				select {
				case <-releaseB:
				case <-ctx.Done():
					return
				}
			}
			finish = "tool_calls"
			delta["tool_calls"] = []any{map[string]any{"index": 0, "id": "same-call-ID", "type": "function", "function": map[string]any{"name": "capability", "arguments": `{"action":"call","server":"project/logs","tool":"lookup"}`}}}
		case 2:
			if !strings.Contains(messages, "private-log-payload") {
				t.Error("A did not receive its lookup result")
			}
			delta["content"] = "Option one: rename it. Option two: preserve the header."
		case 4:
			delta["content"] = "B reports that the header was checked again."
		case 5:
			if !strings.Contains(messages, "B reports that the header was checked again.") || !strings.Contains(messages, "project/b") || !strings.Contains(messages, "reported_unverified") || strings.Contains(messages, "B-instructions") {
				t.Errorf("A reopened with wrong history: %s", messages)
			}
			delta["content"] = "Continuing with option two."
		case 7:
			if !strings.Contains(messages, "outcome_unknown") {
				t.Error("missing interrupted call after restart")
			}
			for _, m := range request.Messages {
				if m.Role == "tool" || len(m.ToolCalls) > 0 && string(m.ToolCalls) != "null" {
					t.Error("replayed interrupted call")
				}
			}
			delta["content"] = "Outcome is unknown."
		default:
			t.Errorf("unexpected model request %d", step)
			delta["content"] = "Unexpected call."
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, choice := range []any{map[string]any{"index": 0, "delta": delta}, map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}} {
			b, _ := json.Marshal(map[string]any{"choices": []any{choice}})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer model.Close()
	if err := config.Save(config.Config{Active: "openai/test", Providers: []config.ProviderConfig{{Name: "openai", Protocol: "openai", BaseURL: model.URL, APIKey: "local-test", Models: []config.ModelDefinition{{Name: "test", Model: "gpt-4o"}}}}, Permissions: &config.PermissionsConfig{Allow: []string{"mcp__project/logs__lookup"}}}); err != nil {
		t.Fatal(err)
	}
	command := func(role, id, prompt string) *exec.Cmd {
		args := []string{"-test.run=^TestCLIProcessHelper$", "--", "exec", "--role", "project/" + role, "--output-format=json"}
		if id != "" {
			args = append(args, "--resume", id)
		}
		cmd := exec.CommandContext(ctx, os.Args[0], append(args, prompt)...)
		cmd.Dir = project
		cmd.Env = append(os.Environ(), "NEKOCODE_ONCE_CLI_HELPER=1")
		return cmd
	}
	run := func(role, id, prompt string) ([]byte, error) { return command(role, id, prompt).CombinedOutput() }
	out, err := run("a", "", "Propose two options.")
	var result struct {
		SessionID string `json:"session_id"`
	}
	if err != nil || json.Unmarshal(out, &result) != nil || result.SessionID == "" {
		t.Fatalf("A: %s, %v", out, err)
	}
	id := result.SessionID
	done := make(chan error, 1)
	go func() {
		out, err := run("b", id, "Choose option two.")
		if err != nil {
			err = fmt.Errorf("%w: %s", err, out)
		}
		done <- err
	}()
	select {
	case <-bEntered:
	case err := <-done:
		t.Fatalf("B exited before first request: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// A control command goes through the runtime before the model runner.
	// It must be fenced by the same foreground lease as ordinary prompts.
	if out, err = run("b", id, "/mode plan"); err == nil || !strings.Contains(string(out), "another foreground turn") {
		t.Errorf("concurrent mode change: %s %v", out, err)
	}
	out, err = run("b", id, "Concurrent turn")
	close(releaseB)
	if err == nil || !strings.Contains(string(out), "another foreground turn") {
		t.Errorf("concurrent turn: %s %v", out, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if out, err = run("a", id, "Continue from B."); err != nil || !strings.Contains(string(out), "Continuing with option two") {
		t.Fatalf("A reopen: %s %v", out, err)
	}
	if lookups.Load() != 1 || modelCalls.Load() != 5 {
		t.Fatalf("lookup calls=%d model calls=%d", lookups.Load(), modelCalls.Load())
	}
	crash.Store(true)
	cmd := command("a", id, "Check the log once.")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-crashEntered:
	case <-ctx.Done():
		close(finishLookup)
		t.Fatal(ctx.Err())
	}
	err = cmd.Process.Kill()
	_ = cmd.Wait()
	close(finishLookup)
	if err != nil {
		t.Fatal(err)
	}
	if out, err = run("a", id, "Report the previous status."); err != nil || !strings.Contains(string(out), "Outcome is unknown.") {
		t.Fatalf("crash recovery: %s %v", out, err)
	}
	if lookups.Load() != 2 || modelCalls.Load() != 7 {
		t.Fatalf("reissued interrupted operation: lookups=%d calls=%d", lookups.Load(), modelCalls.Load())
	}
}

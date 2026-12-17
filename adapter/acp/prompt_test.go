package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	controlruntime "nekocode/runtime"
)

func TestPrompt(t *testing.T) {
	backend := &fakeBackend{
		current:  "session-1",
		sessions: []controlruntime.SessionMeta{{ID: "session-1", CWD: "/workspace"}},
		events:   make(chan controlruntime.Event, 2),
	}
	var output bytes.Buffer
	s := &server{backend: backend, cwd: "/workspace"}
	s.conn = newConnection(&output)
	result, rpcErr := s.prompt(context.Background(), json.RawMessage(`{"sessionId":"session-1","prompt":[{"type":"text","text":"hello"}]}`), func() {})
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if result.(map[string]any)["stopReason"] != "end_turn" || backend.input.Text != "hello" || !backend.waited {
		t.Fatalf("result = %#v, input = %#v", result, backend.input)
	}
	if !strings.Contains(output.String(), `"sessionUpdate":"agent_message_chunk"`) {
		t.Fatalf("missing message update in %q", output.String())
	}
	select {
	case <-backend.eventCtx.Done():
	default:
		t.Fatal("prompt event subscription was not released")
	}
}

type evidenceFailureBackend struct {
	fakeBackend
	kind   controlruntime.EventType
	result controlruntime.RunResult
}

func (f *evidenceFailureBackend) StartRun(context.Context, controlruntime.Input) (controlruntime.RunID, error) {
	f.events <- controlruntime.Event{RunID: "run-1", Type: f.kind, Payload: f.result}
	return "run-1", nil
}
func TestPromptPreservesIncompleteEvidenceMetadata(t *testing.T) {
	for _, kind := range []controlruntime.EventType{controlruntime.EventRunFailed, controlruntime.EventRunCancelled, controlruntime.EventRunDone} {
		t.Run(string(kind), func(t *testing.T) {
			backend := &evidenceFailureBackend{fakeBackend: fakeBackend{current: "session-1", events: make(chan controlruntime.Event, 1)}, kind: kind, result: controlruntime.RunResult{Error: "save failed", EvidenceIncomplete: true}}
			var output bytes.Buffer
			s := &server{backend: backend, cwd: "/workspace", conn: newConnection(&output)}
			result, rpcErr := s.prompt(t.Context(), json.RawMessage(`{"sessionId":"session-1","prompt":[{"type":"text","text":"run"}]}`), func() {})
			if kind == controlruntime.EventRunFailed {
				if rpcErr == nil || rpcErr.Code != -32603 || rpcErr.Data.(map[string]any)["nekocode/evidence_incomplete"] != true {
					t.Fatalf("error=%+v", rpcErr)
				}
			} else {
				if rpcErr != nil || result.(map[string]any)["_meta"].(map[string]any)["nekocode/evidence_incomplete"] != true {
					t.Fatalf("result=%+v error=%+v", result, rpcErr)
				}
			}
			if !backend.waited {
				t.Fatal("terminal returned before runner settlement")
			}
		})
	}
	if _, exists := terminalPromptResult("cancelled", controlruntime.RunResult{})["_meta"]; exists {
		t.Fatal("legacy result gained metadata")
	}
}

type delayedSettlementBackend struct {
	fakeBackend
	settled bool
}

func (b *delayedSettlementBackend) WaitRun(ctx context.Context, id controlruntime.RunID) error {
	if !b.settled {
		return context.DeadlineExceeded
	}
	return b.fakeBackend.WaitRun(ctx, id)
}

func TestPromptRetriesSettlementBeforeAdmittingNextTurn(t *testing.T) {
	b := &delayedSettlementBackend{fakeBackend: fakeBackend{current: "s", events: make(chan controlruntime.Event, 2)}}
	s := &server{backend: b, conn: newConnection(&bytes.Buffer{})}
	req := json.RawMessage(`{"sessionId":"s","prompt":[{"type":"text","text":"run"}]}`)
	if _, err := s.prompt(t.Context(), req, func() {}); err == nil || err.Code != -32603 {
		t.Fatalf("cleanup: %+v", err)
	}
	if _, err := s.prompt(t.Context(), req, func() {}); err == nil || err.Code != -32000 {
		t.Fatalf("unsettled admission: %+v", err)
	}
	b.settled = true
	if _, err := s.prompt(t.Context(), req, func() {}); err != nil {
		t.Fatalf("settled retry: %+v", err)
	}
}

type rejectedAdmissionBackend struct{ fakeBackend }

func (b *rejectedAdmissionBackend) StartRun(context.Context, controlruntime.Input) (controlruntime.RunID, error) {
	return "", context.Canceled
}
func TestPromptOnlyCommitsImagesAfterAdmission(t *testing.T) {
	for _, admitted := range []bool{true, false} {
		t.Setenv("HOME", t.TempDir())
		fake := &fakeBackend{current: "s", events: make(chan controlruntime.Event, 2)}
		var backend Backend = fake
		if !admitted {
			backend = &rejectedAdmissionBackend{*fake}
		}
		s := &server{backend: backend, conn: newConnection(&bytes.Buffer{})}
		if _, err := s.prompt(t.Context(), json.RawMessage(`{"sessionId":"s","prompt":[{"type":"image","data":"iVBORw0KGgo="}]}`), func() {}); err != nil {
			t.Fatal(err)
		}
		if !admitted {
			requireNoDraftImages(t, "s")
			continue
		}
		if len(fake.input.Images) != 1 {
			t.Fatalf("missing image: %+v", fake.input)
		}
		if _, err := os.Stat(fake.input.Images[0].Path); err != nil {
			t.Fatalf("admitted image: %v", err)
		}
	}
}

type unavailablePromptBackend struct {
	fakeBackend
	failure  string
	mcpNames []string
}

func (b *unavailablePromptBackend) Events(ctx context.Context, f controlruntime.EventFilter) (<-chan controlruntime.Event, error) {
	if b.failure == "subscription" {
		return nil, errors.New("subscription unavailable")
	}
	if b.failure == "nil stream" {
		return nil, nil
	}
	return b.fakeBackend.Events(ctx, f)
}

func (b *unavailablePromptBackend) ReplaceMCPServers(_ context.Context, _ string, specs []controlruntime.MCPServerSpec) error {
	b.mcpNames = nil
	for _, spec := range specs {
		b.mcpNames = append(b.mcpNames, spec.Name)
	}
	return nil
}

func (b *unavailablePromptBackend) StartRun(ctx context.Context, input controlruntime.Input) (controlruntime.RunID, error) {
	if b.failure == "busy" {
		return "", errors.New("runtime busy")
	}
	if b.failure == "cancelled" {
		return "", context.Canceled
	}
	return b.fakeBackend.StartRun(ctx, input)
}

func TestUnadmittedPromptPreservesActiveSession(t *testing.T) {
	for _, failure := range []string{"invalid prompt", "subscription", "nil stream", "busy", "cancelled", "expired deadline"} {
		t.Run(failure, func(t *testing.T) {
			b := &unavailablePromptBackend{fakeBackend: fakeBackend{current: "original", activeModel: "current", currentEffort: "high", sessions: []controlruntime.SessionMeta{{ID: "other", CWD: "/workspace"}}}, failure: failure, mcpNames: []string{"original-server"}}
			s := &server{backend: b, cwd: "/workspace", conn: newConnection(&bytes.Buffer{}), activeMCPSession: "original",
				bindings: map[string]sessionBinding{"original": {servers: []controlruntime.MCPServerSpec{{Name: "original-server"}}}, "other": {settings: controlruntime.SessionSettings{Model: "other-model", FullAccess: true}, servers: []controlruntime.MCPServerSpec{{Name: "other-server"}}}},
			}
			params := json.RawMessage(`{"sessionId":"other","prompt":[{"type":"text","text":"hello"}]}`)
			if failure == "invalid prompt" {
				params = json.RawMessage(`{"sessionId":"other","prompt":[]}`)
			}
			timeout := time.Second
			if failure == "expired deadline" {
				timeout = 0
			}
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			result, rpcErr := s.prompt(ctx, params, func() {})
			if failure == "cancelled" {
				if rpcErr != nil || result.(map[string]any)["stopReason"] != "cancelled" {
					t.Fatal(result, rpcErr)
				}
			} else if failure == "expired deadline" {
				if rpcErr == nil || !strings.Contains(rpcErr.Message, context.DeadlineExceeded.Error()) {
					t.Fatalf("expected prompt deadline error, got result=%v error=%v", result, rpcErr)
				}
			} else if rpcErr == nil || ctx.Err() != nil {
				t.Errorf("admission failure was not reported promptly: %+v", rpcErr)
			}
			if b.current != "original" || b.activeModel != "current" || b.currentEffort != "high" || b.fullAccess || s.activeMCPSession != "original" || !slices.Equal(b.mcpNames, []string{"original-server"}) || b.input.Text != "" {
				t.Fatalf("rejected prompt changed state: session=%q model=%q effort=%q fullAccess=%v servers=%v run=%q", b.current, b.activeModel, b.currentEffort, b.fullAccess, b.mcpNames, b.input.Text)
			}
		})
	}
}

type rollbackSettingsBackend struct {
	unavailablePromptBackend
	rejectModel string
}

func (b *rollbackSettingsBackend) ApplySessionSettings(settings controlruntime.SessionSettings) error {
	if settings.Model == b.rejectModel {
		return errors.New("profile unavailable")
	}
	return b.fakeBackend.ApplySessionSettings(settings)
}

func TestFailedConfigRollbackBlocksPromptsUntilRestored(t *testing.T) {
	b := &rollbackSettingsBackend{rejectModel: "original-model"}
	b.current, b.activeModel, b.currentEffort = "original", b.rejectModel, "low"
	b.failure = "busy"
	s := &server{backend: b, activeMCPSession: b.current,
		bindings: map[string]sessionBinding{"other": {settings: controlruntime.SessionSettings{Model: "other-model", FullAccess: true}}},
	}
	request := promptRequest{SessionID: "other", Prompt: []contentBlock{{Type: "text", Text: "hello"}}}
	if _, err := s.admitPrompt(t.Context(), request); err == nil || !strings.Contains(err.Message, "profile unavailable") || b.current != "original" {
		t.Fatalf("rollback error lost: session=%q err=%v", b.current, err)
	}
	b.failure = ""
	request.SessionID = "original"
	if id, err := s.admitPrompt(t.Context(), request); id != "" || err == nil || b.input.Text != "" {
		t.Fatalf("ran with settings from another session: id=%q err=%v input=%q", id, err, b.input.Text)
	}
	if _, err := s.setConfigOption(t.Context(), booleanParams("original", false)); err == nil {
		t.Fatal("edited the wrong session's settings")
	}
	b.rejectModel = ""
	if id, err := s.admitPrompt(t.Context(), request); id == "" || err != nil || b.fullAccess || b.activeModel != "original-model" || b.currentEffort != "low" {
		t.Fatalf("retry did not restore settings: id=%q err=%v fullAccess=%t model=%q effort=%q", id, err, b.fullAccess, b.activeModel, b.currentEffort)
	}
}

func TestPromptPreservesCodeWhitespace(t *testing.T) {
	b := &fakeBackend{current: "s", events: make(chan controlruntime.Event, 2)}
	s := &server{backend: b, conn: newConnection(&bytes.Buffer{})}
	input := "    key: value\n    second: true\n"
	params, err := json.Marshal(promptRequest{SessionID: "s", Prompt: []contentBlock{{Type: "text", Text: input}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, failure := s.prompt(t.Context(), params, func() {}); failure != nil {
		t.Fatal(failure)
	}
	if b.input.Text != input {
		t.Fatalf("input = %q, want %q", b.input.Text, input)
	}
	if _, _, failure := promptContent([]contentBlock{{Type: "text", Text: "  \n"}}, "s"); failure == nil {
		t.Fatal("blank prompt accepted")
	}
}

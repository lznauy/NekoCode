package acp

import (
	"encoding/json"
	"io"
	"slices"
	"testing"

	controlruntime "nekocode/runtime"
)

func newConfigTestServer() (*server, *fakeBackend) {
	backend := &fakeBackend{
		models: []controlruntime.ModelOption{
			{Name: "flash", Model: "gpt-flash", ReasoningEfforts: []string{"low", "high"}},
			{Name: "pro", Model: "gpt-pro"},
		},
		activeModel:   "flash",
		currentEffort: "low",
	}
	s := &server{backend: backend, cwd: "/workspace", conn: newConnection(io.Discard)}
	backend.current = "session-1"
	return s, backend
}

func TestConfigOptions(t *testing.T) {
	s, _ := newConfigTestServer()
	options := s.configOptions()
	if len(options) != 3 {
		t.Fatalf("options = %#v", options)
	}
	model := options[0]
	if model["id"] != "model" || model["type"] != "select" || model["currentValue"] != "flash" {
		t.Fatalf("model option = %#v", model)
	}
	values := model["options"].([]map[string]any)
	if len(values) != 2 || values[0]["value"] != "flash" || values[1]["description"] != "gpt-pro" {
		t.Fatalf("model values = %#v", values)
	}
	effort := options[1]
	if effort["id"] != "reasoning_effort" || effort["currentValue"] != "low" {
		t.Fatalf("effort option = %#v", effort)
	}
	if effortValues := effort["options"].([]map[string]any); len(effortValues) != 3 || effortValues[0]["value"] != "auto" {
		t.Fatalf("effort values = %#v", effortValues)
	}
	full := options[2]
	if full["id"] != "full_access" || full["type"] != "select" || full["currentValue"] != "manual" {
		t.Fatalf("full_access option = %#v", full)
	}
	if values := full["options"].([]map[string]any); len(values) != 2 || values[1]["value"] != "full" {
		t.Fatalf("full_access values = %#v", values)
	}

	// A client that advertised boolean config support gets the toggle form.
	s.mu.Lock()
	s.clientBooleanConfig = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.clientBooleanConfig = false
		s.mu.Unlock()
	}()
	boolean := s.configOptions()[2]
	if boolean["type"] != "boolean" || boolean["currentValue"] != false {
		t.Fatalf("boolean full_access option = %#v", boolean)
	}
}

func TestConfigOptionsOmitEffortWithoutCapability(t *testing.T) {
	s, backend := newConfigTestServer()
	backend.activeModel = "pro" // no ReasoningEfforts
	if options := s.configOptions(); len(options) != 2 {
		t.Fatalf("options = %#v", options)
	}
}

func TestSetConfigOption(t *testing.T) {
	s, backend := newConfigTestServer()

	// Switching to the active model is an idempotent but valid request.
	result, rpcErr := s.setConfigOption(t.Context(), configParams("session-1", "model", `"flash"`))
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if backend.switchedModel != "flash" {
		t.Fatalf("switchedModel = %q", backend.switchedModel)
	}
	if !hasConfigOption(result, "model") {
		t.Fatalf("response missing configOptions: %#v", result)
	}

	if _, rpcErr := s.setConfigOption(t.Context(), configParams("session-1", "reasoning_effort", `"auto"`)); rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if backend.effortSet != "auto" {
		t.Fatalf("effortSet = %q", backend.effortSet)
	}

	if _, rpcErr := s.setConfigOption(t.Context(), booleanParams("session-1", true)); rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if !backend.fullAccess {
		t.Fatal("full access was not enabled")
	}

	// The select form is accepted regardless of client capability.
	if _, rpcErr := s.setConfigOption(t.Context(), configParams("session-1", "full_access", `"manual"`)); rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if backend.fullAccess {
		t.Fatal("full access was not disabled")
	}
	if _, rpcErr := s.setConfigOption(t.Context(), configParams("session-1", "full_access", `"full"`)); rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if !backend.fullAccess {
		t.Fatal("full access was not enabled via select form")
	}

	// Rejections.
	cases := []struct {
		name   string
		params json.RawMessage
	}{
		{"unknown model", configParams("session-1", "model", `"nope"`)},
		{"unknown effort", configParams("session-1", "reasoning_effort", `"ultra"`)},
		{"unknown config", configParams("session-1", "something", `"x"`)},
		{"unknown session", configParams("ghost", "model", `"flash"`)},
		{"model needs string", boolValueForConfig("session-1", "model", true)},
		{"full_access needs boolean or mode", configParams("session-1", "full_access", `"yes"`)},
	}
	for _, tt := range cases {
		if _, rpcErr := s.setConfigOption(t.Context(), tt.params); rpcErr == nil {
			t.Fatalf("%s was accepted", tt.name)
		}
	}
}

func TestPromptRestoresConfigOnlyWhenSwitchingSessions(t *testing.T) {
	s, backend := newConfigTestServer()
	s.defaultConfig = s.currentSessionConfig(backend.activeModel)
	if _, err := s.setConfigOption(t.Context(), configParams("session-1", "reasoning_effort", `"high"`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.setConfigOption(t.Context(), booleanParams("session-1", true)); err != nil {
		t.Fatal(err)
	}
	// A host revocation must survive a follow-up prompt and a round trip.
	backend.fullAccess = false
	recorder := &settingsRecorder{fakeBackend: backend}
	s.backend = recorder
	for _, step := range []struct {
		id, effort string
		writes     int
	}{
		{"session-1", "high", 0},
		{"session-1", "high", 0},
		{"session-2", "low", 1},
		{"session-1", "high", 2},
	} {
		id, failure := s.admitPrompt(t.Context(), promptRequest{SessionID: step.id, Prompt: []contentBlock{{Type: "text", Text: "continue"}}})
		if failure != nil || id == "" || backend.current != step.id || backend.fullAccess || backend.currentEffort != step.effort || len(recorder.modelsRestored) != step.writes {
			t.Fatalf("step %+v: id=%q failure=%v session=%q full=%v effort=%q settings writes=%v", step, id, failure, backend.current, backend.fullAccess, backend.currentEffort, recorder.modelsRestored)
		}
	}
}

func TestModelEditsCannotRestoreStaleFullAccess(t *testing.T) {
	for _, option := range []struct{ id, value string }{
		{"model", `"pro"`},
		{"reasoning_effort", `"high"`},
	} {
		t.Run(option.id, func(t *testing.T) {
			s, backend := newConfigTestServer()
			s.defaultConfig = s.currentSessionConfig(backend.activeModel)
			if _, err := s.setConfigOption(t.Context(), booleanParams("session-1", true)); err != nil {
				t.Fatal(err)
			}
			backend.fullAccess = false
			if _, err := s.setConfigOption(t.Context(), configParams("session-1", option.id, option.value)); err != nil {
				t.Fatal(err)
			}
			if backend.fullAccess {
				t.Fatal("a model-only edit replayed a stale permission")
			}
			want := s.currentSessionConfig(backend.activeModel)
			for _, session := range []string{"session-2", "session-1"} {
				if _, err := s.admitPrompt(t.Context(), promptRequest{SessionID: session, Prompt: []contentBlock{{Type: "text", Text: "hi"}}}); err != nil {
					t.Fatal(err)
				}
			}
			if got := s.currentSessionConfig(backend.activeModel); got != want {
				t.Fatalf("after switching sessions: got %+v, want %+v", got, want)
			}
		})
	}
}

func TestModelSwitchResetsEffortToConfiguredDefault(t *testing.T) {
	s, backend := newConfigTestServer()
	backend.models[1].ReasoningEffort = ""
	if _, rpcErr := s.setConfigOption(t.Context(), configParams("session-1", "model", `"pro"`)); rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if backend.currentEffort != "" {
		t.Fatalf("reasoning effort leaked from previous model: %q", backend.currentEffort)
	}
}

func TestCleanupRestoresConnectionDefaults(t *testing.T) {
	s, backend := newConfigTestServer()
	s.defaultConfig = controlruntime.SessionSettings{Model: "flash", ReasoningEffort: "low"}
	backend.activeModel = "pro"
	backend.currentEffort = "high"
	backend.fullAccess = true
	if err := s.cleanup(); err != nil {
		t.Fatal(err)
	}
	if backend.activeModel != "flash" || backend.currentEffort != "low" || backend.fullAccess {
		t.Fatalf("defaults not restored: model=%q effort=%q full=%v", backend.activeModel, backend.currentEffort, backend.fullAccess)
	}
	if backend.mcpCleared != 1 {
		t.Fatalf("MCP cleanup calls = %d, want 1", backend.mcpCleared)
	}
}

type settingsRecorder struct {
	*fakeBackend
	modelsRestored []string
}

func (b *settingsRecorder) SelectSessionModel(name string, effort *string) (controlruntime.ModelSelection, error) {
	b.modelsRestored = append(b.modelsRestored, name)
	return b.fakeBackend.SelectSessionModel(name, effort)
}

func (b *settingsRecorder) ApplySessionSettings(settings controlruntime.SessionSettings) error {
	b.modelsRestored = append(b.modelsRestored, settings.Model)
	return b.fakeBackend.ApplySessionSettings(settings)
}

func TestCleanupRestoresEveryModelEffort(t *testing.T) {
	s, backend := newConfigTestServer()
	s.defaultConfig = controlruntime.SessionSettings{Model: "flash", ReasoningEffort: "low"}
	s.defaultEfforts = map[string]string{"flash": "low", "pro": "", "unused": "medium"}
	backend.models = append(backend.models, controlruntime.ModelOption{Name: "unused", ReasoningEffort: "medium"})
	recorder := &settingsRecorder{fakeBackend: backend}
	s.backend = recorder

	backend.activeModel = "pro"
	if _, err := backend.SelectSessionModel("", new("high")); err != nil {
		t.Fatal(err)
	}
	if err := s.cleanup(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(recorder.modelsRestored, []string{"pro", "flash"}) {
		t.Fatalf("restored model profiles: %v", recorder.modelsRestored)
	}
	if backend.activeModel != "flash" || backend.currentEffort != "low" {
		t.Fatalf("active default not restored: model=%q effort=%q", backend.activeModel, backend.currentEffort)
	}
	for _, model := range backend.models {
		if model.Name == "pro" && model.ReasoningEffort != "" {
			t.Fatalf("inactive model effort leaked: %q", model.ReasoningEffort)
		}
	}
}

func configParams(sessionID, configID, value string) json.RawMessage {
	body, _ := json.Marshal(map[string]any{"sessionId": sessionID, "configId": configID, "value": json.RawMessage(value)})
	return body
}

func booleanParams(sessionID string, value bool) json.RawMessage {
	return boolValueForConfig(sessionID, "full_access", value)
}

func boolValueForConfig(sessionID, configID string, value bool) json.RawMessage {
	body, _ := json.Marshal(map[string]any{
		"sessionId": sessionID, "configId": configID,
		"type": "boolean", "value": value,
	})
	return body
}

func hasConfigOption(result any, id string) bool {
	response, ok := result.(map[string]any)
	if !ok {
		return false
	}
	options, ok := response["configOptions"].([]map[string]any)
	if !ok {
		return false
	}
	for _, option := range options {
		if option["id"] == id {
			return true
		}
	}
	return false
}

func TestMalformedOptionTypePreservesSessionSettings(t *testing.T) {
	for _, tc := range []struct {
		kind    any
		value   string
		initial bool
	}{
		{"boolean", "null", true}, {"boolean", `"full"`, false}, {"other", `"full"`, false},
		{nil, `"full"`, false}, {"", `"full"`, false},
	} {
		s, backend := newConfigTestServer()
		backend.fullAccess = tc.initial
		body, _ := json.Marshal(map[string]any{"sessionId": "session-1", "configId": "full_access", "type": tc.kind, "value": json.RawMessage(tc.value)})
		if _, failure := s.setConfigOption(t.Context(), body); failure == nil || failure.Code != -32602 || backend.fullAccess != tc.initial {
			t.Errorf("type=%v value=%s: error=%v fullAccess=%v", tc.kind, tc.value, failure, backend.fullAccess)
		}
	}
}

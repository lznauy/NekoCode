package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	controlruntime "nekocode/runtime"
)

// Session config option ids exposed over ACP.
const (
	configIDModel      = "model"
	configIDEffort     = "reasoning_effort"
	configIDFullAccess = "full_access"
)

// Untagged select values are supported by older clients. When present, the tag
// must name a supported variant, including when the client explicitly sends null.
type configOptionType string

func (t *configOptionType) UnmarshalJSON(data []byte) error {
	var kind string
	if err := json.Unmarshal(data, &kind); err != nil {
		return err
	}
	if kind != "select" && kind != "boolean" {
		return errors.New("unknown config option type")
	}
	*t = configOptionType(kind)
	return nil
}

// setConfigRequest mirrors SetSessionConfigOptionRequest. The value lives at
// the top level: a plain string for select options, or {"type":"boolean",
// "value":bool} for boolean options.
type setConfigRequest struct {
	SessionID string           `json:"sessionId"`
	ConfigID  string           `json:"configId"`
	Type      configOptionType `json:"type"`
	Value     json.RawMessage  `json:"value"`
}

func (r setConfigRequest) boolValue() (bool, bool) {
	if r.Type != "boolean" {
		return false, false
	}
	var value *bool
	if err := json.Unmarshal(r.Value, &value); err != nil || value == nil {
		return false, false
	}
	return *value, true
}

func (r setConfigRequest) stringValue() (string, bool) {
	if r.Type != "" && r.Type != "select" {
		return "", false
	}
	var value string
	if err := json.Unmarshal(r.Value, &value); err != nil || value == "" {
		return "", false
	}
	return value, true
}

// fullAccessValue accepts both wire forms: the boolean variant
// ({"type":"boolean","value":true}) and the select value ids "manual"/"full"
// used with clients that did not advertise boolean config support.
func (r setConfigRequest) fullAccessValue() (bool, *wireError) {
	if on, ok := r.boolValue(); ok {
		return on, nil
	}
	mode, ok := r.stringValue()
	if !ok {
		return false, rpcError(-32602, "full_access option requires a boolean or mode value")
	}
	switch mode {
	case "manual":
		return false, nil
	case "full":
		return true, nil
	default:
		return false, rpcError(-32602, "unknown permission mode %q", mode)
	}
}

// setConfigOption handles session/set_config_option: model selection,
// reasoning effort and the full-takeover permission mode.
func (s *server) setConfigOption(ctx context.Context, params json.RawMessage) (any, *wireError) {
	var request setConfigRequest
	if err := json.Unmarshal(params, &request); err != nil ||
		request.SessionID == "" || request.ConfigID == "" || len(request.Value) == 0 {
		return nil, rpcError(-32602, "invalid session/set_config_option params")
	}
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	if !s.reservePrompt(nil) {
		return nil, rpcError(-32000, "cannot change config while a prompt is running")
	}
	if !s.verifySession(request.SessionID) {
		return nil, rpcError(-32602, "unknown session %q", request.SessionID)
	}
	if s.backend.CurrentSessionID() != request.SessionID {
		return nil, rpcError(-32602, "session %q is not active", request.SessionID)
	}

	if err := ctx.Err(); err != nil {
		return nil, backendError("set session config", err)
	}
	if failure := s.ensureSessionConfig(request.SessionID); failure != nil {
		return nil, failure
	}
	switch request.ConfigID {
	case configIDModel:
		name, ok := request.stringValue()
		if !ok {
			return nil, rpcError(-32602, "model option requires a string value")
		}
		effort, ok := s.modelDefault(name)
		if !ok {
			return nil, rpcError(-32602, "unknown model %q", name)
		}
		if _, err := s.backend.SelectSessionModel(name, &effort); err != nil {
			return nil, backendError("switch model", err)
		}
	case configIDEffort:
		effort, ok := request.stringValue()
		if !ok {
			return nil, rpcError(-32602, "reasoning_effort option requires a string value")
		}
		if !s.knownEffort(effort) {
			return nil, rpcError(-32602, "unsupported reasoning effort %q", effort)
		}
		if _, err := s.backend.SelectSessionModel("", &effort); err != nil {
			return nil, backendError("set reasoning effort", err)
		}
	case configIDFullAccess:
		on, rpcErr := request.fullAccessValue()
		if rpcErr != nil {
			return nil, rpcErr
		}
		if err := s.backend.SetFullAccess(on); err != nil {
			return nil, backendError("set full access", err)
		}
	default:
		return nil, rpcError(-32602, "unknown config option %q", request.ConfigID)
	}
	return map[string]any{"configOptions": s.configOptions()}, nil
}

func (s *server) currentSessionConfig(active string) controlruntime.SessionSettings {
	return controlruntime.SessionSettings{
		Model: active, ReasoningEffort: s.backend.CurrentModel().ReasoningEffort,
		FullAccess: s.backend.PermissionMode() == "full",
	}
}

// The ACP connection owns the settings and transports for one session.
// Only non-default bindings need an entry.
type sessionBinding struct {
	settings controlruntime.SessionSettings
	servers  []controlruntime.MCPServerSpec
}

func (s *server) binding(id string) sessionBinding {
	if b, ok := s.bindings[id]; ok {
		return b
	}
	return sessionBinding{settings: s.defaultConfig}
}

func (s *server) saveBinding(id string, settings controlruntime.SessionSettings, servers []controlruntime.MCPServerSpec) {
	if settings == s.defaultConfig && len(servers) == 0 {
		delete(s.bindings, id)
		return
	}
	if s.bindings == nil {
		s.bindings = make(map[string]sessionBinding)
	}
	s.bindings[id] = sessionBinding{settings: settings, servers: servers}
}

// Runtime owns the active settings. Snapshot them only when leaving a
// session so a host change (including a revocation) survives a round trip.
// A failed rollback leaves the runtime configured for a different session.
func (s *server) rememberSessionConfig(id string) {
	if id == "" || s.configPending {
		return
	}
	_, active := s.backend.ModelOptions()
	s.saveBinding(id, s.currentSessionConfig(active), s.bindings[id].servers)
}

func (s *server) ensureSessionConfig(id string) *wireError {
	if s.configPending {
		if err := s.applySessionConfig(id); err != nil {
			return backendError("apply session config", err)
		}
	}
	return nil
}

func (s *server) applySessionConfig(id string) error {
	err := s.backend.ApplySessionSettings(s.binding(id).settings)
	s.configPending = err != nil
	return err
}

func (s *server) cleanup() error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var cleanupErr error
	// All handlers have returned. Only a timed-out run can still be active.
	s.mu.Lock()
	turn := s.active
	s.mu.Unlock()
	if turn != nil {
		turn.cancel()
		if err := s.cancelAndWait(ctx, turn.runID); err != nil {
			return fmt.Errorf("settle active prompt before cleanup: %w", err)
		}
	}
	if err := s.backend.ReplaceMCPServers(ctx, mcpSource, nil); err != nil {
		cleanupErr = errors.Join(cleanupErr, fmt.Errorf("clear session MCP servers: %w", err))
	}
	// Restoring an inactive profile requires selecting it. Skip unchanged
	// profiles so disconnect does not rebuild an agent for every known model.
	if len(s.defaultEfforts) > 0 {
		models, _ := s.backend.ModelOptions()
		for _, model := range models {
			effort, known := s.defaultEfforts[model.Name]
			if !known || model.Name == s.defaultConfig.Model || model.ReasoningEffort == effort {
				continue
			}
			if _, err := s.backend.SelectSessionModel(model.Name, &effort); err != nil {
				cleanupErr = errors.Join(cleanupErr, fmt.Errorf("restore reasoning effort for %s: %w", model.Name, err))
			}
		}
	}
	if err := s.backend.ApplySessionSettings(s.defaultConfig); err != nil {
		cleanupErr = errors.Join(cleanupErr, fmt.Errorf("restore session config: %w", err))
	}
	return cleanupErr
}

// configOptions renders the full session config surface. The reasoning effort
// option is omitted when the active model has no controllable reasoning.
func (s *server) configOptions() []map[string]any {
	models, active := s.backend.ModelOptions()
	options := []map[string]any{modelOption(models, active)}
	if effort := effortOption(models, active, s.backend.CurrentModel().ReasoningEffort); effort != nil {
		options = append(options, effort)
	}
	return append(options, s.fullAccessOption())
}

func modelOption(models []controlruntime.ModelOption, active string) map[string]any {
	values := make([]map[string]any, 0, len(models))
	for _, model := range models {
		entry := map[string]any{"value": model.Name, "name": model.Name}
		if model.Model != "" && model.Model != model.Name {
			entry["description"] = model.Model
		}
		values = append(values, entry)
	}
	return map[string]any{
		"id":           configIDModel,
		"name":         "Model",
		"description":  "Active model configuration",
		"type":         "select",
		"currentValue": active,
		"options":      values,
	}
}

// effortOption returns nil when the active model has no controllable
// reasoning. "auto" maps to the empty stored effort and is always accepted.
func effortOption(models []controlruntime.ModelOption, active, currentEffort string) map[string]any {
	efforts := effortsFor(models, active)
	if len(efforts) == 0 {
		return nil
	}
	values := make([]map[string]any, 0, len(efforts)+1)
	values = append(values, map[string]any{"value": "auto", "name": "Auto"})
	for _, effort := range efforts {
		values = append(values, map[string]any{"value": effort, "name": effort})
	}
	if currentEffort == "" {
		currentEffort = "auto"
	}
	return map[string]any{
		"id":           configIDEffort,
		"name":         "Reasoning effort",
		"description":  "Thinking depth of the active model",
		"type":         "select",
		"currentValue": currentEffort,
		"options":      values,
	}
}

// fullAccessOption renders the permission mode. Clients that advertised
// boolean config support get a boolean toggle; everyone else gets the
// universally supported select form with the manual/full mode ids.
func (s *server) fullAccessOption() map[string]any {
	mode := s.backend.PermissionMode()
	option := map[string]any{
		"id":          configIDFullAccess,
		"name":        "Full access",
		"description": "Run every tool call without approval prompts; deny rules still apply",
	}
	if s.supportsBooleanConfig() {
		option["type"] = "boolean"
		option["currentValue"] = mode == "full"
		return option
	}
	option["type"] = "select"
	option["currentValue"] = mode
	option["options"] = []map[string]any{
		{"value": "manual", "name": "Manual"},
		{"value": "full", "name": "Full access"},
	}
	return option
}

func (s *server) supportsBooleanConfig() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clientBooleanConfig
}

func (s *server) knownEffort(effort string) bool {
	if effort == "auto" {
		return true
	}
	models, active := s.backend.ModelOptions()
	return slices.Contains(effortsFor(models, active), effort)
}

func effortsFor(models []controlruntime.ModelOption, active string) []string {
	for _, model := range models {
		if model.Name == active {
			return model.ReasoningEfforts
		}
	}
	return nil
}

func (s *server) modelDefault(name string) (string, bool) {
	models, _ := s.backend.ModelOptions()
	for _, model := range models {
		if model.Name == name {
			if effort, ok := s.defaultEfforts[name]; ok {
				return effort, true
			}
			return model.ReasoningEffort, true
		}
	}
	return "", false
}

// verifySession reports whether the session belongs to this agent workspace.
// It accepts the active session even before it is persisted (sessions are
// only written once they contain messages). Callers must hold sessionMu.
func (s *server) verifySession(sessionID string) bool {
	if s.backend.CurrentSessionID() == sessionID {
		return true
	}
	meta, ok := s.findSession(sessionID)
	return ok && filepath.Clean(meta.CWD) == s.cwd
}

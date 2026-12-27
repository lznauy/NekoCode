package app

import (
	"cmp"
	"fmt"
	"strings"

	"nekocode/internal/config"
	"nekocode/protocol"
)

// Session preferences belong to the active transport. The settings editor and
// the disk merge always start from the last saved configuration.
type sessionModels struct {
	active  string
	efforts map[string]string
}

func (s sessionModels) withEffort(model config.ModelConfig) config.ModelConfig {
	if effort, ok := s.efforts[model.Name]; ok {
		model.ReasoningEffort = effort
	}
	return model
}

// New workers keep the same model choices as the foreground at admission.
func (s sessionModels) snapshot(base *config.Config) config.Config {
	cfg := base.Clone()
	cfg.Active = cmp.Or(s.active, cfg.Active)
	for name, effort := range s.efforts {
		cfg.SetModelReasoning(name, effort)
	}
	return cfg
}

func (s *sessionModels) rebase(before, after *config.Config) {
	if s.active != "" {
		if _, ok := after.LookupModelConfig(s.active); !ok || before.Active != after.Active {
			s.active = ""
		}
	}
	for name, effort := range s.efforts {
		old, _ := before.LookupModelConfig(name)
		next, ok := after.LookupModelConfig(name)
		if !ok || old.Model != next.Model || old.BaseModel != next.BaseModel || canonicalEffort(old.ReasoningEffort) != canonicalEffort(next.ReasoningEffort) || !config.ReasoningCapabilityFor(next).Supports(effort) {
			delete(s.efforts, name)
		}
	}
}

// Resolve the target profile and validate its own capabilities before changing
// either the active model or the saved effort of an inactive profile.
func (s sessionModels) resolve(cfg *config.Config, name string, effort *string) (config.ModelConfig, error) {
	model, ok := cfg.LookupModelConfig(name)
	if !ok {
		return config.ModelConfig{}, fmt.Errorf("model %q not found. Available: %v", name, cfg.AllModelNames())
	}
	if effort == nil {
		return s.withEffort(model), nil
	}
	if strings.EqualFold(strings.TrimSpace(*effort), protocol.SessionDefaultEffort) {
		return model, nil
	}
	value, ok := config.ParseReasoningEffort(*effort)
	if !ok {
		return config.ModelConfig{}, fmt.Errorf("unsupported reasoning effort %q", *effort)
	}
	if capability := config.ReasoningCapabilityFor(model); !capability.Supports(value) {
		return config.ModelConfig{}, fmt.Errorf("model %q supports reasoning effort: %v", model.Model, capability.Values())
	}
	model.ReasoningEffort = value
	return model, nil
}

func canonicalEffort(value string) string {
	effort, ok := config.ParseReasoningEffort(value)
	if !ok {
		return value
	}
	return effort
}

// Retain only differences from stored preferences. A pinned role already
// determines the active model independently of the transport.
func (s *sessionModels) install(cfg *config.Config, pinned string, selected config.ModelConfig) {
	s.active = ""
	if pinned == "" && selected.Name != cfg.Active {
		s.active = selected.Name
	}
	saved, _ := cfg.LookupModelConfig(selected.Name)
	if canonicalEffort(selected.ReasoningEffort) == canonicalEffort(saved.ReasoningEffort) {
		delete(s.efforts, selected.Name)
		return
	}
	if s.efforts == nil {
		s.efforts = make(map[string]string)
	}
	s.efforts[selected.Name] = selected.ReasoningEffort
}

func (b *Bot) activeRunModel() config.ModelConfig {
	if name := cmp.Or(b.role.pinnedModel(), b.sessions.models.active); name != "" {
		model, _ := b.cfg.LookupModelConfig(name)
		return b.sessions.models.withEffort(model)
	}
	return b.sessions.models.withEffort(b.cfg.ActiveModelConfig())
}

func (b *Bot) CurrentModel() config.ModelConfig {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.activeRunModel()
}

// SelectableModels returns the active role's model choices and current selection.
func (b *Bot) SelectableModels() ([]config.ModelConfig, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	active := b.activeRunModel()
	if b.role.pinnedModel() != "" {
		return []config.ModelConfig{active}, active.Name
	}
	models := b.cfg.AllModels()
	for i, model := range models {
		models[i] = b.sessions.models.withEffort(model)
	}
	return models, active.Name
}

// SelectSessionModel validates the complete selection before publishing it.
// An omitted model keeps the active profile. A nil effort preserves its setting.
func (b *Bot) SelectSessionModel(name string, effort *string) (config.ModelConfig, error) {
	return b.changeModel(name, effort, false)
}

func (b *Bot) SwitchModel(name string) error {
	_, err := b.changeModel(name, nil, true)
	return err
}

func (b *Bot) SetReasoningEffort(effort string) error {
	_, err := b.changeModel("", &effort, true)
	return err
}

// The reload lock serializes settings writers. Keep status reads available
// during persistence, then publish the selection and agent under the same lock.
func (b *Bot) changeModel(name string, effort *string, persist bool) (config.ModelConfig, error) {
	b.reload.mu.Lock()
	defer b.reload.mu.Unlock()
	ctx := b.reload.lifetime()
	if err := ctx.Err(); err != nil {
		return config.ModelConfig{}, fmt.Errorf("bot is closed: %w", err)
	}
	previous := b.activeRunModel()
	pinned := b.role.pinnedModel()
	if name == protocol.SessionDefaultModel {
		name = cmp.Or(pinned, b.cfg.Active)
	} else if name == "" && (!persist || effort != nil) {
		name = previous.Name
	}
	if pinned != "" && name != pinned {
		return config.ModelConfig{}, fmt.Errorf("active role selects model %q", pinned)
	}
	if effort == nil && name != "" && name == previous.Name && (pinned != "" || !persist || name == b.cfg.Active) {
		return previous, nil
	}
	target, err := b.sessions.models.resolve(b.cfg, name, effort)
	if err != nil {
		return config.ModelConfig{}, err
	}

	next := b.cfg
	if persist {
		draft := b.cfg.Clone()
		if effort == nil {
			draft.Active = name
		} else {
			draft.SetModelReasoning(name, target.ReasoningEffort)
		}
		saved, err := config.SaveChanges(ctx, *b.cfg, draft)
		if err != nil {
			return config.ModelConfig{}, fmt.Errorf("persist model %q: %w", name, err)
		}
		next = &saved
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	b.cfg = next
	b.sessions.models.install(next, pinned, target)
	if previous.Name != target.Name || canonicalEffort(previous.ReasoningEffort) != canonicalEffort(target.ReasoningEffort) {
		b.rebuildAgentLocked()
	}
	return target, nil
}

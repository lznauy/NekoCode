package viewmodel

import (
	"nekocode/internal/config"
	"nekocode/runtime/api"
)

// FromConfigSnapshot takes ownership of a detached Bot.Configuration result.
// AllModels resolves independent model values, so edits to the derived catalog
// cannot change the provider definitions that are saved.
func FromConfigSnapshot(cfg config.Config) api.ConfigView {
	providers := make([]api.ProviderConfig, len(cfg.Providers))
	for i, p := range cfg.Providers {
		providers[i] = api.ProviderConfig(p)
	}
	return api.ConfigView{
		MCPRevisions:           cfg.UserMCPRevisions(),
		Path:                   config.Path(),
		Exists:                 config.Exists(),
		Active:                 cfg.Active,
		AutoCompactPercent:     cfg.EffectiveAutoCompactPercent(),
		MaxConcurrentSubagents: cfg.MaxConcurrentSubagents,
		CompactionModel:        cfg.CompactionModel,
		Providers:              providers,
		Models:                 modelConfigsToView(cfg.AllModels()),
		ImageGenModels:         cfg.ImageGenModels,
		ImageUnderstandModels:  cfg.ImageUnderstandModels,
		MCPServers:             cfg.MCPServers,
		Permissions:            (*api.PermissionsConfig)(cfg.Permissions),
		Workspaces:             cfg.Workspaces,
		Jev:                    cfg.Jev,
	}
}

// ToConfig detaches the editable source from the caller in one domain clone.
func ToConfig(view api.ConfigView) config.Config {
	providers := make([]config.ProviderConfig, len(view.Providers))
	for i, p := range view.Providers {
		providers[i] = config.ProviderConfig(p)
	}
	return config.Config{
		Active:                 view.Active,
		CompactionModel:        view.CompactionModel,
		AutoCompactPercent:     view.AutoCompactPercent,
		MaxConcurrentSubagents: view.MaxConcurrentSubagents,
		Providers:              providers,
		ImageGenModels:         view.ImageGenModels,
		ImageUnderstandModels:  view.ImageUnderstandModels,
		MCPServers:             view.MCPServers,
		Permissions:            (*config.PermissionsConfig)(view.Permissions),
		Workspaces:             view.Workspaces,
		Jev:                    view.Jev,
	}.Clone()
}

func modelConfigsToView(in []config.ModelConfig) []api.ModelConfig {
	if in == nil {
		return nil
	}
	out := make([]api.ModelConfig, 0, len(in))
	for _, m := range in {
		out = append(out, modelConfigToView(m))
	}
	return out
}

func modelConfigToView(m config.ModelConfig) api.ModelConfig {
	return api.ModelConfig{
		Name: m.Name, Provider: m.Provider, APIKey: m.APIKey, Model: m.Model,
		BaseURL: m.BaseURL, Protocol: m.Protocol, ReasoningEffort: m.ReasoningEffort,
		Vision: m.Vision, ContextWindow: m.ContextWindow, Profile: ModelProfile(m),
	}
}

func ModelProfile(m config.ModelConfig) api.ModelProfile {
	window, source := m.ResolveContextWindow()
	capability := config.ReasoningCapabilityFor(m)
	return api.ModelProfile{
		ContextWindow: window, ContextWindowSource: source,
		ReasoningEfforts: capability.Efforts, ReasoningSource: capability.Source, ReasoningReference: capability.Reference,
	}
}

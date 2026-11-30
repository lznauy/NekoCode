package viewmodel

import (
	"nekocode/bot/config"
	controlruntime "nekocode/runtime"
)

func modelConfigsToView(in []config.ModelConfig) []controlruntime.ModelConfig {
	if in == nil {
		return nil
	}
	out := make([]controlruntime.ModelConfig, 0, len(in))
	for _, m := range in {
		out = append(out, modelConfigToView(m))
	}
	return out
}

func modelConfigToView(m config.ModelConfig) controlruntime.ModelConfig {
	return controlruntime.ModelConfig{
		Name: m.Name, Provider: m.Provider, APIKey: m.APIKey, Model: m.Model,
		BaseURL: m.BaseURL, Protocol: m.Protocol, ReasoningEffort: m.ReasoningEffort,
		Vision: cloneVision(m.Vision), ContextWindow: m.ContextWindow, Profile: ModelProfile(m),
	}
}

func ModelProfile(m config.ModelConfig) controlruntime.ModelProfile {
	window, source := m.ResolveContextWindow()
	capability := config.ReasoningCapabilityFor(m)
	return controlruntime.ModelProfile{
		ContextWindow: window, ContextWindowSource: source,
		ReasoningEfforts: capability.Efforts, ReasoningSource: capability.Source, ReasoningReference: capability.Reference,
	}
}

func imageGenConfigsToView(in []config.ImageGenConfig) []controlruntime.ImageGenConfig {
	if in == nil {
		return nil
	}
	out := make([]controlruntime.ImageGenConfig, len(in))
	for i, item := range in {
		out[i] = controlruntime.ImageGenConfig(item)
	}
	return out
}

func imageGenConfigsFromView(in []controlruntime.ImageGenConfig) []config.ImageGenConfig {
	if in == nil {
		return nil
	}
	out := make([]config.ImageGenConfig, len(in))
	for i, item := range in {
		out[i] = config.ImageGenConfig(item)
	}
	return out
}

func imageUnderstandConfigsToView(in []config.ImageUnderstandConfig) []controlruntime.ImageUnderstandConfig {
	if in == nil {
		return nil
	}
	out := make([]controlruntime.ImageUnderstandConfig, len(in))
	for i, item := range in {
		out[i] = controlruntime.ImageUnderstandConfig(item)
	}
	return out
}

func imageUnderstandConfigsFromView(in []controlruntime.ImageUnderstandConfig) []config.ImageUnderstandConfig {
	if in == nil {
		return nil
	}
	out := make([]config.ImageUnderstandConfig, len(in))
	for i, item := range in {
		out[i] = config.ImageUnderstandConfig(item)
	}
	return out
}

func mcpServerConfigsToView(in map[string]config.MCPServerConfig) map[string]controlruntime.MCPServerConfig {
	if in == nil {
		return nil
	}
	out := make(map[string]controlruntime.MCPServerConfig, len(in))
	for name, srv := range in {
		out[name] = controlruntime.MCPServerConfig(srv.Clone())
	}
	return out
}

func mcpServerConfigsFromView(in map[string]controlruntime.MCPServerConfig) map[string]config.MCPServerConfig {
	if in == nil {
		return nil
	}
	out := make(map[string]config.MCPServerConfig, len(in))
	for name, srv := range in {
		out[name] = config.MCPServerConfig(srv).Clone()
	}
	return out
}

func permissionsConfigToView(in *config.PermissionsConfig) *controlruntime.PermissionsConfig {
	if in == nil {
		return nil
	}
	return &controlruntime.PermissionsConfig{
		Allow:   append([]string(nil), in.Allow...),
		Ask:     append([]string(nil), in.Ask...),
		Deny:    append([]string(nil), in.Deny...),
		Sandbox: sandboxConfigsToView(in.Sandbox),
	}
}

func permissionsConfigFromView(in *controlruntime.PermissionsConfig) *config.PermissionsConfig {
	if in == nil {
		return nil
	}
	return &config.PermissionsConfig{
		Allow:   append([]string(nil), in.Allow...),
		Ask:     append([]string(nil), in.Ask...),
		Deny:    append([]string(nil), in.Deny...),
		Sandbox: sandboxConfigsFromView(in.Sandbox),
	}
}

func sandboxConfigsToView(in map[string]config.SandboxConfig) map[string]controlruntime.SandboxConfig {
	if in == nil {
		return nil
	}
	out := make(map[string]controlruntime.SandboxConfig, len(in))
	for name, sandbox := range in {
		out[name] = controlruntime.SandboxConfig{
			SandboxMode:   sandbox.SandboxMode,
			Network:       sandbox.Network,
			WritableRoots: append([]string(nil), sandbox.WritableRoots...),
		}
	}
	return out
}

func sandboxConfigsFromView(in map[string]controlruntime.SandboxConfig) map[string]config.SandboxConfig {
	if in == nil {
		return nil
	}
	out := make(map[string]config.SandboxConfig, len(in))
	for name, sandbox := range in {
		out[name] = config.SandboxConfig{
			SandboxMode:   sandbox.SandboxMode,
			Network:       sandbox.Network,
			WritableRoots: append([]string(nil), sandbox.WritableRoots...),
		}
	}
	return out
}

func workspaceConfigsToView(in []config.WorkspaceConfig) []controlruntime.WorkspaceConfig {
	if in == nil {
		return nil
	}
	out := make([]controlruntime.WorkspaceConfig, len(in))
	for i, item := range in {
		out[i] = controlruntime.WorkspaceConfig(item)
	}
	return out
}

func workspaceConfigsFromView(in []controlruntime.WorkspaceConfig) []config.WorkspaceConfig {
	if in == nil {
		return nil
	}
	out := make([]config.WorkspaceConfig, len(in))
	for i, item := range in {
		out[i] = config.WorkspaceConfig(item)
	}
	return out
}

func cloneVision(value *bool) *bool {
	if value == nil {
		return nil
	}
	clone := *value
	return &clone
}

func providerConfigsToView(in []config.ProviderConfig) []controlruntime.ProviderConfig {
	out := make([]controlruntime.ProviderConfig, len(in))
	for i, provider := range in {
		out[i] = controlruntime.ProviderConfig(provider)
		out[i].Models = cloneProviderModels(provider.Models)
	}
	return out
}

func providerConfigsFromView(in []controlruntime.ProviderConfig) []config.ProviderConfig {
	out := make([]config.ProviderConfig, len(in))
	for i, provider := range in {
		out[i] = config.ProviderConfig(provider)
		out[i].Models = cloneProviderModels(provider.Models)
	}
	return out
}

func cloneProviderModels(models []config.ModelDefinition) []config.ModelDefinition {
	out := append([]config.ModelDefinition(nil), models...)
	for i := range out {
		out[i].Vision = cloneVision(out[i].Vision)
	}
	return out
}

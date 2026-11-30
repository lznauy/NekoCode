package delegation

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"

	"nekocode/bot/agent/subagent"
	"nekocode/bot/config"
	"nekocode/bot/extension/mcp"
	"nekocode/bot/extension/skill"
	tools "nekocode/bot/extension/tool"
	"nekocode/protocol"
)

// ExecutionBinding identifies the authority that can reopen a task's
// private context. The published result has its own, independent access rules.
func ExecutionBinding(cfg subagent.RunConfig, registry *tools.Registry, onDemand []*skill.Skill, model, compactor config.ModelConfig, settings *config.Config) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	profile := cfg.Profile
	_ = enc.Encode(profile.Name)
	_ = enc.Encode(profile.SystemPrompt)
	_ = enc.Encode(profile.RequiredRole)
	toolNames := slices.Clone(profile.Tools)
	slices.Sort(toolNames)
	_ = enc.Encode(toolNames)
	_ = enc.Encode(registry.DescriptorsMatching(func(e tools.Entry) bool { return slices.Contains(toolNames, e.Tool.Name()) }))
	workflows := map[string]string{}
	for i, name := range cfg.SkillNames {
		workflows[name] = cfg.SkillContents[i]
	}
	for _, sk := range onDemand {
		workflows[sk.Name] = skill.FormatForContext(sk)
	}
	_ = enc.Encode(workflows)
	// V1 profiles can switch model/window within the same provider account.
	// Persist only a digest, including the destinations that receive history.
	for _, m := range []config.ModelConfig{model, compactor} {
		_ = enc.Encode([4]string{m.Provider, m.Protocol, m.BaseURL, m.APIKey})
	}
	if profile.Package != nil {
		_ = enc.Encode(profile.Package.Manifest.Path)
		_ = enc.Encode([2]string{profile.Model, model.Model})
	}
	if slices.Contains(toolNames, "image_gen") {
		_ = enc.Encode(settings.ImageGenModels)
	}
	if slices.Contains(toolNames, "image_understand") {
		_ = enc.Encode(settings.ImageUnderstandModels)
	}
	return fmt.Sprintf("v1:%x", h.Sum(nil))
}

func WorkerScope(binding string, access protocol.AccessObservation, services *mcp.ToolSnapshot) string {
	if access.StoreUnavailable {
		// Fresh work can still use normal tool approvals. Its private history
		// cannot later be assigned a scope we could not verify at creation.
		return ""
	}
	// The child runs under Standard tool policy and uses its own tool ceiling.
	access.PlanMode = false
	hash := sha256.New()
	enc := json.NewEncoder(hash)
	_ = enc.Encode(binding)
	_ = enc.Encode(services.BindingDigest())
	_ = enc.Encode(access)
	return fmt.Sprintf("v1:%x", hash.Sum(nil))
}

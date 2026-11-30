package delegation

import (
	"fmt"

	"nekocode/bot/config"
	"nekocode/bot/extension/roles"
	"nekocode/bot/extension/tool/runtime/taskbridge"
)

// Resolve the attempt limit after loading the actual profile, including on resume.
// Explicit requests must fit the profile; defaults may be lowered by the host.
func ApplyStepBudget(profile roles.Profile, spec taskbridge.TaskSpec, defaultSteps, batchCeiling int) (roles.Profile, error) {
	limit := profile.MaxSteps
	if limit == 0 {
		limit = roles.DefaultMaxSteps
	}
	if limit < 1 || limit > roles.MaxSteps {
		return profile, fmt.Errorf("invalid profile step limit %d", limit)
	}
	requestedLimit := min(limit, taskbridge.MaxRequestedSteps)
	if spec.MaxSteps < 0 || spec.MaxSteps > requestedLimit {
		return profile, fmt.Errorf("max_steps must be between 1 and %d when supplied", requestedLimit)
	}
	if spec.MaxSteps > 0 {
		limit = spec.MaxSteps
	} else if defaultSteps > 0 {
		limit = min(defaultSteps, limit)
	}
	if batchCeiling > 0 {
		limit = min(limit, batchCeiling)
	}
	profile = roles.Clone(profile)
	profile.MaxSteps = limit
	return profile, nil
}

// ResolveModel requires an explicit configured reference. Unknown
// profile references must never become raw provider model IDs.
func ResolveModel(cfg *config.Config, parent config.ModelConfig, name string) (config.ModelConfig, error) {
	if name == "" {
		return parent, nil
	}
	model, ok := cfg.LookupModelConfig(name)
	if !ok {
		return config.ModelConfig{}, fmt.Errorf("unknown subagent model %q: use a configured providers[].models (provider/model)", name)
	}
	return model, nil
}

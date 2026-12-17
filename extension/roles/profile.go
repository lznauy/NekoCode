// Package roles discovers role packages and resolves profiles for main and delegated agents.
package roles

import (
	"maps"
	"slices"

	"nekocode/agent/mode"
	"nekocode/tools/composeconfig"
)

const (
	DefaultMaxSteps = 150
	MaxSteps        = 200
)

// Profile is the resolved input to a run. Tools is an exact ceiling; Skills
// supplies workflow only. Zero MaxSteps inherits the engine default.
type Profile struct {
	Package         *Package
	DisplayName     string
	PublicSkills    []PublicSkill
	RequiredRole    mode.Role
	Name            string
	Description     string
	Model           string
	Isolation       string
	SystemPrompt    string
	Tools           []string
	Skills          []string
	MaxTokens       *int
	MaxSteps        int
	ComposeMaxCalls int
	ComposeRecords  bool
	ComposeScripts  map[string]composeconfig.Script
}

// HistoryID identifies this profile in a conversation transcript.
func (p *Profile) HistoryID() string {
	if p == nil {
		return "builtin/default"
	}
	if p.Package == nil || p.Package.Manifest.ID == "" {
		return "file/" + p.Name
	}
	return p.Name
}

type PublicSkill struct {
	ID          string   `yaml:"id"`
	Name        string   `yaml:"name"`
	Description string   `yaml:"description"`
	Tags        []string `yaml:"tags"`
}

func Clone(p Profile) Profile {
	if p.MaxTokens != nil {
		limit := *p.MaxTokens
		p.MaxTokens = &limit
	}
	p.ComposeScripts = maps.Clone(p.ComposeScripts)
	if p.Package != nil {
		copy := *p.Package
		copy.Skills = slices.Clone(copy.Skills)
		copy.MCP = slices.Clone(copy.MCP)
		for i, ref := range copy.Skills {
			if ref.Required != nil {
				value := *ref.Required
				copy.Skills[i].Required = &value
			}
		}
		for i, ref := range copy.MCP {
			copy.MCP[i].Tools = slices.Clone(ref.Tools)
			if ref.Required != nil {
				value := *ref.Required
				copy.MCP[i].Required = &value
			}
		}
		p.Package = &copy
	}
	p.PublicSkills = slices.Clone(p.PublicSkills)
	for i := range p.PublicSkills {
		p.PublicSkills[i].Tags = slices.Clone(p.PublicSkills[i].Tags)
	}
	p.Tools = slices.Clone(p.Tools)
	p.Skills = slices.Clone(p.Skills)
	return p
}

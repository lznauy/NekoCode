package permission

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

type ruleDeclaration struct {
	MCPBinding string `json:"mcp_binding,omitempty"`
	Tool       string `json:"tool"`
	Specifier  string `json:"specifier"`
	Literal    string `json:"literal"`
	Effect     Effect `json:"effect"`
	Source     string `json:"source"`
	Workspace  string `json:"workspace"`
}

func declareRule(rule Rule) ruleDeclaration {
	return ruleDeclaration{rule.MCPBinding, rule.Tool, rule.Specifier, rule.Literal, rule.Effect, rule.Source, rule.Workspace}
}

// RulesHash covers ordered declarations and the actual path anchors supplied
// to evaluation. Matchers and external judge implementations are not inferred.
// Like EvaluateContext, this reads an engine configured before publication.
func (e *Engine) RulesHash(workspace, home string) string {
	if e == nil {
		return ""
	}
	rules := []ruleDeclaration{}
	for _, rule := range e.rules {
		rules = append(rules, declareRule(rule))
	}
	type sandboxDeclaration struct {
		Rule           ruleDeclaration `json:"rule"`
		Mode           string          `json:"sandbox_mode"`
		Network        bool            `json:"network"`
		Domains        []string        `json:"outbound_domains"`
		DeniedDomains  []string        `json:"denied_domains,omitempty"`
		UpstreamProxy  string          `json:"upstream_proxy,omitempty"`
		WritableRoots  []string        `json:"writable_roots"`
		DenyRead       []string        `json:"deny_read,omitempty"`
		AllowRead      []string        `json:"allow_read,omitempty"`
		AllowGitConfig bool            `json:"allow_git_config,omitempty"`
	}
	sandbox := []sandboxDeclaration{}
	for _, rule := range e.sandboxRules {
		sandbox = append(sandbox, sandboxDeclaration{
			Rule:           declareRule(rule.Rule),
			Mode:           rule.Profile.SandboxMode,
			Network:        rule.Profile.Network,
			Domains:        canonicalSet(rule.Profile.OutboundDomains),
			DeniedDomains:  canonicalSet(rule.Profile.DeniedDomains),
			UpstreamProxy:  rule.Profile.UpstreamProxy,
			WritableRoots:  canonicalSet(rule.Profile.WritableRoots),
			DenyRead:       canonicalSet(rule.Profile.DenyRead),
			AllowRead:      canonicalSet(rule.Profile.AllowRead),
			AllowGitConfig: rule.Profile.AllowGitConfig,
		})
	}
	return declarationHash(struct {
		Schema    int                  `json:"schema"`
		Workspace string               `json:"workspace"`
		Home      string               `json:"home"`
		Rules     []ruleDeclaration    `json:"rules"`
		Sandbox   []sandboxDeclaration `json:"sandbox"`
	}{1, workspace, home, rules, sandbox})
}

// GrantsHash reads the same project store used by capability checks. No cache
// or revision map can hide updates made through another Store instance.
// A load failure is observational only; callers must not turn it into approval.
func (s *Store) GrantsHash() (string, error) {
	if s == nil {
		return "", nil
	}
	grants, err := s.capabilityGrants()
	if err != nil {
		return "", err
	}
	return declarationHash(struct {
		Schema  int                `json:"schema"`
		Project string             `json:"project"`
		Grants  []grantDeclaration `json:"grants"`
	}{1, s.root, grantDeclarations(grants)}), nil
}

type grantDeclaration struct {
	Effect        string   `json:"effect"`
	Tool          string   `json:"tool"`
	Capabilities  []string `json:"capabilities"`
	WritePaths    []string `json:"write_paths"`
	Domains       []string `json:"outbound_domains"`
	DeniedDomains []string `json:"denied_domains,omitempty"`
	Workspace     string   `json:"workspace"`
}

func grantDeclarations(records []Grant) []grantDeclaration {
	grants := []grantDeclaration{}
	for _, grant := range records {
		grants = append(grants, grantDeclaration{grant.Effect, grant.Tool, canonicalSet(grant.Capabilities), canonicalSet(grant.WritePaths), canonicalSet(grant.OutboundDomains), canonicalSet(grant.DeniedDomains), grant.Workspace})
	}
	return grants
}

// RoleAuthority returns the restorable roots and grant digest from one committed record.
func (s *Store) RoleAuthority() ([]WorkspaceRoot, string, error) {
	file, err := s.load()
	if err != nil {
		return nil, "", err
	}
	project := file.Projects[s.root]
	return project.workspaceRoots(), project.roleGrantsHash(), nil
}

func (project permissionProject) roleGrantsHash() string {
	if len(project.Grants) == 0 && len(project.Rules) == 0 {
		return ""
	}
	rules := make([]ruleDeclaration, 0, len(project.Rules))
	for _, rule := range project.Rules {
		rules = append(rules, declareRule(rule))
	}
	return declarationHash(struct {
		Grants []grantDeclaration
		Rules  []ruleDeclaration
	}{grantDeclarations(project.Grants), rules})
}

// Preserve nil versus empty: an absent network ceiling is not an empty one.
func canonicalSet(values []string) []string {
	if values == nil {
		return nil
	}
	out := append([]string{}, values...)
	slices.Sort(out)
	return slices.Compact(out)
}

// Every caller supplies an explicit primitive whitelist, never whole config.
func declarationHash(value any) string {
	data, _ := json.Marshal(value)
	digest := sha256.Sum256(data)
	return "v1:" + hex.EncodeToString(digest[:])
}

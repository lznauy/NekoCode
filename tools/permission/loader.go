package permission

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"nekocode/protocol"
	"nekocode/tools/netpolicy"
)

// RuleSources aggregates the three rule origins for a workspace:
//
//   - builtin: the default policy (sudo deny, rm ask, ls allow, ...)
//   - declared: user/project rules from config.json "permissions" block
//   - remembered: rules the user approved at an "ask" prompt (persisted)
//
// Evaluation precedence is deny → ask → allow across ALL sources (a deny
// from any source wins; a declared allow can broaden a builtin ask).
type RuleSources struct {
	Declared   PermissionsDecl // from config.json
	Workspace  string
	Remembered []Rule // loaded from the store
}

// PermissionsDecl defines the configured tool rules and shell sandbox profiles.
type PermissionsDecl protocol.PermissionsConfig

// Clone isolates the policy used by an executor from later config changes.
func (d *PermissionsDecl) Clone() PermissionsDecl {
	if d == nil {
		return PermissionsDecl{}
	}
	copy := *d
	copy.Allow = slices.Clone(d.Allow)
	copy.Ask = slices.Clone(d.Ask)
	copy.Deny = slices.Clone(d.Deny)
	copy.Sandbox = maps.Clone(d.Sandbox)
	for name, profile := range copy.Sandbox {
		profile.OutboundDomains = slices.Clone(profile.OutboundDomains)
		profile.DeniedDomains = slices.Clone(profile.DeniedDomains)
		profile.WritableRoots = slices.Clone(profile.WritableRoots)
		profile.DenyRead = slices.Clone(profile.DenyRead)
		profile.AllowRead = slices.Clone(profile.AllowRead)
		copy.Sandbox[name] = profile
	}
	return copy
}

type SandboxProfile = protocol.SandboxConfig

type SandboxRule struct {
	Rule    Rule
	Profile SandboxProfile
}

// LoadRules builds the full ordered rule list for the engine. Order within the
// slice does not affect precedence (the engine applies deny→ask→allow), but we
// group by source for readability of diagnostics.
func LoadRules(src RuleSources) ([]Rule, error) {
	rules, err := src.Declared.appendRules(BuiltinRules())
	if err != nil {
		return nil, err
	}

	// Project-scoped rules approved by the user at an ask prompt.
	for _, r := range src.Remembered {
		if err := validateStoredRule(r); err != nil {
			return nil, err
		}
		if r.Workspace != src.Workspace {
			return nil, fmt.Errorf("remembered rule belongs to workspace %q, expected %q", r.Workspace, src.Workspace)
		}
		rules = append(rules, r)
	}

	return rules, nil
}

func (d PermissionsDecl) appendRules(rules []Rule) ([]Rule, error) {
	for _, group := range []struct {
		effect Effect
		specs  []string
	}{{EffectDeny, d.Deny}, {EffectAsk, d.Ask}, {EffectAllow, d.Allow}} {
		for _, spec := range group.specs {
			rule, err := ParseRule(spec, group.effect, "declared")
			if err != nil {
				return nil, fmt.Errorf("permissions.%s %q: %w", group.effect, spec, err)
			}
			rules = append(rules, rule)
		}
	}
	// Mirror global shell deny_read paths ("shell" / "shell(*)") into built-in
	// file read tools so read/grep/glob/list/tree/diff honor the same hidden
	// path boundary as the shell sandbox.
	rules = append(rules, d.globalDenyReadFileRules()...)
	return rules, nil
}

var fileReadTools = []string{"read", "grep", "glob", "list", "tree", "diff"}

const sourceSandboxDenyRead = "sandbox-deny-read"

func (d PermissionsDecl) globalDenyReadFileRules() []Rule {
	if len(d.Sandbox) == 0 {
		return nil
	}
	keys := make([]string, 0, len(d.Sandbox))
	for spec := range d.Sandbox {
		keys = append(keys, spec)
	}
	sort.Strings(keys)

	var out []Rule
	for _, spec := range keys {
		r, err := ParseRule(spec, EffectAllow, "declared")
		if err != nil || !strings.EqualFold(r.Tool, "shell") || (r.Specifier != "" && r.Specifier != "*") {
			continue
		}
		profile := d.Sandbox[spec]
		if len(profile.DenyRead) == 0 {
			continue
		}
		allowedBases := make(map[string]struct{}, len(profile.AllowRead))
		for _, ap := range profile.AllowRead {
			if base := canonicalFileToolPathBase(ap); base != "" {
				allowedBases[base] = struct{}{}
			}
		}
		for _, raw := range profile.DenyRead {
			base := canonicalFileToolPathBase(raw)
			if base == "" {
				continue
			}
			if _, optedOut := allowedBases[base]; optedOut {
				continue
			}
			for _, pathSpec := range []string{base, base + "/**"} {
				for _, tool := range fileReadTools {
					out = append(out, Rule{
						Tool:      tool,
						Specifier: pathSpec,
						Effect:    EffectDeny,
						Source:    sourceSandboxDenyRead,
					})
				}
			}
		}
	}
	return out
}

func (d PermissionsDecl) globalAllowReadFileSpecs() []string {
	if len(d.Sandbox) == 0 {
		return nil
	}
	keys := make([]string, 0, len(d.Sandbox))
	for spec := range d.Sandbox {
		keys = append(keys, spec)
	}
	sort.Strings(keys)

	var out []string
	seen := map[string]struct{}{}
	for _, spec := range keys {
		r, err := ParseRule(spec, EffectAllow, "declared")
		if err != nil || !strings.EqualFold(r.Tool, "shell") || (r.Specifier != "" && r.Specifier != "*") {
			continue
		}
		for _, ap := range d.Sandbox[spec].AllowRead {
			base := canonicalFileToolPathBase(ap)
			if base == "" {
				continue
			}
			for _, pathSpec := range []string{base, base + "/**"} {
				if _, dup := seen[pathSpec]; !dup {
					seen[pathSpec] = struct{}{}
					out = append(out, pathSpec)
				}
			}
		}
	}
	return out
}

func canonicalFileToolPathBase(raw string) string {
	raw = filepath.ToSlash(strings.TrimSpace(raw))
	if raw == "" || raw == "/" || raw == "." {
		return ""
	}
	var base string
	switch {
	case strings.HasPrefix(raw, "~/"):
		base = "~/" + strings.TrimPrefix(filepath.ToSlash(filepath.Clean(strings.TrimPrefix(raw, "~/"))), "./")
	case strings.HasPrefix(raw, "/"):
		base = "/" + filepath.ToSlash(filepath.Clean(raw)) // "//abs/path" for FilePathMatcher
	default:
		clean := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(raw)), "./")
		if clean == "" || clean == "." || strings.HasPrefix(clean, "..") {
			return ""
		}
		base = "/" + clean // workspace-anchored path in FilePathMatcher
	}
	return strings.TrimSuffix(base, "/")
}

// Validate checks the saved configuration and normalizes its sandbox profiles.
func (d PermissionsDecl) Validate() error {
	if _, err := d.appendRules(nil); err != nil {
		return err
	}
	_, err := d.sandboxRules(true)
	return err
}

func LoadSandboxRules(decl PermissionsDecl) ([]SandboxRule, error) {
	return decl.sandboxRules(false)
}

func (decl PermissionsDecl) sandboxRules(normalize bool) ([]SandboxRule, error) {
	if len(decl.Sandbox) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(decl.Sandbox))
	for spec := range decl.Sandbox {
		keys = append(keys, spec)
	}
	sort.Strings(keys)
	rules := make([]SandboxRule, 0, len(decl.Sandbox))
	for _, spec := range keys {
		profile := decl.Sandbox[spec]
		profile.SandboxMode = strings.TrimSpace(profile.SandboxMode)
		var domainErr error
		profile.OutboundDomains, domainErr = netpolicy.Normalize(profile.OutboundDomains)
		if domainErr != nil {
			return nil, fmt.Errorf("permissions.sandbox %q: %w", spec, domainErr)
		}
		if len(profile.DeniedDomains) > 0 {
			profile.DeniedDomains, domainErr = netpolicy.Normalize(profile.DeniedDomains)
			if domainErr != nil {
				return nil, fmt.Errorf("permissions.sandbox %q denied_domains: %w", spec, domainErr)
			}
		}
		var proxyErr error
		profile.UpstreamProxy, proxyErr = netpolicy.NormalizeUpstreamProxy(profile.UpstreamProxy)
		if proxyErr != nil {
			return nil, fmt.Errorf("permissions.sandbox %q: %w", spec, proxyErr)
		}
		if (profile.OutboundDomains != nil || len(profile.DeniedDomains) > 0) && profile.SandboxMode == "host" {
			return nil, fmt.Errorf("permissions.sandbox %q: %s", spec, `outbound_domains/denied_domains cannot be used with host execution: host mode cannot enforce domain restrictions; use sandbox_mode="workspace-write" or "read-only". If unrestricted host execution is intended, remove outbound_domains and denied_domains from both the tool arguments and matching permissions.sandbox rules (an empty array still requires isolation)`)
		}
		for _, pair := range []struct {
			field string
			paths []string
		}{
			{"deny_read", profile.DenyRead},
			{"allow_read", profile.AllowRead},
		} {
			for i, p := range pair.paths {
				if strings.TrimSpace(p) == "" {
					return nil, fmt.Errorf("permissions.sandbox %q: %s[%d] must be a nonempty path", spec, pair.field, i)
				}
			}
		}
		r, err := ParseRule(spec, EffectAllow, "declared")
		if err != nil {
			return nil, fmt.Errorf("permissions.sandbox %q: %w", spec, err)
		}
		if !strings.EqualFold(r.Tool, "shell") {
			return nil, fmt.Errorf("permissions.sandbox %q: only shell rules can define sandbox profiles", spec)
		}
		switch profile.SandboxMode {
		case "", "read-only", "workspace-write", "host":
		default:
			return nil, fmt.Errorf("permissions.sandbox %q: unsupported sandbox_mode %q", spec, profile.SandboxMode)
		}
		if normalize {
			decl.Sandbox[spec] = profile
		}
		rules = append(rules, SandboxRule{Rule: r, Profile: profile})
	}
	return rules, nil
}

// NewEngineForWorkspace builds a ready engine: builtin + declared + remembered
// rules, with the standard matchers registered.
func NewEngineForWorkspace(decl PermissionsDecl, store *Store, workspace string) (*Engine, error) {
	var remembered []Rule
	if store != nil && workspace != "" {
		ruleStore := store.ForWorkspace(workspace)
		if ruleStore.parent != nil {
			// A checkout inherits the project's capability restrictions. Its own
			// command rules may be used only while the parent store is valid.
			if _, err := ruleStore.parent.load(); err != nil {
				return nil, err
			}
		}
		workspace = ruleStore.root
		var err error
		remembered, err = ruleStore.RememberedRules()
		if err != nil {
			return nil, err
		}
	}
	rules, err := LoadRules(RuleSources{
		Declared:   decl,
		Workspace:  workspace,
		Remembered: remembered,
	})
	if err != nil {
		return nil, err
	}
	sandboxRules, err := LoadSandboxRules(decl)
	if err != nil {
		return nil, err
	}
	sandboxRules = append(sandboxRules, BuiltinSandboxRules()...)
	e := NewEngine(DefaultMatchers())
	e.SetRules(rules)
	e.SetSandboxRules(sandboxRules)
	e.SetDenyReadAllowSpecs(decl.globalAllowReadFileSpecs())
	return e, nil
}

// CallInfoForShell builds the callInfo map for a shell command.
func CallInfoForShell(command string) map[string]any {
	return map[string]any{"command": command}
}

// CallInfoForPath builds the callInfo map for a file-path tool (read/edit/
// write/glob/grep/list/tree).
func CallInfoForPath(path, workspace, home string) map[string]any {
	return map[string]any{"path": path, "workspace": workspace, "home": home}
}

// CallInfoForDomain builds the callInfo map for web_fetch.
func CallInfoForDomain(domain string) map[string]any {
	return map[string]any{"domain": domain}
}

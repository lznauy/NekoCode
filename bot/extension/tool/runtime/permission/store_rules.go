package permission

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"mvdan.cc/sh/v3/syntax"
)

// RememberRule persists a rule (typically an allow rule created when the user
// approved an "ask" prompt) into the project's trusted permission store. The
// store is bound to its project root.
func (s *Store) RememberRule(rule Rule) error {
	return s.RememberRules([]Rule{rule})
}

// RememberRules validates the complete approval before atomically saving it.
// A long script must not leave only some of its approved units persisted.
// Session-scoped grants are rejected here: they must never reach the file,
// because entries are append-only and would outlive the session that made
// them meaningful.
func (s *Store) RememberRules(rules []Rule) error {
	if len(rules) == 0 {
		return nil
	}
	canonical := make([]Rule, 0, len(rules))
	for _, rule := range rules {
		if rule.Workspace != "" && rule.Workspace != s.root {
			return fmt.Errorf("remembered rule belongs to another workspace")
		}
		if rule.Lifetime != "" && rule.Lifetime != LifetimePersistent {
			return fmt.Errorf("cannot persist rule with lifetime %q", rule.Lifetime)
		}
		rule.Workspace = s.root
		rule, err := canonicalRememberedRule(rule)
		if err != nil {
			return err
		}
		rule.Source = "remembered"
		canonical = append(canonical, rule)
	}
	key := func(r Rule) [3]string { return [3]string{r.Tool, r.Specifier, r.MCPBinding} }
	return s.mutate(func(f *permissionFile) bool {
		p := f.Projects[s.root]
		seen := map[[3]string]bool{}
		for _, existing := range p.Rules {
			seen[key(existing)] = true
		}
		changed := false
		now := time.Now().UTC()
		for _, rule := range canonical {
			if seen[key(rule)] {
				continue
			}
			seen[key(rule)] = true
			rule.CreatedAt = now
			p.Rules = append(p.Rules, rule)
			changed = true
		}
		if changed {
			f.Projects[s.root] = p
		}
		return changed
	})
}

func validateStoredRule(rule Rule) error {
	if !filepath.IsAbs(rule.Workspace) || filepath.Clean(rule.Workspace) != rule.Workspace || rule.Source != "remembered" || (rule.Lifetime != "" && rule.Lifetime != LifetimePersistent) {
		return errors.New("invalid remembered rule workspace, source or lifetime")
	}
	canonical, err := canonicalRememberedRule(rule)
	if err != nil {
		return err
	}
	if canonical != rule {
		return errors.New("noncanonical remembered rule")
	}
	return nil
}

func canonicalRememberedRule(rule Rule) (Rule, error) {
	rule.Tool = strings.TrimSpace(rule.Tool)
	rule.Specifier = strings.TrimSpace(rule.Specifier)
	rule.Literal = strings.TrimSpace(rule.Literal)
	if rule.MCPBinding != "" {
		hash, err := hex.DecodeString(rule.MCPBinding)
		if err != nil || len(hash) != sha256.Size || !strings.HasPrefix(rule.Tool, "mcp__") {
			return Rule{}, errors.New("invalid MCP method binding")
		}
	}
	if strings.HasPrefix(strings.ToLower(rule.Tool), "mcp__") {
		if !strings.HasPrefix(rule.Tool, "mcp__") || rule.Specifier != "="+rule.Tool {
			return Rule{}, fmt.Errorf("remembered MCP rule for %s requires a new approval for the exact target", rule.Tool)
		}
	} else {
		rule.Tool = strings.ToLower(rule.Tool)
	}
	if err := validateRuleTool(rule.Tool); err != nil {
		return Rule{}, err
	}
	if rule.Tool == "" {
		return Rule{}, fmt.Errorf("remembered rule requires a tool")
	}
	if rule.Literal != "" || rule.Specifier == "" {
		return Rule{}, fmt.Errorf("remembered rule for %s requires a persistent specifier", rule.Tool)
	}
	if rule.Effect != EffectAllow {
		return Rule{}, fmt.Errorf("remembered rule for %s must be allow", rule.Tool)
	}
	if rule.Tool == "shell" {
		if err := validateRememberedShellSpecifier(rule.Specifier); err != nil {
			return Rule{}, err
		}
	}
	return rule, nil
}

func validateRememberedShellSpecifier(spec string) error {
	if strings.HasSuffix(spec, ":*") {
		return fmt.Errorf("remembered shell rule must be exact, got %q", spec)
	}
	if strings.HasSuffix(spec, " *") && !isCommandWildcardSpecifier(spec) {
		return fmt.Errorf("remembered shell wildcard must be command-scoped, got %q", spec)
	}
	if _, err := syntax.NewParser().Parse(strings.NewReader(spec), ""); err != nil {
		return fmt.Errorf("remembered shell rule must be parseable: %w", err)
	}
	return nil
}

func isCommandWildcardSpecifier(spec string) bool {
	fields := strings.Fields(spec)
	if len(fields) != 2 || fields[1] != "*" {
		return false
	}
	name := fields[0]
	if name == "" {
		return false
	}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' || r == '/' {
			continue
		}
		return false
	}
	return true
}

func (s *Store) RememberedRules() ([]Rule, error) {
	f, err := s.load()
	if err != nil {
		return nil, err
	}
	return f.Projects[s.root].Rules, nil
}

// Package netpolicy defines domain egress authorization supporting exact DNS
// names and constrained leading wildcards ("*.example.com"). A nil allow set
// means unrestricted networking; a non-nil empty set means deny all egress.
package netpolicy

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"golang.org/x/net/idna"
)

// NormalizeHost validates and canonicalizes a single exact DNS hostname
// (wildcards are rejected). Used for concrete outbound request targets.
func NormalizeHost(raw string) (string, error) {
	name, err := normalizeExactName(raw)
	if err != nil {
		return "", err
	}
	return name, nil
}

// Normalize validates and canonicalizes a list of domain patterns. Each entry
// may be an exact DNS hostname ("example.com") or a single leading wildcard
// ("*.example.com") with at least two labels in the base domain (e.g. "*.com"
// is rejected).
func Normalize(domains []string) ([]string, error) {
	if domains == nil {
		return nil, nil
	}
	out := make([]string, 0, len(domains))
	for _, raw := range domains {
		pattern, err := normalizePattern(raw)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(out, pattern) {
			out = append(out, pattern)
		}
	}
	slices.Sort(out)
	return out, nil
}

func normalizePattern(raw string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		return "", fmt.Errorf("invalid outbound domain %q", raw)
	}
	if strings.HasPrefix(trimmed, "*.") {
		base, err := normalizeExactName(strings.TrimPrefix(trimmed, "*."))
		if err != nil {
			return "", fmt.Errorf("invalid outbound domain %q", raw)
		}
		// Require at least two labels in the base domain (reject "*.com", "*.org", etc.).
		if strings.Count(base, ".") < 1 {
			return "", fmt.Errorf("wildcard outbound domain %q must include at least two base labels", raw)
		}
		return "*." + base, nil
	}
	if strings.Contains(trimmed, "*") {
		return "", fmt.Errorf("invalid outbound domain %q", raw)
	}
	return normalizeExactName(raw)
}

func normalizeExactName(raw string) (string, error) {
	name, err := idna.Lookup.ToASCII(strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), "."))
	if err != nil || name == "" || len(name) > 253 || strings.ContainsAny(name, "/:*?@\\ \t\n\r") {
		return "", fmt.Errorf("invalid outbound domain %q", raw)
	}
	if _, err := netip.ParseAddr(name); err == nil {
		return "", fmt.Errorf("outbound domain must be a DNS name: %q", raw)
	}
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return "", fmt.Errorf("invalid outbound domain %q", raw)
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return "", fmt.Errorf("invalid outbound domain %q", raw)
			}
		}
	}
	return name, nil
}

func Parse(raw any) ([]string, error) {
	switch v := raw.(type) {
	case []string:
		if v == nil {
			return nil, fmt.Errorf("outbound_domains must be an array")
		}
		return Normalize(v)
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("outbound_domains entries must be strings")
			}
			out = append(out, s)
		}
		return Normalize(out)
	default:
		return nil, fmt.Errorf("outbound_domains must be an array")
	}
}

// MatchPattern reports whether a normalized pattern matches an exact normalized
// hostname. Wildcard "*.example.com" matches subdomains ("a.example.com",
// "a.b.example.com") but does not match the bare apex "example.com".
func MatchPattern(pattern, host string) bool {
	if pattern == "" || host == "" {
		return false
	}
	if base, ok := strings.CutPrefix(pattern, "*."); ok {
		return len(host) > len(base)+1 && strings.HasSuffix(host, "."+base)
	}
	return pattern == host
}

// PatternCovers reports whether normalized pattern have covers every hostname
// matched by normalized pattern need.
func PatternCovers(have, need string) bool {
	if have == "" || need == "" {
		return false
	}
	if have == need {
		return true
	}
	haveBase, haveWild := strings.CutPrefix(have, "*.")
	if !haveWild {
		return false
	}
	if needBase, needWild := strings.CutPrefix(need, "*."); needWild {
		return strings.HasSuffix(needBase, "."+haveBase)
	}
	return MatchPattern(have, need)
}

// Allowed evaluates an exact normalized host against allow and deny pattern
// lists. Deny always takes precedence over allow. When denied by an explicit
// deny rule, deniedBy returns the matching deny pattern.
func Allowed(host string, allow, deny []string) (allowed bool, deniedBy string) {
	for _, d := range deny {
		if MatchPattern(d, host) {
			return false, d
		}
	}
	if allow == nil {
		return true, ""
	}
	for _, a := range allow {
		if MatchPattern(a, host) {
			return true, ""
		}
	}
	return false, ""
}

// Intersect computes the effective intersection of two domain pattern sets,
// preserving wildcard narrowing (e.g. "*.example.com" ∩ "api.example.com" =
// "api.example.com"). A non-nil empty slice is returned when disjoint.
func Intersect(a, b []string) []string {
	if a == nil {
		return slices.Clone(b)
	}
	if b == nil {
		return slices.Clone(a)
	}
	out := []string{}
	for _, x := range a {
		for _, y := range b {
			switch {
			case PatternCovers(x, y):
				if !slices.Contains(out, y) {
					out = append(out, y)
				}
			case PatternCovers(y, x):
				if !slices.Contains(out, x) {
					out = append(out, x)
				}
			}
		}
	}
	slices.Sort(out)
	return compactPatterns(out)
}

// Union merges two domain pattern sets into a sorted deduplicated slice.
func Union(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := make([]string, 0, len(a)+len(b))
	for _, s := range a {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, s := range b {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out
}

func compactPatterns(patterns []string) []string {
	if len(patterns) <= 1 {
		return patterns
	}
	out := make([]string, 0, len(patterns))
	for i, p := range patterns {
		redundant := false
		for j, other := range patterns {
			if i != j && PatternCovers(other, p) {
				redundant = true
				break
			}
		}
		if !redundant {
			out = append(out, p)
		}
	}
	return out
}

// Covers reports whether every pattern in need is covered by at least one
// pattern in have.
func Covers(have, need []string) bool {
	if have == nil {
		return true
	}
	if need == nil {
		return false
	}
	for _, n := range need {
		matched := false
		for _, h := range have {
			if PatternCovers(h, n) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// CoversPolicy reports whether an approved network policy (haveAllow minus
// haveDeny) covers a requested policy (needAllow minus needDeny).
//
// In addition to haveAllow covering needAllow, every exclusion in haveDeny
// that still overlaps needAllow must be excluded by needDeny so a request
// cannot drop a previously approved domain restriction.
func CoversPolicy(haveAllow, haveDeny, needAllow, needDeny []string) bool {
	if !Covers(haveAllow, needAllow) {
		return false
	}
	if len(haveDeny) == 0 {
		return true
	}
	for _, hd := range haveDeny {
		overlap := Intersect(needAllow, []string{hd})
		if len(overlap) == 0 {
			continue
		}
		// Unlike allowlists where nil means unrestricted, an empty needDeny
		// denies nothing and therefore cannot cover any required exclusion.
		if len(needDeny) == 0 || !Covers(needDeny, overlap) {
			return false
		}
	}
	return true
}

func FromDetails(details map[string]any) ([]string, error) {
	raw, ok := details["outbound_domains"]
	if !ok {
		return nil, nil
	}
	return Parse(raw)
}

func DeniedFromDetails(details map[string]any) ([]string, error) {
	raw, ok := details["denied_domains"]
	if !ok {
		return nil, nil
	}
	return Parse(raw)
}

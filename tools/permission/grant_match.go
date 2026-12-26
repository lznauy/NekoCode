package permission

import (
	"nekocode/tools/netpolicy"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"nekocode/tools/core"
)

func grantAllowsRequest(g Grant, req core.PermissionRequest) bool {
	if !containsAllCapabilities(g.Capabilities, req.Capabilities) {
		return false
	}
	if slices.Contains(req.Capabilities, core.CapNetOutbound) {
		domains, err := netpolicy.FromDetails(req.Details)
		if err != nil {
			return false
		}
		denied, err := netpolicy.DeniedFromDetails(req.Details)
		if err != nil {
			return false
		}
		if !netpolicy.CoversPolicy(g.OutboundDomains, g.DeniedDomains, domains, denied) {
			return false
		}
	}
	if !slices.Contains(req.Capabilities, core.CapFsWritePath) {
		return true
	}
	return ContainsAllWritePaths(NormalizeWritePaths(g.WritePaths), NormalizeWritePaths(req.WritePaths))
}

func grantDeniesRequest(g Grant, req core.PermissionRequest) bool {
	for _, capability := range g.Capabilities {
		if !slices.Contains(req.Capabilities, capability) {
			continue
		}
		switch capability {
		case core.CapFsWritePath:
			if len(g.WritePaths) == 0 || intersectsWritePath(g.WritePaths, NormalizeWritePaths(req.WritePaths)) {
				return true
			}
		case core.CapNetOutbound:
			domains, err := netpolicy.FromDetails(req.Details)
			if err != nil || g.OutboundDomains == nil || len(netpolicy.Intersect(g.OutboundDomains, domains)) > 0 {
				return true
			}
		default:
			return true
		}
	}
	return false
}

func containsAllCapabilities(have, need []string) bool {
	for _, n := range need {
		if !slices.Contains(have, n) {
			return false
		}
	}
	return true
}

// ContainsAllWritePaths reports whether every requested write path is covered
// by one of the authorized roots.
func ContainsAllWritePaths(have, need []string) bool {
	if len(need) == 0 {
		return true
	}
	if len(have) == 0 {
		return false
	}
	for _, n := range need {
		covered := false
		for _, h := range have {
			if pathWithinRoot(n, h) {
				covered = true
				break
			}
		}
		if !covered {
			return false
		}
	}
	return true
}

func intersectsWritePath(left, right []string) bool {
	for _, l := range left {
		for _, r := range right {
			if pathWithinRoot(l, r) || pathWithinRoot(r, l) {
				return true
			}
		}
	}
	return false
}

func pathWithinRoot(path, root string) bool {
	prefix := strings.TrimSuffix(root, string(filepath.Separator)) + string(filepath.Separator)
	return path == root || strings.HasPrefix(path, prefix)
}

func NormalizeWritePaths(paths []string) []string {
	home, _ := os.UserHomeDir()
	seen := map[string]bool{}
	var out []string
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if strings.HasPrefix(p, "~/") && home != "" {
			p = filepath.Join(home, strings.TrimPrefix(p, "~/"))
		}
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		p = filepath.Clean(p)
		if p == "." || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

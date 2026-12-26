package impl

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"nekocode/tools/authority"
)

type seatbeltConfig struct {
	Profile        Profile
	Workspace      string
	TempDir        string
	ProxyPort      int
	AuthorityDir   string
	RunID          string
	ResolveSymlink func(string) (string, error)
}

// buildSeatbeltProfile generates a macOS Seatbelt (SBPL) policy for sandbox-exec.
// Seatbelt uses last-match-wins precedence, so broader rules are emitted first
// and narrower exceptions/denials are layered after them.
func buildSeatbeltProfile(cfg seatbeltConfig) (string, error) {
	if cfg.Workspace == "" {
		return "", fmt.Errorf("sandbox workspace is required")
	}
	var denyTag string
	if cfg.RunID != "" {
		escapedID, err := escapeSBPLString(cfg.RunID)
		if err != nil {
			return "", err
		}
		denyTag = fmt.Sprintf(" (with message \"%s\")", escapedID)
	}
	resolve := cfg.ResolveSymlink
	if resolve == nil {
		resolve = filepath.EvalSymlinks
	}
	expandPath := func(p string) []string {
		p = filepath.Clean(p)
		if p == "" || p == "." {
			return nil
		}
		out := []string{p}
		if resolved, err := resolve(p); err == nil {
			resolved = filepath.Clean(resolved)
			if resolved != "" && resolved != p {
				out = append(out, resolved)
			}
		}
		return out
	}

	var b strings.Builder
	b.WriteString("(version 1)\n")
	fmt.Fprintf(&b, "(deny default%s)\n\n", denyTag)

	// Core process, IPC, and system metadata access required by standard Unix/Go/Node toolchains.
	b.WriteString("(allow process-exec)\n")
	b.WriteString("(allow process-fork)\n")
	b.WriteString("(allow signal (target same-sandbox))\n")
	b.WriteString("(allow process-info* (target same-sandbox))\n")
	b.WriteString("(allow sysctl-read)\n")
	b.WriteString("(allow mach-lookup)\n")
	b.WriteString("(allow ipc-posix-shm*)\n")
	b.WriteString("(allow ipc-posix-sem*)\n")
	b.WriteString("(allow pseudo-tty)\n")
	b.WriteString("(allow file-ioctl)\n")
	b.WriteString("(allow file-read*)\n\n")

	// 1. Read hiding: DenyRead with AllowRead carve-outs, followed by
	// PrivateFiles (which always wins over AllowRead).
	allowRead := cleanPathsRelativeTo(cfg.Workspace, cfg.Profile.AllowRead)
	denyRead := cleanPathsRelativeTo(cfg.Workspace, cfg.Profile.DenyRead)
	sort.Strings(denyRead)
	sort.Strings(allowRead)

	workspaceVariants := expandPath(cfg.Workspace)
	var expandedAllow []string
	for _, ap := range allowRead {
		expandedAllow = append(expandedAllow, expandPath(ap)...)
	}

	var activeDenied []string
	for _, dp := range denyRead {
		if dp == "/" {
			return "", fmt.Errorf("deny_read cannot hide filesystem root")
		}
		dpVariants := expandPath(dp)
		optedOut := false
		coversWorkspace := false
		for _, v := range dpVariants {
			if seatbeltPathCoveredByAny(v, expandedAllow) {
				optedOut = true
				break
			}
			for _, wv := range workspaceVariants {
				if seatbeltPathCoveredBy(wv, v) {
					coversWorkspace = true
					break
				}
			}
			if coversWorkspace {
				break
			}
		}
		if optedOut || coversWorkspace {
			continue
		}
		for _, variant := range dpVariants {
			activeDenied = append(activeDenied, variant)
			if err := writeSBPLPathRule(&b, "deny", "file-read*", variant, denyTag); err != nil {
				return "", err
			}
		}
	}
	emittedMeta := map[string]struct{}{}
	for _, ap := range allowRead {
		apVariants := expandPath(ap)
		matchedAny := false
		for _, apv := range apVariants {
			if !seatbeltStrictDescendantOfAny(apv, activeDenied) {
				continue
			}
			matchedAny = true
			// Allow metadata traversal (stat, not directory listing) through denied
			// ancestor directories so tools can resolve and open the allowed subpath.
			for _, dp := range activeDenied {
				if apv == dp || !seatbeltPathCoveredBy(apv, dp) {
					continue
				}
				for _, anc := range seatbeltTraversalAncestors(dp, apv) {
					for _, variant := range expandPath(anc) {
						if _, dup := emittedMeta[variant]; dup {
							continue
						}
						emittedMeta[variant] = struct{}{}
						escaped, err := escapeSBPLString(variant)
						if err != nil {
							return "", err
						}
						fmt.Fprintf(&b, "(allow file-read-metadata (literal \"%s\"))\n", escaped)
					}
				}
			}
		}
		if !matchedAny {
			continue
		}
		for _, variant := range apVariants {
			if err := writeSBPLPathRule(&b, "allow", "file-read*", variant, ""); err != nil {
				return "", err
			}
		}
	}

	if len(cfg.Profile.PrivateFiles.Directories) > 0 {
		for _, dir := range cfg.Profile.PrivateFiles.Directories {
			for _, variant := range expandPath(dir) {
				if err := writeSBPLPathRule(&b, "deny", "file-read*", variant, denyTag); err != nil {
					return "", err
				}
				if err := writeSBPLPathRule(&b, "deny", "file-write*", variant, denyTag); err != nil {
					return "", err
				}
			}
		}
		if cfg.Profile.PrivateFiles.Output != "" {
			for _, outVar := range expandPath(cfg.Profile.PrivateFiles.Output) {
				for _, dir := range cfg.Profile.PrivateFiles.Directories {
					for _, dirVar := range expandPath(dir) {
						if outVar == dirVar || !seatbeltPathCoveredBy(outVar, dirVar) {
							continue
						}
						for _, anc := range seatbeltTraversalAncestors(dirVar, outVar) {
							for _, variant := range expandPath(anc) {
								if _, dup := emittedMeta[variant]; dup {
									continue
								}
								emittedMeta[variant] = struct{}{}
								escaped, err := escapeSBPLString(variant)
								if err != nil {
									return "", err
								}
								fmt.Fprintf(&b, "(allow file-read-metadata (literal \"%s\"))\n", escaped)
							}
						}
					}
				}
				if err := writeSBPLPathRule(&b, "allow", "file-read*", outVar, ""); err != nil {
					return "", err
				}
			}
		}
	}

	// 2. Write permissions: deny-by-default; allow essential devices, private temp,
	// actor scratch (when present), workspace (unless read-only/inspect), and explicit WritePaths.
	b.WriteString("\n(allow file-write*\n")
	b.WriteString("  (literal \"/dev/null\")\n")
	b.WriteString("  (literal \"/dev/zero\")\n")
	b.WriteString("  (literal \"/dev/tty\")\n")
	b.WriteString("  (literal \"/dev/dtracehelper\"))\n")

	if cfg.TempDir != "" && (!cfg.Profile.Inspect || cfg.Profile.Verify) {
		for _, variant := range expandPath(cfg.TempDir) {
			if err := writeSBPLPathRule(&b, "allow", "file-write*", variant, ""); err != nil {
				return "", err
			}
		}
	}
	if !cfg.Profile.Inspect && cfg.Profile.ScratchDir != "" {
		for _, variant := range expandPath(cfg.Profile.ScratchDir) {
			if err := writeSBPLPathRule(&b, "allow", "file-write*", variant, ""); err != nil {
				return "", err
			}
		}
	}

	var writableRoots []string
	if !cfg.Profile.Inspect {
		if cfg.Profile.Mode != ModeReadOnly {
			writableRoots = append(writableRoots, cfg.Workspace)
		}
		writableRoots = append(writableRoots, cleanPaths(cfg.Profile.WritePaths)...)
	}
	for _, root := range writableRoots {
		for _, variant := range expandPath(root) {
			if err := writeSBPLPathRule(&b, "allow", "file-write*", variant, ""); err != nil {
				return "", err
			}
		}
	}

	// Lock high-risk persistence paths inside writable roots (last-match-wins overrides allow).
	if !cfg.Profile.Inspect && !cfg.Profile.AllowProtectedWorkspaceWrites {
		seenRoots := map[string]struct{}{}
		for _, root := range writableRoots {
			cleanRoot := filepath.Clean(root)
			if _, dup := seenRoots[cleanRoot]; dup {
				continue
			}
			seenRoots[cleanRoot] = struct{}{}
			for _, variantRoot := range expandPath(cleanRoot) {
				protectedParents := map[string]struct{}{}
				for _, rel := range protectedWorkspaceDirs {
					target := filepath.Join(variantRoot, rel)
					if err := writeSBPLWriteDeny(&b, target, denyTag); err != nil {
						return "", err
					}
					if parent := filepath.Dir(rel); parent != "." {
						protectedParents[filepath.Join(variantRoot, parent)] = struct{}{}
					}
				}
				for _, rel := range protectedWorkspaceFiles {
					if cfg.Profile.AllowGitConfig && rel == ".git/config" {
						continue
					}
					target := filepath.Join(variantRoot, rel)
					if err := writeSBPLWriteDeny(&b, target, denyTag); err != nil {
						return "", err
					}
					if parent := filepath.Dir(rel); parent != "." {
						protectedParents[filepath.Join(variantRoot, parent)] = struct{}{}
					}
				}
				// Also lock nested high-risk targets in monorepo subdirectories.
				nestedDirs, nestedFiles := discoverNestedProtectedPaths(cleanRoot, cfg.Profile.AllowGitConfig)
				for _, rel := range nestedDirs {
					target := filepath.Join(variantRoot, rel)
					if err := writeSBPLWriteDeny(&b, target, denyTag); err != nil {
						return "", err
					}
					if parent := filepath.Dir(rel); parent != "." && strings.HasSuffix(parent, ".git") {
						protectedParents[filepath.Join(variantRoot, parent)] = struct{}{}
					}
				}
				for _, rel := range nestedFiles {
					target := filepath.Join(variantRoot, rel)
					if err := writeSBPLWriteDeny(&b, target, denyTag); err != nil {
						return "", err
					}
					if parent := filepath.Dir(rel); parent != "." && strings.HasSuffix(parent, ".git") {
						protectedParents[filepath.Join(variantRoot, parent)] = struct{}{}
					}
				}
				// Prevent renaming/unlinking parent directories (e.g. "mv .git .git.bak")
				// to bypass nested read-only protections while keeping normal writes
				// inside .git (index, HEAD, objects) allowed.
				parents := make([]string, 0, len(protectedParents))
				for p := range protectedParents {
					parents = append(parents, p)
				}
				sort.Strings(parents)
				for _, p := range parents {
					escaped, err := escapeSBPLString(p)
					if err != nil {
						return "", err
					}
					fmt.Fprintf(&b, "(deny file-write-unlink%s (literal \"%s\"))\n", denyTag, escaped)
				}
				// Lock a worktree/submodule ".git" pointer file only when it is a
				// regular file on disk, never when it is a normal repository directory.
				if info, err := os.Lstat(filepath.Join(cleanRoot, ".git")); err == nil && info.Mode().IsRegular() {
					if err := writeSBPLWriteDeny(&b, filepath.Join(variantRoot, ".git"), denyTag); err != nil {
						return "", err
					}
				}
			}
		}
	}

	// Always keep the trusted permission authority directory read-only.
	authDir := cfg.AuthorityDir
	if authDir == "" {
		if dir, err := authority.Root(); err == nil {
			authDir = dir
		}
	}
	if authDir != "" {
		for _, variant := range expandPath(authDir) {
			if err := writeSBPLWriteDeny(&b, variant, denyTag); err != nil {
				return "", err
			}
		}
	}

	// 3. Network policy:
	//   - unrestricted Network=true (no domain policy): allow network*
	//   - domain-restricted with proxyPort > 0: deny network*, allow only loopback proxy port
	//   - offline (default or empty OutboundDomains): deny network*
	b.WriteString("\n")
	switch {
	case cfg.Profile.Network && !cfg.Profile.hasEgressIsolation():
		b.WriteString("(allow network*)\n")
	case cfg.ProxyPort > 0:
		// Apple's SBPL compiler only accepts "localhost" or "*" as the host in
		// (remote ip ...); literal "127.0.0.1" / "::1" is a syntax error.
		// "localhost:<port>" matches both IPv4 and IPv6 loopback on macOS.
		fmt.Fprintf(&b, "(deny network*%s)\n", denyTag)
		fmt.Fprintf(&b, "(allow network-outbound (remote ip \"localhost:%d\"))\n", cfg.ProxyPort)
	default:
		fmt.Fprintf(&b, "(deny network*%s)\n", denyTag)
	}

	return b.String(), nil
}

func seatbeltTraversalAncestors(deniedDir, allowedPath string) []string {
	deniedDir = filepath.Clean(deniedDir)
	cur := filepath.Dir(filepath.Clean(allowedPath))
	var out []string
	for {
		out = append(out, cur)
		if cur == deniedDir {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur || !seatbeltPathCoveredBy(parent, deniedDir) {
			break
		}
		cur = parent
	}
	// Emit shallowest ancestor first.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

func writeSBPLPathRule(b *strings.Builder, action, op, path, tag string) error {
	escaped, err := escapeSBPLString(path)
	if err != nil {
		return err
	}
	fmt.Fprintf(b, "(%s %s%s (subpath \"%s\"))\n", action, op, tag, escaped)
	fmt.Fprintf(b, "(%s %s%s (literal \"%s\"))\n", action, op, tag, escaped)
	return nil
}

func writeSBPLWriteDeny(b *strings.Builder, path, tag string) error {
	escaped, err := escapeSBPLString(path)
	if err != nil {
		return err
	}
	fmt.Fprintf(b, "(deny file-write*%s (subpath \"%s\"))\n", tag, escaped)
	fmt.Fprintf(b, "(deny file-write*%s (literal \"%s\"))\n", tag, escaped)
	fmt.Fprintf(b, "(deny file-write-unlink%s (subpath \"%s\"))\n", tag, escaped)
	fmt.Fprintf(b, "(deny file-write-unlink%s (literal \"%s\"))\n", tag, escaped)
	return nil
}

func escapeSBPLString(s string) (string, error) {
	if strings.ContainsAny(s, "\x00\n\r") {
		return "", fmt.Errorf("invalid control character in sandbox path %q", s)
	}
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s, nil
}

func seatbeltPathCoveredBy(path, ancestor string) bool {
	path = filepath.Clean(path)
	ancestor = filepath.Clean(ancestor)
	if path == ancestor {
		return true
	}
	if ancestor == "/" {
		return strings.HasPrefix(path, "/")
	}
	return strings.HasPrefix(path, ancestor+string(filepath.Separator))
}

func seatbeltPathCoveredByAny(path string, ancestors []string) bool {
	for _, anc := range ancestors {
		if seatbeltPathCoveredBy(path, anc) {
			return true
		}
	}
	return false
}

func seatbeltStrictDescendantOfAny(path string, parents []string) bool {
	path = filepath.Clean(path)
	for _, parent := range parents {
		parent = filepath.Clean(parent)
		if path != parent && seatbeltPathCoveredBy(path, parent) {
			return true
		}
	}
	return false
}

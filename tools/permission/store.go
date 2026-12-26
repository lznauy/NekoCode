package permission

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"nekocode/internal/fs"
	"nekocode/internal/jsonutil"
	"nekocode/tools/authority"
	"nekocode/tools/core"
	"nekocode/tools/netpolicy"
)

const permissionStoreVersion = 3

// storeMu serializes read-modify-write cycles on the shared permissions file.
// Every Executor owns a separate Store instance bound to the same project
// file, so a package-level lock is required to keep concurrent remembers
// (e.g. parallel sub-agents approving rules) from overwriting each other.
var storeMu sync.Mutex

// Store persists capability grants and remembered rules for one project. The
// project's permissions live in the trusted user authority directory.
type Store struct {
	root    string
	rootErr error
	parent  *Store // isolated checkout inherits only the parent project's denials
}

// NewStore creates a store bound to a project root.
func NewStore(root string) *Store {
	if root == "" {
		return &Store{rootErr: errors.New("permission store requires a project directory")}
	}
	project, err := authority.CanonicalPath(root)
	return &Store{root: project, rootErr: err}
}

// ForWorkspace binds approvals to the checkout shown in the prompt. Parent
// capability denials continue to apply, independently of checkout approvals.
func (s *Store) ForWorkspace(workspace string) *Store {
	if s == nil || workspace == "" {
		return s
	}
	local := NewStore(workspace)
	if s.rootErr == nil && s.root == local.root {
		return s
	}
	parent := s
	if s.parent != nil {
		parent = s.parent
	}
	if parent.rootErr == nil && parent.root == local.root {
		return parent
	}
	local.parent = parent
	return local
}

// Path returns the trusted store path, or an empty string if it cannot be resolved.
func (s *Store) Path() string {
	path, _ := s.trustedPath()
	return path
}

type permissionFile struct {
	Version  int                          `json:"version"`
	Projects map[string]permissionProject `json:"projects"`
}

type permissionProject struct {
	NextRoleLaunches []string        `json:"next_role_mcp_launches,omitempty"`
	RoleLaunches     []string        `json:"role_mcp_launches,omitempty"`
	Grants           []Grant         `json:"capability_grants,omitempty"`
	Rules            []Rule          `json:"rules,omitempty"`
	Workspaces       []WorkspaceRoot `json:"workspaces,omitempty"`
}

func (p *permissionProject) UnmarshalJSON(data []byte) error {
	type project permissionProject
	if bytes.Equal(data, []byte("null")) {
		return errors.New("permission project must be an object")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	return d.Decode((*project)(p))
}

// RoleLaunches are host process startup approvals, independent of the
// model's tool rules. Approving one role leaves other runs' rules unchanged.
func (s *Store) AllowsRoleLaunch(digest string) (bool, error) {
	file, err := s.load()
	if err != nil {
		return false, err
	}
	return slices.Contains(file.Projects[s.root].RoleLaunches, digest), nil
}

func (s *Store) RememberRoleLaunch(digest string) error {
	return s.mutate(func(f *permissionFile) bool {
		p := f.Projects[s.root]
		if slices.Contains(p.RoleLaunches, digest) {
			return false
		}
		p.RoleLaunches = append(p.RoleLaunches, digest)
		f.Projects[s.root] = p
		return true
	})
}

// ApproveNextRoleLaunch allows an unattended client to claim a single startup.
func (s *Store) ApproveNextRoleLaunch(digest string) error {
	return s.mutate(func(f *permissionFile) bool {
		p := f.Projects[s.root]
		if slices.Contains(p.NextRoleLaunches, digest) {
			return false
		}
		p.NextRoleLaunches = append(p.NextRoleLaunches, digest)
		f.Projects[s.root] = p
		return true
	})
}

func (s *Store) TakeNextRoleLaunch(digest string) (bool, error) {
	claimed := false
	err := s.mutate(func(f *permissionFile) bool {
		p := f.Projects[s.root]
		i := slices.Index(p.NextRoleLaunches, digest)
		if i < 0 {
			return false
		}
		p.NextRoleLaunches = slices.Delete(p.NextRoleLaunches, i, i+1)
		f.Projects[s.root] = p
		claimed = true
		return true
	})
	return claimed && err == nil, err
}

// Grant records a user-authorized capability opening for a tool. The store
// binds each grant to a project and records the approved network and file scopes.
type Grant struct {
	Effect          string   `json:"effect"`
	Tool            string   `json:"tool"`
	Capabilities    []string `json:"capabilities"`
	WritePaths      []string `json:"writePaths,omitempty"`
	OutboundDomains []string `json:"outbound_domains"`
	DeniedDomains   []string `json:"denied_domains,omitempty"`
	Workspace       string   `json:"workspace"`
	Reason          string   `json:"reason,omitempty"`
}

// A missing domain field cannot inherit the unrestricted meaning of JSON null.
func (g *Grant) UnmarshalJSON(data []byte) error {
	type plain Grant
	var in struct {
		plain
		Domains json.RawMessage `json:"outbound_domains"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		return err
	}
	if in.Domains == nil {
		return errors.New("capability grant requires explicit outbound_domains")
	}
	if err := json.Unmarshal(in.Domains, &in.OutboundDomains); err != nil {
		return err
	}
	*g = Grant(in.plain)
	return nil
}

func (g Grant) validate(root string) error {
	if g.Workspace != root || strings.TrimSpace(g.Tool) == "" || g.Tool != strings.TrimSpace(g.Tool) || (g.Effect != "allow" && g.Effect != "deny") || len(g.Capabilities) == 0 {
		return errors.New("invalid tool, effect, capabilities or workspace")
	}
	if err := validateRuleTool(g.Tool); err != nil {
		return err
	}
	for _, capability := range g.Capabilities {
		switch capability {
		case core.CapNetOutbound, core.CapProcessHost, core.CapFsWritePath:
		default:
			return fmt.Errorf("unknown capability %q", capability)
		}
	}
	if len(g.WritePaths) > 0 && !slices.Contains(g.Capabilities, core.CapFsWritePath) {
		return errors.New("writePaths requires fs.write.path")
	}
	for _, path := range g.WritePaths {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return fmt.Errorf("invalid grant write path %q", path)
		}
	}
	if g.OutboundDomains != nil && !slices.Contains(g.Capabilities, core.CapNetOutbound) {
		return errors.New("outbound_domains requires net.outbound")
	}
	domains, err := netpolicy.Normalize(g.OutboundDomains)
	if err != nil {
		return err
	}
	if !slices.Equal(domains, g.OutboundDomains) {
		return errors.New("grant outbound_domains must contain canonical domain names in sorted order")
	}
	if len(g.DeniedDomains) > 0 {
		if g.Effect != "allow" {
			return errors.New("denied_domains is only valid on allow grants")
		}
		if !slices.Contains(g.Capabilities, core.CapNetOutbound) {
			return errors.New("denied_domains requires net.outbound")
		}
		denied, err := netpolicy.Normalize(g.DeniedDomains)
		if err != nil {
			return err
		}
		if !slices.Equal(denied, g.DeniedDomains) {
			return errors.New("grant denied_domains must contain canonical domain names in sorted order")
		}
	}
	return nil
}

type WorkspaceRoot struct {
	FileOnly *bool  `json:"file_only,omitempty"`
	Path     string `json:"path"`
	Access   string `json:"mode"`
}

// CapabilityDecision distinguishes unavailable policy from an unmatched request.
// Deny takes precedence over allow in the same file snapshot.
type CapabilityDecision struct {
	Allow bool
	Deny  bool
	Grant Grant
	Err   error
}

func (s *Store) Decide(tool string, req core.PermissionRequest) CapabilityDecision {
	grants, err := s.capabilityGrants()
	if err != nil {
		return CapabilityDecision{Err: err}
	}
	var decision CapabilityDecision
	for _, g := range grants {
		if g.Tool != tool {
			continue
		}
		if g.Effect == "deny" && grantDeniesRequest(g, req) {
			return CapabilityDecision{Deny: true, Grant: g}
		}
		if g.Effect == "allow" && !decision.Allow && grantAllowsRequest(g, req) {
			decision = CapabilityDecision{Allow: true, Grant: g}
		}
	}
	return decision
}

func (s *Store) capabilityGrants() ([]Grant, error) {
	file, err := s.load()
	if err != nil {
		return nil, err
	}
	grants := file.Projects[s.root].Grants
	if s.parent != nil {
		parent, err := s.parent.load()
		if err != nil {
			return nil, err
		}
		for _, g := range parent.Projects[s.parent.root].Grants {
			if g.Effect == "deny" {
				grants = append(grants, g)
			}
		}
	}
	return grants, nil
}

func (s *Store) Allow(tool string, req core.PermissionRequest) error {
	if req.Scope != "project" {
		return fmt.Errorf("persisting capability approval requires project scope, got %q", req.Scope)
	}
	domains, err := netpolicy.FromDetails(req.Details)
	if err != nil {
		return err
	}
	denied, err := netpolicy.DeniedFromDetails(req.Details)
	if err != nil {
		return err
	}
	if len(denied) == 0 {
		denied = nil
	}
	return s.mutate(func(f *permissionFile) bool {
		p := f.Projects[s.root]
		g := Grant{
			Effect:          "allow",
			Tool:            tool,
			Capabilities:    append([]string(nil), req.Capabilities...),
			WritePaths:      NormalizeWritePaths(req.WritePaths),
			OutboundDomains: domains,
			DeniedDomains:   denied,
			Workspace:       s.root,
			Reason:          req.Reason,
		}
		for _, existing := range p.Grants {
			if existing.Effect == g.Effect && existing.Tool == g.Tool &&
				existing.Workspace == g.Workspace &&
				slices.Equal(existing.Capabilities, g.Capabilities) &&
				slices.Equal(NormalizeWritePaths(existing.WritePaths), g.WritePaths) &&
				(existing.OutboundDomains == nil) == (g.OutboundDomains == nil) && slices.Equal(existing.OutboundDomains, g.OutboundDomains) &&
				slices.Equal(existing.DeniedDomains, g.DeniedDomains) {
				return false
			}
		}
		p.Grants = append(p.Grants, g)
		f.Projects[s.root] = p
		return true
	})
}

func (root WorkspaceRoot) restorable() bool {
	fileOnly := *root.FileOnly
	requiredPath := root.Path
	if fileOnly {
		// The approved file can be recreated, but its directory must still
		// resolve to the original canonical path.
		requiredPath = filepath.Dir(root.Path)
	}
	real, err := filepath.EvalSymlinks(requiredPath)
	if err != nil || real != requiredPath {
		return false
	}
	info, err := os.Lstat(root.Path)
	if fileOnly {
		return os.IsNotExist(err) || (err == nil && info.Mode().IsRegular())
	}
	return err == nil && info.IsDir()
}

func (s *Store) RememberWorkspaceRoot(root WorkspaceRoot) error {
	if root.FileOnly == nil {
		fileOnly := false
		root.FileOnly = &fileOnly
	}
	return s.mutate(func(f *permissionFile) bool {
		p := f.Projects[s.root]
		for i, existing := range p.Workspaces {
			if existing.Path != root.Path || *existing.FileOnly != *root.FileOnly {
				continue
			}
			if root.Access == existing.Access || (root.Access == "read-only" && existing.Access == "read-write") {
				return false
			}
			p.Workspaces[i] = root
			f.Projects[s.root] = p
			return true
		}
		p.Workspaces = append(p.Workspaces, root)
		f.Projects[s.root] = p
		return true
	})
}

func (s *Store) WorkspaceRoots() ([]WorkspaceRoot, error) {
	f, err := s.load()
	if err != nil {
		return nil, err
	}
	return f.Projects[s.root].workspaceRoots(), nil
}

// HasWorkspaceRoot checks the exact stored target before retrying a task checkpoint.
func (s *Store) HasWorkspaceRoot(path, access string, fileOnly bool) (bool, error) {
	f, err := s.load()
	if err != nil {
		return false, err
	}
	for _, root := range f.Projects[s.root].Workspaces {
		if root.Path == path && *root.FileOnly == fileOnly && (root.Access == access || (access == "read-only" && root.Access == "read-write")) {
			return root.restorable(), nil
		}
	}
	return false, nil
}

func (p permissionProject) workspaceRoots() []WorkspaceRoot {
	var roots []WorkspaceRoot
	for _, root := range p.Workspaces {
		if root.restorable() {
			roots = append(roots, root)
		}
	}
	return roots
}

// mutate runs a load-modify-save cycle atomically across all Store instances
// and processes. A fixed sidecar lock remains stable across atomic file renames.
// The update callback reports whether it changed anything;
// no-change cycles skip the save entirely (common for repeated approvals that
// hit the dedupe paths).
func (s *Store) mutate(update func(*permissionFile) (changed bool)) error {
	storeMu.Lock()
	defer storeMu.Unlock()

	path, err := s.trustedPath()
	if err != nil {
		return err
	}
	unlock, err := lockStore(path)
	if err != nil {
		return err
	}
	defer unlock()
	f, err := loadPermissionFile(path, s.root)
	if err != nil {
		return err
	}

	if !update(&f) {
		return nil
	}
	if err := f.validate(s.root); err != nil {
		return err
	}
	return savePermissionFile(path, f)
}

func (s *Store) trustedPath() (string, error) {
	if s.rootErr != nil {
		return "", s.rootErr
	}
	return authority.StorePath(s.root)
}

func (s *Store) load() (permissionFile, error) {
	path, err := s.trustedPath()
	if err != nil {
		return permissionFile{}, err
	}
	return loadPermissionFile(path, s.root)
}

func loadPermissionFile(path, root string) (permissionFile, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return permissionFile{Version: permissionStoreVersion, Projects: map[string]permissionProject{}}, nil
	}
	if err != nil {
		return permissionFile{}, err
	}
	var header struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return permissionFile{}, fmt.Errorf("read permissions %s: %w", path, err)
	}
	if header.Version != permissionStoreVersion {
		return permissionFile{}, fmt.Errorf("unsupported permission store version %d in %s (expected %d); move the old file aside and approve the required permissions again", header.Version, path, permissionStoreVersion)
	}
	var f permissionFile
	if err := jsonutil.Decode(data, &f, strings.ToUpper); err != nil {
		return permissionFile{}, fmt.Errorf("invalid permissions %s: %w", path, err)
	}
	if err := f.validate(root); err != nil {
		return permissionFile{}, fmt.Errorf("invalid permissions %s: %w", path, err)
	}
	return f, nil
}

func (f permissionFile) validate(root string) error {
	if f.Projects == nil {
		return errors.New("permission store requires projects")
	}
	for name, project := range f.Projects {
		if !filepath.IsAbs(name) || name != root {
			return fmt.Errorf("unexpected project scope %q; expected %q; move the incompatible permission file aside and approve the required permissions again", name, root)
		}
		for _, digest := range slices.Concat(project.RoleLaunches, project.NextRoleLaunches) {
			raw, err := hex.DecodeString(digest)
			if err != nil || len(raw) != sha256.Size || strings.ToLower(digest) != digest {
				return fmt.Errorf("invalid role_mcp_launches fingerprint %q", digest)
			}
		}
		for i, g := range project.Grants {
			if err := g.validate(root); err != nil {
				return fmt.Errorf("invalid capability_grants[%d]: %w", i, err)
			}
		}
		for i, rule := range project.Rules {
			if err := validateStoredRule(rule); err != nil {
				return fmt.Errorf("invalid rules[%d]: %w", i, err)
			}
			if rule.Workspace != root {
				return fmt.Errorf("rules[%d] belongs to another workspace", i)
			}
		}
		for i, w := range project.Workspaces {
			if !filepath.IsAbs(w.Path) || filepath.Clean(w.Path) != w.Path || w.FileOnly == nil || (w.Access != "read-write" && w.Access != "read-only") {
				return fmt.Errorf("invalid workspaces[%d] path, mode or file_only", i)
			}
		}
	}
	return nil
}

func savePermissionFile(path string, f permissionFile) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	return fs.WritePrivateAtomic(path, data)
}

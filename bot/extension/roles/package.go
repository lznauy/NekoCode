package roles

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
	"nekocode/mode"
	"nekocode/protocol"
	"nekocode/util/fs"
)

//go:embed builtin/*/role.yaml
var embeddedRoles embed.FS

var roleSources = []string{"builtin", "project", "user"}

type SkillRef struct {
	Use      string `yaml:"use"`
	Load     string `yaml:"load"`
	Required *bool  `yaml:"required"`
}

type MCPRef struct {
	Use      string   `yaml:"use"`
	Tools    []string `yaml:"tools"`
	Required *bool    `yaml:"required"`
}

// Qualified skills use a directory name and the skill command's name, which
// can include punctuation and non-ASCII characters.
func validSkillDirectory(name string) bool {
	return filepath.IsLocal(name) && name != "." && !strings.ContainsAny(name, `/\`) &&
		!strings.ContainsFunc(name, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

// yaml.v3 drops null items when decoding slices of structs. Keep the nodes
// for a shape check so an unfinished dependency cannot silently disappear.
func validateDependencyLists(data []byte, skills int, services int) error {
	var declarations struct {
		Skills yaml.Node
		MCP    yaml.Node
	}
	if err := yaml.Unmarshal(data, &declarations); err != nil {
		return err
	}
	for _, list := range []struct {
		name  string
		node  *yaml.Node
		count int
	}{{"skills", &declarations.Skills, skills}, {"mcp", &declarations.MCP, services}} {
		n := list.node
		if n.Kind == 0 {
			continue
		}
		if n.Kind == yaml.AliasNode {
			n = n.Alias
		}
		if n.Kind != yaml.SequenceNode || n.ShortTag() != "!!seq" || len(n.Content) != list.count {
			return fmt.Errorf("%s must be an array of dependency declarations", list.name)
		}
	}
	return nil
}

// Package holds the declarations used to bind one v2 execution.
type Package struct {
	Manifest        RoleFile
	Digest          [32]byte
	Dir             string
	Skills          []SkillRef
	MCP             []MCPRef
	AllowTaskSkills bool `json:",omitempty"`
}

func (p *Package) UsesMCPSource(source string) bool {
	for _, ref := range p.MCP {
		if strings.HasPrefix(ref.Use, source+"/") {
			return true
		}
	}
	return false
}

// MCPServerName scopes private connections and their permission targets to
// the owning package. Shared connections keep their existing identities.
func (p *Package) MCPServerName(ref string) string {
	name, private := strings.CutPrefix(ref, "self/")
	if !private {
		return ref
	}
	owner := strings.ReplaceAll(p.Manifest.ID, "/", ":")
	if owner == "" {
		owner = fmt.Sprintf("file:%x", sha256.Sum256([]byte(p.Manifest.Path)))
	}
	return "self/" + owner + "/" + name
}

type RoleFile struct {
	ID          string
	Name        string
	Description string
	Path        string
}

type Catalog struct {
	Profiles []Profile
	Errors   map[string]string
}

type roleHeader struct {
	Version     yaml.Node `yaml:"schema_version"`
	ID          string    `yaml:"id"`
	Name        string    `yaml:"name"`
	Description string    `yaml:"description"`
}

func roleDirectory(project, source string) string {
	if source == "project" {
		return filepath.Join(project, ".nekocode", "roles")
	}
	return filepath.Join(fs.NekocodeHome(), "roles")
}

// roleSourceFS supplies directory metadata. Manifest reads keep disk packages
// anchored with OpenDir and read embedded bytes directly from the binary.
func roleSourceFS(project, source string) (root iofs.FS, base, dir string) {
	if source == "builtin" {
		return embeddedRoles, "builtin", "builtin"
	}
	dir = roleDirectory(project, source)
	return os.DirFS(dir), ".", dir
}

func Discover(project string) Catalog {
	c := Catalog{Errors: make(map[string]string)}
	for _, source := range roleSources {
		root, base, dir := roleSourceFS(project, source)
		entries, err := iofs.ReadDir(root, base)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			c.Errors[source] = err.Error()
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			id := source + "/" + entry.Name()
			path := filepath.Join(dir, entry.Name(), "role.yaml")
			f := RoleFile{ID: id, Path: path}
			profile, err := f.Load(nil)
			if err != nil {
				c.Errors[id] = err.Error()
				continue
			}
			c.Profiles = append(c.Profiles, profile)
		}
	}
	return c
}

var errUnknownRole = errors.New("unknown role")

// LookupFile opens only the selected directory. Check all sources for a
// short name, including malformed packages, so ambiguity requires a qualified ID.
func LookupFile(project, selector string) (RoleFile, error) {
	return resolveFile(selector, func(source, name string) (RoleFile, bool, error) {
		root, base, dir := roleSourceFS(project, source)
		info, err := iofs.Lstat(root, path.Join(base, name))
		if errors.Is(err, os.ErrNotExist) || err == nil && !info.IsDir() {
			return RoleFile{}, false, nil
		}
		return RoleFile{ID: source + "/" + name, Path: filepath.Join(dir, name, "role.yaml")}, true, err
	})
}

// LookupFile applies the same selection rules to the manager's last published catalog.
func (c Catalog) LookupFile(selector string) (RoleFile, error) {
	file, err := resolveFile(selector, func(source, name string) (RoleFile, bool, error) {
		if msg, failed := c.Errors[source]; failed {
			return RoleFile{}, false, fmt.Errorf("%s: %s", source, msg)
		}
		id := source + "/" + name
		for _, profile := range c.Profiles {
			if profile.Name == id {
				return profile.Package.Manifest, true, nil
			}
		}
		_, invalid := c.Errors[id]
		return RoleFile{ID: id}, invalid, nil
	})
	if err == nil && c.Errors[file.ID] != "" {
		return RoleFile{}, errors.New(c.Errors[file.ID])
	}
	return file, err
}

func resolveFile(selector string, lookup func(source, name string) (RoleFile, bool, error)) (RoleFile, error) {
	name := selector
	sources := roleSources
	if source, id, qualified := strings.Cut(selector, "/"); qualified {
		if !slices.Contains(sources, source) {
			return RoleFile{}, fmt.Errorf("%w %q", errUnknownRole, selector)
		}
		name, sources = id, []string{source}
	}
	if !validName.MatchString(name) {
		return RoleFile{}, fmt.Errorf("%w %q", errUnknownRole, selector)
	}
	var found RoleFile
	for _, source := range sources {
		file, exists, err := lookup(source, name)
		if err != nil {
			return RoleFile{}, err
		}
		if !exists {
			continue
		}
		if found.ID != "" {
			return RoleFile{}, fmt.Errorf("ambiguous role %q; use %s or %s", selector, found.ID, file.ID)
		}
		found = file
	}
	if found.ID == "" {
		return RoleFile{}, fmt.Errorf("%w %q", errUnknownRole, selector)
	}
	return found, nil
}

func LoadMain(project, selector string, hasTool func(string) bool) (Profile, error) {
	file, err := mainRoleFile(project, selector)
	if err != nil {
		return Profile{}, err
	}
	p, err := file.Load(hasTool)
	if err != nil {
		return Profile{}, err
	}
	if err := p.CheckMain(); err != nil {
		return Profile{}, err
	}
	return p, nil
}

func mainRoleFile(project, selector string) (RoleFile, error) {
	source, short, _ := strings.Cut(selector, "/")
	if validName.MatchString(selector) || (slices.Contains(roleSources, source) && validName.MatchString(short)) {
		return LookupFile(project, selector)
	}
	path := selector
	if !filepath.IsAbs(path) {
		path = filepath.Join(project, path)
	}
	if filepath.Base(path) == "role.yaml" {
		// Resolve a package path and its qualified ID to the same actor.
		dir := filepath.Dir(filepath.Clean(path))
		for _, source := range []string{"project", "user"} {
			if filepath.Dir(dir) == roleDirectory(project, source) {
				file, err := LookupFile(project, source+"/"+filepath.Base(dir))
				if err == nil {
					return file, nil
				}
				if !errors.Is(err, errUnknownRole) {
					return RoleFile{}, err
				}
			}
		}
	}
	return RoleFile{Path: path}, nil
}

// OpenDir anchors a discovered package beneath its source directory even if
// its directory entry was replaced after discovery.
func (f RoleFile) OpenDir() (*os.Root, error) {
	if strings.HasPrefix(f.ID, "builtin/") {
		return nil, fmt.Errorf("embedded role %s has no disk directory", f.ID)
	}
	dir := filepath.Dir(f.Path)
	if f.ID == "" {
		return os.OpenRoot(dir)
	}
	roles, err := os.OpenRoot(filepath.Dir(dir))
	if err != nil {
		return nil, err
	}
	defer roles.Close()
	return roles.OpenRoot(filepath.Base(dir))
}

func (f RoleFile) read() ([]byte, error) {
	if strings.HasPrefix(f.ID, "builtin/") {
		return embeddedRoles.ReadFile(f.ID + "/role.yaml")
	}
	root, err := f.OpenDir()
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return fs.ReadRegularFileAt(context.Background(), root, filepath.Base(f.Path), 1<<20)
}

func (p *Package) CheckManifest() error {
	data, err := p.Manifest.read()
	if err != nil {
		return err
	}
	if sha256.Sum256(data) != p.Digest {
		return fmt.Errorf("role manifest %s changed; reopen the role to apply its new configuration", p.Manifest.Path)
	}
	return nil
}

func (f RoleFile) Load(hasTool func(string) bool) (Profile, error) {
	data, err := f.read()
	if err != nil {
		return Profile{}, err
	}
	p, err := parsePackage(data, f, hasTool)
	if err != nil {
		return Profile{}, fmt.Errorf("%s: %w", f.Path, err)
	}
	return p, nil
}

func parsePackage(data []byte, file RoleFile, hasTool func(string) bool) (Profile, error) {
	var doc struct {
		roleHeader   `yaml:",inline"`
		Instructions string     `yaml:"instructions"`
		Model        string     `yaml:"model"`
		Tools        yaml.Node  `yaml:"tools"`
		Skills       []SkillRef `yaml:"skills"`
		MCP          []struct {
			Use      string    `yaml:"use"`
			Tools    yaml.Node `yaml:"tools"`
			Required *bool     `yaml:"required"`
		} `yaml:"mcp"`
		MaxSteps yaml.Node `yaml:"max_steps"`
		A2A      roleA2A   `yaml:"a2a"`
		RunAs    struct {
			Main      struct{} `yaml:"main"`
			Delegated struct {
				Isolation       string `yaml:"isolation"`
				AllowTaskSkills bool   `yaml:"allow_task_skills"`
			} `yaml:"delegated"`
		} `yaml:"run_as"`
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&doc); err != nil {
		return Profile{}, err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return Profile{}, fmt.Errorf("role requires one YAML document")
	}
	version, err := roleInteger("schema_version", &doc.Version)
	if err != nil || version != 2 {
		return Profile{}, fmt.Errorf("expected schema_version 2")
	}
	if !validName.MatchString(doc.ID) || strings.TrimSpace(doc.Instructions) == "" {
		return Profile{}, fmt.Errorf("valid id and instructions are required")
	}
	publicSkills, err := doc.A2A.publicSkills()
	if err != nil {
		return Profile{}, err
	}
	if err := validateDependencyLists(data, len(doc.Skills), len(doc.MCP)); err != nil {
		return Profile{}, err
	}
	if file.ID != "" {
		file.Name, file.Description = doc.Name, doc.Description
	}
	pkg := &Package{Manifest: file, Digest: sha256.Sum256(data), Skills: doc.Skills, AllowTaskSkills: doc.RunAs.Delegated.AllowTaskSkills}
	if doc.MCP != nil {
		pkg.MCP = make([]MCPRef, 0, len(doc.MCP))
	}
	if filepath.Base(file.Path) == "role.yaml" {
		if !strings.HasPrefix(file.ID, "builtin/") {
			pkg.Dir = filepath.Dir(file.Path)
		}
		if filepath.Base(filepath.Dir(file.Path)) != doc.ID {
			return Profile{}, fmt.Errorf("id %q must match package directory", doc.ID)
		}
	}
	p := Profile{PublicSkills: publicSkills, Package: pkg, Name: doc.ID, DisplayName: doc.Name, Description: doc.Description, SystemPrompt: strings.TrimSpace(doc.Instructions), Model: strings.TrimSpace(doc.Model), Isolation: doc.RunAs.Delegated.Isolation}
	if file.ID != "" {
		if !strings.HasSuffix(file.ID, "/"+doc.ID) {
			return Profile{}, fmt.Errorf("role identity changed")
		}
		p.Name = file.ID
	}
	// Only the trusted embedded identity receives the coordinator-only policy.
	if file.ID == ExecutorID {
		p.RequiredRole = mode.Coordinator
	}
	if p.DisplayName == "" {
		p.DisplayName = doc.ID
	}
	p.MaxSteps, err = roleInteger("max_steps", &doc.MaxSteps)
	if err != nil || p.MaxSteps < 0 || p.MaxSteps > MaxSteps {
		return Profile{}, fmt.Errorf("invalid max_steps")
	}
	if p.Isolation != "" && p.Isolation != "shared" && p.Isolation != "worktree" {
		return Profile{}, fmt.Errorf("invalid delegated isolation %q", p.Isolation)
	}
	names, err := roleNames("tools", &doc.Tools)
	if err != nil {
		return Profile{}, err
	}
	for _, ref := range names {
		name, ok := strings.CutPrefix(ref, "builtin/")
		if !ok || !validName.MatchString(name) {
			return Profile{}, fmt.Errorf("unknown builtin tool %q", ref)
		}
		switch name {
		case "skill", "capability", "a2a_agents", "a2a_task", "agent_profiles", "nekocode_submit_result", "task", "task_batch", "task_list", "task_result", "task_submit", "task_cancel":
			return Profile{}, fmt.Errorf("reserved runtime tool %q", name)
		}
		tools := []string{name}
		if name == protocol.LegacyTodoWriteTool {
			tools = []string{protocol.TodoCreateTool, protocol.TodoUpdateTool}
		}
		for _, tool := range tools {
			if hasTool != nil && !hasTool(tool) {
				return Profile{}, fmt.Errorf("unknown builtin tool %q", "builtin/"+tool)
			}
			if !slices.Contains(p.Tools, tool) {
				p.Tools = append(p.Tools, tool)
			}
		}
	}
	seen := map[string]bool{}
	for i, ref := range pkg.Skills {
		source, name, _ := strings.Cut(ref.Use, "/")
		if !validSkillDirectory(name) || !slices.Contains([]string{"user", "project", "self", "builtin"}, source) || source == "self" && pkg.Dir == "" || seen[ref.Use] {
			return Profile{}, fmt.Errorf("invalid or duplicate skills[%d].use %q", i, ref.Use)
		}
		seen[ref.Use] = true
		if ref.Load != "" && ref.Load != "always" && ref.Load != "on_demand" {
			return Profile{}, fmt.Errorf("invalid skills[%d].load %q", i, ref.Load)
		}
	}
	clear(seen)
	for i, decl := range doc.MCP {
		methods, err := roleNames(fmt.Sprintf("mcp[%d].tools", i), &decl.Tools)
		if err != nil {
			return Profile{}, err
		}
		ref := MCPRef{Use: decl.Use, Tools: methods, Required: decl.Required}
		source, name, _ := strings.Cut(ref.Use, "/")
		// A server name is a key in mcpServers, not a role or directory ID.
		if name == "" || name != strings.TrimSpace(name) || (!slices.Contains([]string{"user", "project", "self"}, source) || source == "self" && pkg.Dir == "") || seen[ref.Use] || len(ref.Tools) == 0 {
			return Profile{}, fmt.Errorf("invalid or duplicate mcp[%d] reference %q; select a user, project, or package service and its methods", i, ref.Use)
		}
		seen[ref.Use] = true
		for _, method := range ref.Tools {
			if strings.TrimSpace(method) == "" || strings.TrimSpace(method) != method || strings.ContainsAny(method, "*?") {
				return Profile{}, fmt.Errorf("invalid mcp[%d] method %q", i, method)
			}
		}
		pkg.MCP = append(pkg.MCP, ref)
	}
	return p, nil
}

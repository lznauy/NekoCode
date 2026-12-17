package roles

import (
	"context"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	iofs "io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"nekocode/internal/cleanup"
	"nekocode/internal/fs"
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
	defer cleanup.Close(roles)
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
	defer cleanup.Close(root)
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

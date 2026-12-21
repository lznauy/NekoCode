package roles

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"nekocode/agent/mode"
	"nekocode/protocol"
	"nekocode/tools/composeconfig"
)

var validName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

type roleManifest struct {
	Version         yaml.Node                       `yaml:"schema_version"`
	ID              string                          `yaml:"id"`
	Name            string                          `yaml:"name"`
	Description     string                          `yaml:"description"`
	Instructions    string                          `yaml:"instructions"`
	Model           string                          `yaml:"model"`
	Tools           yaml.Node                       `yaml:"tools"`
	Skills          yaml.Node                       `yaml:"skills"`
	MCP             yaml.Node                       `yaml:"mcp"`
	ComposeScripts  map[string]composeconfig.Script `yaml:"compose_scripts"`
	ComposeRecords  bool                            `yaml:"compose_records"`
	ComposeMaxCalls yaml.Node                       `yaml:"compose_max_calls"`
	MaxTokens       yaml.Node                       `yaml:"max_tokens"`
	MaxSteps        yaml.Node                       `yaml:"max_steps"`
	A2A             roleA2A                         `yaml:"a2a"`
	RunAs           struct {
		Main      struct{} `yaml:"main"`
		Delegated struct {
			Isolation       string `yaml:"isolation"`
			AllowTaskSkills bool   `yaml:"allow_task_skills"`
		} `yaml:"delegated"`
	} `yaml:"run_as"`
}

func parsePackage(data []byte, file RoleFile, hasTool func(string) bool) (Profile, error) {
	var doc roleManifest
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

	profile, err := doc.profile(file, sha256.Sum256(data))
	if err != nil {
		return Profile{}, err
	}
	if profile.PublicSkills, err = doc.A2A.publicSkills(); err != nil {
		return Profile{}, err
	}
	if err := doc.applyLimits(&profile); err != nil {
		return Profile{}, err
	}
	if profile.Tools, err = doc.builtinTools(hasTool); err != nil {
		return Profile{}, err
	}
	if err := profile.Package.loadSkills(&doc.Skills); err != nil {
		return Profile{}, err
	}
	if err := profile.Package.loadMCP(&doc.MCP); err != nil {
		return Profile{}, err
	}
	return profile, nil
}

func (doc *roleManifest) profile(file RoleFile, digest [32]byte) (Profile, error) {
	if file.ID != "" {
		file.Name, file.Description = doc.Name, doc.Description
	}
	pkg := &Package{Manifest: file, Digest: digest, AllowTaskSkills: doc.RunAs.Delegated.AllowTaskSkills}
	if filepath.Base(file.Path) == "role.yaml" {
		if !strings.HasPrefix(file.ID, "builtin/") {
			pkg.Dir = filepath.Dir(file.Path)
		}
		if filepath.Base(filepath.Dir(file.Path)) != doc.ID {
			return Profile{}, fmt.Errorf("id %q must match package directory", doc.ID)
		}
	}
	p := Profile{
		Package: pkg, Name: doc.ID, DisplayName: doc.Name, Description: doc.Description,
		SystemPrompt: strings.TrimSpace(doc.Instructions), Model: strings.TrimSpace(doc.Model),
		Isolation: doc.RunAs.Delegated.Isolation, ComposeRecords: doc.ComposeRecords, ComposeScripts: doc.ComposeScripts,
	}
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

	return p, nil
}

func (doc *roleManifest) applyLimits(p *Profile) error {
	if err := composeconfig.Validate(doc.ComposeScripts, validName.MatchString); err != nil {
		return err
	}
	if doc.ComposeMaxCalls.Kind != 0 {
		n, err := roleInteger("compose_max_calls", &doc.ComposeMaxCalls)
		if err != nil || n < 1 || n > composeconfig.MaxCalls {
			return fmt.Errorf("compose_max_calls must be between 1 and %d", composeconfig.MaxCalls)
		}
		p.ComposeMaxCalls = n
	}
	if doc.MaxTokens.Kind != 0 {
		n, e := roleInteger("max_tokens", &doc.MaxTokens)
		if e != nil || n < 0 {
			return fmt.Errorf("invalid max_tokens")
		}
		p.MaxTokens = &n
	}
	var err error
	p.MaxSteps, err = roleInteger("max_steps", &doc.MaxSteps)
	if err != nil || p.MaxSteps < 0 || p.MaxSteps > MaxSteps {
		return fmt.Errorf("invalid max_steps")
	}
	if p.Isolation != "" && p.Isolation != "shared" && p.Isolation != "worktree" {
		return fmt.Errorf("invalid delegated isolation %q", p.Isolation)
	}

	return nil
}

func (doc *roleManifest) builtinTools(hasTool func(string) bool) ([]string, error) {
	names, err := roleNames("tools", &doc.Tools)
	if err != nil {
		return nil, err
	}
	var selected []string
	for _, ref := range names {
		name, ok := strings.CutPrefix(ref, "builtin/")
		if !ok || !validName.MatchString(name) {
			return nil, fmt.Errorf("unknown builtin tool %q", ref)
		}
		switch name {
		case "skill", "capability", "a2a_agents", "a2a_task", "agent_profiles", protocol.SubmitResultTool, "task", "task_batch", "task_list", "task_result", "task_submit", "task_cancel", "worktree_diff", "worktree_verify", "worktree_apply", "worktree_remove":
			return nil, fmt.Errorf("reserved runtime tool %q", name)
		}
		tools := []string{name}
		if name == protocol.LegacyTodoWriteTool {
			tools = []string{protocol.TodoCreateTool, protocol.TodoUpdateTool}
		}
		for _, tool := range tools {
			if hasTool != nil && !hasTool(tool) {
				return nil, fmt.Errorf("unknown builtin tool %q", "builtin/"+tool)
			}
			if !slices.Contains(selected, tool) {
				selected = append(selected, tool)
			}
		}
	}

	return selected, nil
}

// Keep the sequence node until we can distinguish missing, empty and null.
// yaml.v3 skips null items in a struct slice, so also check the item count.
func declarations[T any](field string, node *yaml.Node) ([]T, error) {
	if node.Kind == 0 {
		return nil, nil
	}
	if node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	if node.Kind != yaml.SequenceNode || node.ShortTag() != "!!seq" {
		return nil, fmt.Errorf("%s must be an array of dependency declarations", field)
	}
	var refs []T
	if err := node.Decode(&refs); err != nil {
		return nil, err
	}
	if len(refs) != len(node.Content) {
		return nil, fmt.Errorf("%s must contain only dependency declarations", field)
	}
	return refs, nil
}

// Node.Decode does not inherit KnownFields. Capture any undeclared keys
// explicitly so misspelled permissions cannot fall back to defaults.
type skillDeclaration struct {
	SkillRef `yaml:",inline"`
	Unknown  map[string]yaml.Node `yaml:",inline"`
}

type serviceDeclaration struct {
	Use      string               `yaml:"use"`
	Tools    yaml.Node            `yaml:"tools"`
	Required *bool                `yaml:"required"`
	Unknown  map[string]yaml.Node `yaml:",inline"`
}

// Skills and MCP share the same three file sources. Inline and built-in
// manifests cannot select private files without a package directory.
func (pkg *Package) dependencyName(ref string) string {
	source, name, _ := strings.Cut(ref, "/")
	if source == "user" || source == "project" || source == "self" && pkg.Dir != "" {
		return name
	}
	return ""
}

func (pkg *Package) loadSkills(node *yaml.Node) error {
	refs, err := declarations[skillDeclaration]("skills", node)
	if err != nil || refs == nil {
		return err
	}
	pkg.Skills = make([]SkillRef, len(refs))
	seen := make(map[string]bool, len(refs))
	for i, ref := range refs {
		for key := range ref.Unknown {
			return fmt.Errorf("unknown skills[%d] field %q", i, key)
		}
		name, builtin := strings.CutPrefix(ref.Use, "builtin/")
		if !builtin {
			name = pkg.dependencyName(ref.Use)
		}
		if !validSkillDirectory(name) || seen[ref.Use] {
			return fmt.Errorf("invalid or duplicate skills[%d].use %q", i, ref.Use)
		}
		seen[ref.Use] = true
		if ref.Load != "" && ref.Load != "always" && ref.Load != "on_demand" {
			return fmt.Errorf("invalid skills[%d].load %q", i, ref.Load)
		}
		pkg.Skills[i] = ref.SkillRef
	}
	return nil
}

func (pkg *Package) loadMCP(node *yaml.Node) error {
	refs, err := declarations[serviceDeclaration]("mcp", node)
	if err != nil || refs == nil {
		return err
	}
	pkg.MCP = make([]MCPRef, len(refs))
	seen := make(map[string]bool, len(refs))
	for i, decl := range refs {
		for key := range decl.Unknown {
			return fmt.Errorf("unknown mcp[%d] field %q", i, key)
		}
		methods, err := roleNames(fmt.Sprintf("mcp[%d].tools", i), &decl.Tools)
		if err != nil {
			return err
		}
		ref := MCPRef{Use: decl.Use, Tools: methods, Required: decl.Required}
		// A server name is a key in mcpServers, not a role or directory ID.
		if !protocol.ValidMCPServerName(pkg.dependencyName(ref.Use)) || seen[ref.Use] || len(ref.Tools) == 0 {
			return fmt.Errorf("invalid or duplicate mcp[%d] reference %q; select a user, project, or package service and its methods", i, ref.Use)
		}
		seen[ref.Use] = true
		for _, method := range ref.Tools {
			if strings.TrimSpace(method) == "" || strings.TrimSpace(method) != method || strings.ContainsAny(method, "*?") {
				return fmt.Errorf("invalid mcp[%d] method %q", i, method)
			}
		}
		pkg.MCP[i] = ref
	}
	return nil
}

// Inspect YAML types before decoding: yaml.v3 otherwise truncates floats and
// treats a null allowlist as an omitted field, which inherits the base tools.
func roleInteger(field string, node *yaml.Node) (int, error) {
	if node.Kind == 0 {
		return 0, nil
	}
	if node.ShortTag() != "!!int" {
		return 0, fmt.Errorf("%s must be an integer", field)
	}
	var n int
	err := node.Decode(&n)
	return n, err
}

func roleNames(field string, node *yaml.Node) ([]string, error) {
	if node.Kind == 0 {
		return nil, nil
	}
	if node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	if node.Kind != yaml.SequenceNode || node.ShortTag() != "!!seq" {
		return nil, fmt.Errorf("%s must be an array of names", field)
	}
	names := make([]string, 0, len(node.Content))
	for _, item := range node.Content {
		if item.Kind == yaml.AliasNode {
			item = item.Alias
		}
		if item.Kind != yaml.ScalarNode || item.ShortTag() != "!!str" {
			return nil, fmt.Errorf("%s must contain only string names", field)
		}
		names = append(names, item.Value)
	}
	return names, nil
}

// Pointers preserve null list entries that yaml.v3 skips in a struct slice.
type roleA2A struct {
	Skills []*struct {
		ID, Name, Description string
		Tags                  yaml.Node
	} `yaml:"skills"`
}

func (a roleA2A) publicSkills() ([]PublicSkill, error) {
	if a.Skills == nil {
		return nil, nil
	}
	skills := make([]PublicSkill, 0, len(a.Skills))
	seen := make(map[string]bool)
	for i, skill := range a.Skills {
		if skill == nil {
			return nil, fmt.Errorf("a2a.skills[%d] must be a public skill declaration", i)
		}
		tags, err := roleNames(fmt.Sprintf("a2a.skills[%d].tags", i), &skill.Tags)
		if err != nil {
			return nil, err
		}
		if !validName.MatchString(skill.ID) || seen[skill.ID] || strings.TrimSpace(skill.Name) == "" || strings.TrimSpace(skill.Description) == "" || len(tags) == 0 {
			return nil, fmt.Errorf("invalid or duplicate public A2A skill %q: supply id, name, description and tags", skill.ID)
		}
		for _, tag := range tags {
			if strings.TrimSpace(tag) == "" {
				return nil, fmt.Errorf("empty tag in skill %q", skill.ID)
			}
		}
		seen[skill.ID] = true
		skills = append(skills, PublicSkill{ID: skill.ID, Name: skill.Name, Description: skill.Description, Tags: tags})
	}
	return skills, nil
}

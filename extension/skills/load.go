package skills

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"nekocode/internal/yaml"

	goyaml "gopkg.in/yaml.v3"
)

// This file is the skill acquisition pipeline: discover SKILL.md files on
// disk (or embed the bundled one), read them, and parse them into Skill
// values.

// --- Discovery ---

func discoverSkills(dirs []string) []string {
	seen := make(map[string]bool)
	var paths []string
	for _, dir := range dirs {
		absDir, err := filepath.Abs(dir)
		if err != nil {
			continue
		}
		_ = filepath.Walk(absDir, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				return nil
			}
			if strings.EqualFold(info.Name(), "skill.md") {
				abs, _ := filepath.Abs(path)
				if !seen[abs] {
					seen[abs] = true
					paths = append(paths, abs)
				}
				return filepath.SkipDir
			}
			return nil
		})
	}
	// Walk is lexical within a directory; preserve directory precedence.
	return paths
}

// --- Loading ---

func loadSkill(path string) (*Skill, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}
	sk, err := parseSkillContent(string(data))
	if err != nil {
		return nil, err
	}

	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("resolve skill files: %w", err)
	}
	sk.Dir = filepath.Dir(realPath)
	sk.Files = auxiliaryFiles(sk.Dir)
	return sk, nil
}

func auxiliaryFiles(dir string) []string {
	var files []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		name := d.Name()
		if strings.EqualFold(name, "skill.md") || name == ".gitignore" || name == "README.md" || name == "LICENSE" {
			return nil
		}
		files = append(files, p)
		return nil
	})
	return files
}

// --- Parsing ---

type frontmatter struct {
	Name                   string                 `yaml:"name"`
	Description            string                 `yaml:"description"`
	Context                string                 `yaml:"context"`
	DisableModelInvocation bool                   `yaml:"disable-model-invocation"`
	Extra                  map[string]goyaml.Node `yaml:",inline"`
}

func parseSkillContent(content string) (*Skill, error) {
	fm, body, err := parseFrontmatter(content)
	if err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	if fm.Name == "" || strings.TrimSpace(fm.Description) == "" {
		return nil, fmt.Errorf("missing required field: name or description")
	}
	if strings.IndexFunc(fm.Name, unicode.IsSpace) >= 0 {
		return nil, fmt.Errorf("invalid skill name %q: must be usable as a $ command identifier and cannot contain whitespace", fm.Name)
	}
	return &Skill{
		Name:                   fm.Name,
		Description:            fm.Description,
		Content:                body,
		Context:                fm.Context,
		DisableModelInvocation: fm.DisableModelInvocation,
	}, nil
}

func parseFrontmatter(content string) (*frontmatter, string, error) {
	yamlBytes, body, err := yaml.ParseYAMLFrontmatter(content)
	if err != nil {
		return nil, "", err
	}
	var fm frontmatter
	if err := goyaml.Unmarshal(yamlBytes, &fm); err != nil {
		return nil, "", fmt.Errorf("invalid YAML: %w", err)
	}
	for _, key := range []string{"allowed-tools", "agent", "max_steps", "context_window"} {
		if _, exists := fm.Extra[key]; exists {
			return nil, "", fmt.Errorf("unsupported execution field %q; configure execution limits in an Agent Profile", key)
		}
	}
	if fm.Context != "" && fm.Context != "inline" {
		return nil, "", fmt.Errorf("unsupported context %q; only inline is supported", fm.Context)
	}
	return &fm, body, nil
}

// --- Bundled ---

//go:embed bundled/meta/SKILL.md
var bundledMetaContent string

//go:embed bundled/hunt/SKILL.md
var bundledHuntContent string

//go:embed bundled/think/SKILL.md
var bundledThinkContent string

//go:embed bundled/check/SKILL.md
var bundledCheckContent string

func bundledSkills() []*Skill {
	contents := []string{
		bundledMetaContent,
		bundledHuntContent,
		bundledThinkContent,
		bundledCheckContent,
	}
	sk := make([]*Skill, 0, len(contents))
	for _, content := range contents {
		parsed, err := parseSkillContent(content)
		if err == nil {
			sk = append(sk, parsed)
		}
	}
	return sk
}

// ParseContent validates skill text without registering it or reading auxiliary
// files. Diagnostic consumers share exactly the runtime frontmatter contract.
func ParseContent(content string) (*Skill, error) { return parseSkillContent(content) }

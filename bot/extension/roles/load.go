package roles

import (
	"fmt"
	"regexp"
	"strings"

	goyaml "gopkg.in/yaml.v3"
)

var validName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

// Inspect YAML types before decoding: yaml.v3 otherwise truncates floats and
// treats a null allowlist as an omitted field, which inherits the base tools.
func roleInteger(field string, node *goyaml.Node) (int, error) {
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

func roleNames(field string, node *goyaml.Node) ([]string, error) {
	if node.Kind == 0 {
		return nil, nil
	}
	if node.Kind == goyaml.AliasNode {
		node = node.Alias
	}
	if node.Kind != goyaml.SequenceNode || node.ShortTag() != "!!seq" {
		return nil, fmt.Errorf("%s must be an array of names", field)
	}
	names := make([]string, 0, len(node.Content))
	for _, item := range node.Content {
		if item.Kind == goyaml.AliasNode {
			item = item.Alias
		}
		if item.Kind != goyaml.ScalarNode || item.ShortTag() != "!!str" {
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
		Tags                  goyaml.Node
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

package skill

import (
	"context"
	"fmt"
	iofs "io/fs"
	"os"
	"path/filepath"
	"strings"

	"nekocode/util/fs"
)

// LoadSelected resolves a qualified reference without looking up the default
// short-name alias. Package files are opened relative to their owning root.
func LoadSelected(ctx context.Context, root *os.Root, ref string) (*Skill, error) {
	source, name, _ := strings.Cut(ref, "/")
	var selected *Skill
	if source == "builtin" {
		for _, sk := range bundledSkills() {
			if sk.Name == name {
				selected = sk
				break
			}
		}
		if selected == nil {
			return nil, os.ErrNotExist
		}
	} else {
		dir := filepath.Join("skills", name)
		data, err := fs.ReadRegularFileAt(ctx, root, filepath.Join(dir, "SKILL.md"), 1<<20)
		if err != nil {
			return nil, err
		}
		selected, err = parseSkillContent(string(data))
		if err != nil {
			return nil, err
		}
		if selected.Name != name {
			return nil, fmt.Errorf("skill %q declares name %q", ref, selected.Name)
		}
		selected.Dir = filepath.Join(root.Name(), dir)
		err = iofs.WalkDir(root.FS(), filepath.ToSlash(dir), func(path string, entry iofs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.Type().IsRegular() && !strings.EqualFold(entry.Name(), "SKILL.md") && entry.Name() != ".gitignore" && entry.Name() != "README.md" && entry.Name() != "LICENSE" {
				selected.Files = append(selected.Files, filepath.Join(root.Name(), filepath.FromSlash(path)))
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if selected.DisableModelInvocation {
		return nil, fmt.Errorf("skill %q is manual-only", ref)
	}
	selected.Name = ref
	return selected, nil
}

// UseSelected replaces the model catalog with just this execution's on-demand workflows.
func (m *Manager) UseSelected(skills []*Skill) {
	next := newRegistry()
	for _, sk := range skills {
		next.Register(sk)
		if previous, ok := m.Get(sk.Name); ok && m.reg.IsLoaded(sk.Name) && sk.SameWorkflow(previous) {
			next.MarkLoaded(sk.Name)
		}
	}
	m.reg = next
	m.RefreshList()
	if m.tools != nil && len(skills) == 0 {
		m.tools.Unregister("skill")
	} else {
		m.RegisterTool()
	}
}

func (m *Manager) Summary() string { return buildSkillListText(m.reg.List(), m.contextWindow) }

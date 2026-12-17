package indexer

import (
	"maps"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/mod/modfile"
)

func IsGoManifest(path string) bool {
	name := filepath.Base(path)
	return name == "go.mod" || name == "go.work"
}

type goModule struct {
	path, dir    string
	replacements map[string]string
	requires     []string
}

// A build's main modules choose replacements for their whole dependency graph.
// An indexed dependency can participate in more than one independent build.
type goBuild struct {
	main    map[string]string
	targets map[string]string
}

type goImportIndex struct {
	root     string
	packages map[string]int64
	owners   map[string]*goModule
	nearest  map[string]*goBuild
	builds   map[string][]*goBuild
}

func newGoImportIndex(root string, packages map[string]int64) *goImportIndex {
	i := &goImportIndex{
		root: root, packages: packages,
		owners: make(map[string]*goModule), nearest: make(map[string]*goBuild),
		builds: make(map[string][]*goBuild),
	}
	if root == "" || len(packages) == 0 {
		return i
	}
	for dir := range packages {
		i.module(dir)
		i.workspace(dir)
	}
	// When the project root itself is a standalone main module its replacement
	// directives also apply inside the local dependencies used by that build.
	if m := i.module(root); m != nil && i.workspace(root) == nil {
		i.registerBuild(&goBuild{main: map[string]string{m.path: m.dir}, targets: m.replacements})
	}
	return i
}

// Look up the nearest workspace for each source directory. A present but
// invalid nested go.work must not silently inherit an unrelated outer build.
func (i *goImportIndex) workspace(dir string) *goBuild {
	if w, ok := i.nearest[dir]; ok {
		return w
	}
	name := filepath.Join(dir, "go.work")
	data, err := ReadIndexFile(name)
	var w *goBuild
	if err == nil {
		if file, err := modfile.ParseWork(name, data, nil); err == nil {
			w = i.readWorkspace(dir, file)
			i.registerBuild(w)
		}
	} else if os.IsNotExist(err) && dir != i.root && dir != filepath.Dir(dir) {
		w = i.workspace(filepath.Dir(dir))
	}
	i.nearest[dir] = w
	return w
}

func (i *goImportIndex) localModule(dir string) *goModule {
	if m, ok := i.owners[dir]; ok {
		if m != nil && m.dir == dir {
			return m
		}
		return nil
	}
	// Workspace members and requirements may contain only a manifest.
	// Restrict discovery to manifests inside the indexed tree.
	path, err := filepath.EvalSymlinks(filepath.Join(dir, "go.mod"))
	if err != nil || filepath.Base(path) != "go.mod" {
		return nil
	}
	rel, err := filepath.Rel(i.root, path)
	if err != nil || !filepath.IsLocal(rel) {
		return nil
	}
	dir = filepath.Dir(path)
	if m := i.module(dir); m != nil && m.dir == dir {
		return m
	}
	return nil
}

func (i *goImportIndex) readWorkspace(dir string, file *modfile.WorkFile) *goBuild {
	w := &goBuild{main: make(map[string]string), targets: make(map[string]string)}
	complete := true
	for _, use := range file.Use {
		m := i.localModule(manifestDir(dir, use.Path))
		if m == nil {
			complete = false
			continue
		}
		mergeReplacement(w.main, m.path, m.dir)
		for path, target := range m.replacements {
			mergeReplacement(w.targets, path, target)
		}
	}
	if !complete {
		// An unindexed member can conflict with any go.mod replacement.
		for path := range w.targets {
			w.targets[path] = ""
		}
	}
	maps.Copy(w.targets, localReplacements(dir, file.Replace))
	return w
}

func (i *goImportIndex) registerBuild(b *goBuild) {
	var pending []string
	for _, dir := range b.main {
		pending = append(pending, dir)
	}
	visited := make(map[string]bool)
	for len(pending) > 0 {
		dir := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if dir == "" || visited[dir] {
			continue
		}
		visited[dir] = true
		m := i.localModule(dir)
		if m == nil {
			continue
		}
		i.builds[m.dir] = append(i.builds[m.dir], b)
		for _, path := range m.requires {
			if dir := b.targets[path]; dir != "" && b.main[path] == "" {
				pending = append(pending, dir)
			}
		}
	}
}

func manifestDir(base, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(base, filepath.FromSlash(path))
}

func localReplacements(dir string, replacements []*modfile.Replace) map[string]string {
	local := make(map[string]string)
	for _, entry := range replacements {
		// Without a selected module version, a version-specific rule makes
		// the destination uncertain, regardless of directive order.
		target := ""
		if entry.Old.Version == "" && entry.New.Version == "" {
			target = manifestDir(dir, entry.New.Path)
		}
		mergeReplacement(local, entry.Old.Path, target)
	}
	return local
}

func mergeReplacement(targets map[string]string, path, target string) {
	if prev, ok := targets[path]; ok && prev != target {
		target = ""
	}
	targets[path] = target
}

// Find the nearest go.mod once per directory. A nested module is a distinct
// namespace even if it lives under a directory of an enclosing module.
func (i *goImportIndex) module(dir string) *goModule {
	if m, ok := i.owners[dir]; ok {
		return m
	}
	name := filepath.Join(dir, "go.mod")
	data, err := ReadIndexFile(name)
	var m *goModule
	if err == nil {
		if file, err := modfile.Parse(name, data, nil); err == nil && file.Module != nil {
			m = &goModule{path: file.Module.Mod.Path, dir: dir, replacements: localReplacements(dir, file.Replace)}
			for _, r := range file.Require {
				m.requires = append(m.requires, r.Mod.Path)
			}
		}
	} else if os.IsNotExist(err) && dir != i.root && dir != filepath.Dir(dir) {
		m = i.module(filepath.Dir(dir))
	}
	i.owners[dir] = m
	return m
}

func (i *goImportIndex) target(fromDir, path string) int64 {
	from := i.owners[fromDir]
	if from == nil {
		return 0
	}
	if near := i.nearest[fromDir]; near != nil && near.main[from.path] == from.dir {
		return i.resolve(from, path, near)
	}
	builds := i.builds[from.dir]
	if len(builds) == 0 {
		return i.resolve(from, path, &goBuild{targets: from.replacements})
	}
	id := i.resolve(from, path, builds[0])
	for _, b := range builds[1:] {
		if i.resolve(from, path, b) != id {
			return 0 // Different active builds select different dependencies.
		}
	}
	return id
}

func (i *goImportIndex) resolve(from *goModule, path string, build *goBuild) int64 {
	for prefix := path; prefix != ""; {
		dir, replaced := build.targets[prefix]
		if member, ok := build.main[prefix]; ok {
			dir, replaced = member, true
		}
		if prefix == from.path {
			dir = from.dir
		}
		if dir != "" {
			relative := strings.TrimPrefix(strings.TrimPrefix(path, prefix), "/")
			target := filepath.Join(dir, filepath.FromSlash(relative))
			if owner := i.owners[target]; owner != nil && owner.dir == dir {
				return i.packages[target]
			}
			return 0
		}
		if replaced {
			return 0
		}
		last := strings.LastIndexByte(prefix, '/')
		if last < 0 {
			break
		}
		prefix = prefix[:last]
	}
	return 0
}

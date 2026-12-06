package indexer

import (
	"path/filepath"
	"strings"

	graphpkg "nekocode/bot/extension/tool/builtin/index/core/internal/graph"
)

type importIndex struct {
	goPackages *goImportIndex
	scripts    map[string]int64
	packages   map[string]int64
}

func newImportIndex(g *graphpkg.Graph, root string) *importIndex {
	index := &importIndex{scripts: make(map[string]int64), packages: make(map[string]int64)}
	goDirs := make(map[string]int64)
	for _, node := range g.Nodes {
		if node.PkgPath != "" {
			putImport(index.packages, node.PkgPath, node.ID)
		}
		if node.Kind != graphpkg.KindFile {
			continue
		}
		switch graphpkg.LanguageForFile(filepath.Ext(node.File)) {
		case "go":
			putImport(goDirs, filepath.Dir(node.File), node.ID)
		case "typescript", "javascript":
			index.scripts[node.File] = node.ID
		}
	}
	index.goPackages = newGoImportIndex(root, goDirs)
	return index
}

func putImport(targets map[string]int64, path string, id int64) {
	if old := targets[path]; old == 0 || id < old {
		targets[path] = id
	}
}

func (i *importIndex) target(e *graphpkg.Edge) int64 {
	switch graphpkg.LanguageForFile(filepath.Ext(e.File)) {
	case "go":
		return i.goPackages.target(filepath.Dir(e.File), e.ImportPath)
	case "typescript", "javascript":
		return i.scriptTarget(e.File, e.ImportPath)
	default:
		// Other parsers use package names or slash-delimited package paths.
		for path := e.ImportPath; path != ""; {
			if id := i.packages[path]; id != 0 {
				return id
			}
			_, rest, ok := strings.Cut(path, "/")
			if !ok {
				break
			}
			path = rest
		}
		return 0
	}
}

func (i *importIndex) scriptTarget(source, specifier string) int64 {
	if specifier != "." && specifier != ".." && !strings.HasPrefix(specifier, "./") && !strings.HasPrefix(specifier, "../") {
		return 0
	}
	base := filepath.Join(filepath.Dir(source), filepath.FromSlash(specifier))
	if strings.HasSuffix(specifier, "/") || filepath.Base(specifier) == "." || filepath.Base(specifier) == ".." {
		return i.scriptFile(filepath.Join(base, "index"), source)
	}
	ext := filepath.Ext(base)
	// TypeScript can spell a source dependency using its emitted JS extension.
	// Plain JavaScript prefers the executable source when both files exist.
	typescript := graphpkg.LanguageForFile(filepath.Ext(source)) == "typescript"
	if !typescript {
		if id := i.scripts[base]; id != 0 {
			return id
		}
	}
	var sources []string
	switch ext {
	case ".js", ".jsx":
		sources = []string{".ts", ".tsx", ".d.ts"}
	case ".mjs":
		sources = []string{".mts", ".d.mts"}
	case ".cjs":
		sources = []string{".cts", ".d.cts"}
	}
	if len(sources) > 0 {
		stem := strings.TrimSuffix(base, ext)
		for _, suffix := range sources {
			if id := i.scripts[stem+suffix]; id != 0 {
				return id
			}
		}
	}
	if id := i.scripts[base]; id != 0 {
		return id
	}
	// A dotted basename such as ./invoice.test may also omit its extension.
	if id := i.scriptFile(base, source); id != 0 {
		return id
	}
	return i.scriptFile(filepath.Join(base, "index"), source)
}

func (i *importIndex) scriptFile(stem, source string) int64 {
	extensions := []string{".ts", ".tsx", ".d.ts", ".js", ".jsx"}
	if graphpkg.LanguageForFile(filepath.Ext(source)) == "javascript" {
		extensions = []string{".js", ".jsx", ".ts", ".tsx", ".d.ts"}
	}
	for _, suffix := range extensions {
		if id := i.scripts[stem+suffix]; id != 0 {
			return id
		}
	}
	return 0
}

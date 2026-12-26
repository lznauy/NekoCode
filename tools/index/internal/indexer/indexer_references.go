package indexer

import (
	"path/filepath"

	graphpkg "nekocode/tools/index/internal/graph"
)

func resolveReferences(g *graphpkg.Graph, root string) {
	// Zero marks an ambiguous name. Keep package-local and global matches
	// separately so a changed definition can rebind an existing call.
	type symbol struct{ language, name string }
	type packageSymbol struct {
		pkg string
		symbol
	}
	globalTargets := make(map[symbol]int64, len(g.Nodes))
	localTargets := make(map[packageSymbol]int64, len(g.Nodes))
	fileLang := make(map[string]string, g.FileCount())
	langOf := func(file string) string {
		if lang, ok := fileLang[file]; ok {
			return lang
		}
		lang := callLanguage(file)
		fileLang[file] = lang
		return lang
	}
	imports := newImportIndex(g, root)
	g.ModulePath = ""
	if root != "" {
		if module := imports.goPackages.module(root); module != nil {
			g.ModulePath = module.path
		}
	}
	for _, n := range g.Nodes {
		if n.Kind == graphpkg.KindFile {
			continue
		}
		name := symbol{langOf(n.File), n.Name}
		recordCallTarget(globalTargets, name, n.ID)
		recordCallTarget(localTargets, packageSymbol{n.PkgPath, name}, n.ID)
	}

	g.ResolveEdgeTargets(func(e *graphpkg.Edge) int64 {
		switch e.Kind {
		case graphpkg.EdgeCalls:
			if e.CalleeName == "" {
				return e.ToID
			}
			if caller := g.Nodes[e.FromID]; caller != nil {
				name := symbol{langOf(caller.File), e.CalleeName}
				if local, found := localTargets[packageSymbol{caller.PkgPath, name}]; found {
					return local
				}
				return globalTargets[name]
			}
			return 0
		case graphpkg.EdgeImports:
			if e.ImportPath != "" {
				return imports.target(e)
			}
		}
		return e.ToID
	})
}

func recordCallTarget[K comparable](targets map[K]int64, key K, id int64) {
	if _, exists := targets[key]; exists {
		id = 0
	}
	targets[key] = id
}

// JavaScript and TypeScript sources can call into the same module graph.
func callLanguage(file string) string {
	lang := graphpkg.LanguageForFile(filepath.Ext(file))
	if lang == "typescript" {
		return "javascript"
	}
	return lang
}

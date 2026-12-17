package architecture_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// Parse source rather than invoking go list: this checks inactive platform
// files too, runs offline, and participates in the normal go test CI gate.
func TestDependencyBoundaries(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "../.."))
	imports := make(map[string]map[string]bool)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			// Match the generated experiment directories excluded by evals/go.mod.
			if path == filepath.Join(root, "evals", "runs") || path == filepath.Join(root, "evals", "comparisons") {
				return filepath.SkipDir
			}
			if strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules" || entry.Name() == "vendor" || entry.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		pkg := filepath.ToSlash(rel)
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		if isFoundation(pkg) && parsed.Name.Name == "main" {
			t.Errorf("%s: executable belongs in cmd or scripts", path)
		}
		for _, spec := range parsed.Imports {
			dep, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if !strings.HasPrefix(dep, "nekocode/") {
				continue
			}
			dep = strings.TrimPrefix(dep, "nekocode/")
			if imports[pkg] == nil {
				imports[pkg] = make(map[string]bool)
			}
			imports[pkg][dep] = true
			if forbiddenDependency(pkg, dep) {
				t.Errorf("%s: forbidden dependency %s -> %s", path, pkg, dep)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	checkModelClientDependencies(t, imports)
}

// Check the full local import graph: a helper that imports the factory also
// links its built-in clients into every harness that uses that helper.
func checkModelClientDependencies(t *testing.T, imports map[string]map[string]bool) {
	t.Helper()
	seen := make(map[string]bool)
	var visit func(string, []string)
	visit = func(pkg string, path []string) {
		if seen[pkg] {
			return
		}
		seen[pkg] = true
		path = append(path, pkg)
		if under(pkg, "provider") && !in(pkg, "provider/llm", "provider/types", "provider/reasoning", "provider/catalog") {
			t.Errorf("harness imports a model backend or factory: %s", strings.Join(path, " -> "))
			return
		}
		for dep := range imports[pkg] {
			visit(dep, path)
		}
	}
	for pkg := range imports {
		if under(pkg, "agent") || under(pkg, "provider/llm") {
			visit(pkg, nil)
		}
	}
}

func forbiddenDependency(pkg, dep string) bool {
	// Test helpers must stay out of production builds.
	if under(dep, "runtime/runtimetest") {
		return true
	}
	switch {
	case pkg == "protocol":
		return dep != "protocol/todo"
	case under(pkg, "protocol"), under(pkg, "agent/internal/kernel"):
		return true // standalone packages have no project imports
	case isFoundation(pkg):
		return isEngine(dep) || under(dep, "runtime") || isAdapter(dep)
	case isEngine(pkg):
		if under(dep, "runtime") || isAdapter(dep) || (!under(pkg, "internal/app") && under(dep, "internal/app")) {
			return true
		}
		switch {
		case under(pkg, "agent/subagent/internal/handoff"):
			// Report validation and repairs operate on tool calls without an engine or session.
			return dep != "protocol" && dep != "provider/types" &&
				dep != "tools/core" && dep != "tools/refbridge" && !isFoundation(dep)
		case isLoop(pkg):
			return isSessionStore(dep) || under(dep, "tools") && dep != "tools" && !in(dep, "tools/core", "tools/execution", "tools/executor", "tools/permission", "tools/refbridge", "tools/taskbridge", "tools/workspace")
		case under(pkg, "agent/contextmgr"):
			return isSessionStore(dep) || under(dep, "agent/policy") || isLoop(dep)
		case under(pkg, "tools/filesystem"):
			return under(dep, "agent/policy")
		}
	case (pkg == "runtime" || in(pkg, "runtime/internal/core", "runtime/internal/coordination", "runtime/internal/taskview")) && under(dep, "runtime/internal/background/state"):
		return true // Lists use projected attempts. Persisted scheduler receipts stay behind admission.
	case under(pkg, "runtime/standard/internal/viewmodel") && under(dep, "runtime"):
		return dep != "runtime/api"
	case pkg == "runtime/api":
		return dep != "protocol" && dep != "agent/mode"
	case pkg == "runtime/agentrunner" && under(dep, "runtime"):
		return dep != "runtime/api"
	case under(pkg, "runtime/internal") && (dep == "runtime" || dep == "runtime/internal/foreground" || dep == "runtime/internal/background"):
		return true // Only the public composition root wires the controllers together.
	case pkg == "runtime", under(pkg, "runtime/internal"):
		return isEngine(dep) || isAdapter(dep) || under(dep, "runtime/standard") || under(dep, "runtime/agentrunner")
	case isAdapter(pkg):
		return isEngine(dep) || under(dep, "runtime/internal")
	}
	return false
}

func under(path, prefix string) bool { return path == prefix || strings.HasPrefix(path, prefix+"/") }

func in(path string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if under(path, prefix) {
			return true
		}
	}
	return false
}

func isSessionStore(pkg string) bool {
	return under(pkg, "session") && !under(pkg, "session/checkpoint")
}

func isLoop(pkg string) bool {
	return pkg == "agent" || in(pkg, "agent/internal", "agent/subagent")
}

func isAdapter(pkg string) bool {
	return in(pkg, "adapter", "client", "internal/interaction")
}

func isEngine(pkg string) bool {
	if in(pkg, "agent/mode", "agent/budget") {
		return false
	}
	return in(pkg, "agent", "provider", "extension", "tools", "session",
		"internal/app", "internal/config", "internal/project", "internal/command",
		"internal/worktree", "internal/mcpconfig", "internal/modelretry", "internal/calllog")
}

func isFoundation(pkg string) bool {
	return under(pkg, "agent/budget") || (under(pkg, "internal") && !isEngine(pkg) && !isAdapter(pkg) && !in(pkg, "internal/testutil", "internal/architecture"))
}

func TestForbiddenEdges(t *testing.T) {
	for _, edge := range [][2]string{
		{"adapter/http", "runtime/runtimetest"},
		{"agent", "tools/filesystem/edit"}, {"agent/subagent", "session"},
		{"agent/contextmgr", "agent/policy"}, {"agent/subagent/internal/handoff", "tools/executor"},
		{"runtime/internal/taskview", "runtime/internal/background/state"},
		{"adapter/http", "runtime/internal/eventbus"}, {"client/tui", "internal/app"},
		{"runtime", "provider"}, {"internal/fs", "agent"}, {"tools/shell", "internal/app"},
	} {
		if !forbiddenDependency(edge[0], edge[1]) {
			t.Errorf("unprotected dependency %s -> %s", edge[0], edge[1])
		}
	}
}

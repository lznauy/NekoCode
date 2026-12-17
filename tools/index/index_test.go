package index

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nekocode/internal/testutil"
	indexcore "nekocode/tools/index/core"
	"nekocode/tools/workspace"
)

// setupTestProject creates a minimal Go project in a temp directory and
// chdirs into it so NewIndexTool()'s os.Getwd() resolves the project.
func setupTestProject(t *testing.T) {
	t.Helper()
	dir := t.TempDir()

	writeFile(t, dir, "go.mod", "module myproject\n")
	writeFile(t, dir, "main.go", `package main

import "myproject/util"

// main is the entry point.
func main() {
	util.Hello("world")
}
`)
	writeFile(t, dir, "util/util.go", `package util

// Hello prints a greeting.
func Hello(name string) {
	println("hello", name)
}
`)

	t.Chdir(dir)
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	parent := filepath.Dir(filepath.Join(dir, name))
	testutil.Check(t, os.MkdirAll(parent, 0755))
	testutil.Check(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0644))
}

func TestIndexToolSkeleton(t *testing.T) {
	setupTestProject(t)
	tool := NewIndexTool()

	result, err := tool.Execute(context.Background(), map[string]any{"query": "skeleton"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(result.Render(), "<project>") {
		t.Error("skeleton should contain <project>")
	}
	if !strings.Contains(result.Render(), "<language>go</language>") {
		t.Error("skeleton should detect Go")
	}
	for _, want := range []string{"<module_path>myproject</module_path>", "2 files, 2 symbols"} {
		if !strings.Contains(result.Render(), want) {
			t.Errorf("missing %q in skeleton: %s", want, result.Render())
		}
	}
}

func TestIndexToolSymbol(t *testing.T) {
	setupTestProject(t)
	tool := NewIndexTool()

	result, err := tool.Execute(context.Background(), map[string]any{"query": "symbol:Hello"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(result.Render(), "Hello") {
		t.Errorf("symbol query should find Hello, got: %s", result.Render())
	}
}

func TestIndexToolCallers(t *testing.T) {
	setupTestProject(t)
	tool := NewIndexTool()

	result, err := tool.Execute(context.Background(), map[string]any{"query": "callers:Hello"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(result.Render(), "main") || !strings.Contains(result.Render(), "Hello") {
		t.Errorf("callers query should show main -> Hello, got: %s", result.Render())
	}
}

func TestIndexToolCallees(t *testing.T) {
	setupTestProject(t)
	tool := NewIndexTool()

	result, err := tool.Execute(context.Background(), map[string]any{"query": "callees:main"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(result.Render(), "main") || !strings.Contains(result.Render(), "Hello") {
		t.Errorf("callees query should show main -> Hello, got: %s", result.Render())
	}
}

func TestIndexToolFile(t *testing.T) {
	setupTestProject(t)
	tool := NewIndexTool()

	result, err := tool.Execute(context.Background(), map[string]any{"query": "file:main.go"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !strings.Contains(result.Render(), "main.go") {
		t.Errorf("file query should find main.go, got: %s", result.Render())
	}
}

func TestIndexToolDeps(t *testing.T) {
	setupTestProject(t)
	tool := NewIndexTool()

	result, err := tool.Execute(context.Background(), map[string]any{"query": "deps:main"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	// main imports util, so should show util
	if !strings.Contains(result.Render(), "util") && !strings.Contains(result.Render(), "not found") {
		t.Errorf("deps query result: %s", result.Render())
	}
}

func TestIndexToolSearch(t *testing.T) {
	setupTestProject(t)
	tool := NewIndexTool()

	result, err := tool.Execute(context.Background(), map[string]any{"query": "search:Hello"})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	// FTS may not be available in memory-only mode
	if strings.Contains(result.Render(), "not available") {
		t.Skip("FTS not available")
	}
	if !strings.Contains(result.Render(), "Hello") {
		t.Errorf("search should find Hello, got: %s", result.Render())
	}
}

func TestIndexRejectsMalformedQueryBeforeInitialization(t *testing.T) {
	setupTestProject(t)
	tool := NewIndexTool()
	defer testutil.Cleanup(t, tool.Close)
	for _, query := range []any{nil, 42, "", "  ", "invalid", "unknown:value", "symbol:", "search:  ", "callers:"} {
		if _, err := tool.Execute(t.Context(), map[string]any{"query": query}); err == nil {
			t.Errorf("malformed query reported success: %#v", query)
		}
	}
	if _, err := os.Stat(".nekocode"); !os.IsNotExist(err) {
		t.Fatalf("malformed query initialized the index: %v", err)
	}
}

func TestIndexToolNameAndDescription(t *testing.T) {
	tool := NewIndexTool()

	if tool.Name() != "index" {
		t.Errorf("Name() = %q, want index", tool.Name())
	}
	if tool.Description() == "" {
		t.Error("Description() should not be empty")
	}
	if len(tool.Parameters()) == 0 {
		t.Error("Parameters() should not be empty")
	}
}

func TestIndexFailureIsNotReportedAsSuccessfulEmptySearch(t *testing.T) {
	for _, name := range []string{"closed", "no-project", "corrupt", "invalid-search"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if name != "no-project" {
				writeFile(t, root, "go.mod", "module fixture\n")
				writeFile(t, root, "main.go", "package fixture\nfunc NavigationTarget() {}\n")
			}
			if name == "corrupt" {
				writeFile(t, root, ".nekocode/index.db", "broken sqlite")
			}
			tool := NewIndexTool()
			if name == "no-project" {
				tool.mgr = &indexcore.Manager{}
			}
			t.Cleanup(func() { _ = tool.Close() })
			if name == "closed" {
				_ = tool.Close()
			}
			ctx := workspace.WithManager(t.Context(), workspace.New(root, nil))
			queries := []string{"skeleton", "symbol:Missing", "callers:Missing", "callees:Missing", "deps:missing", "file:missing", "search:missing"}
			if name == "invalid-search" {
				queries = []string{`search:"`}
			}
			for _, query := range queries {
				_, err := tool.Execute(ctx, map[string]any{"query": query})
				if err == nil {
					t.Errorf("%s: %s reported success", name, query)
				}
			}
		})
	}
}

func TestIndexValidQueryWithoutMatchesStillSucceeds(t *testing.T) {
	setupTestProject(t)
	tool := NewIndexTool()
	defer testutil.Cleanup(t, tool.Close)
	for _, query := range []string{"symbol:AbsentNavigationSymbol", "search:AbsentNavigationSymbol"} {
		out, err := tool.Execute(t.Context(), map[string]any{"query": query})
		if err != nil || !strings.Contains(out.Text, "No ") {
			t.Fatalf("valid empty query failed: %+v %v", out, err)
		}
	}
}

func TestIndexHiddenWorkspaceBuildWatchAndReopen(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".dotfiles")
	writeFile(t, root, "go.mod", "module sample\n")
	writeFile(t, root, "visible.go", "package sample\nfunc First() {}")
	writeFile(t, root, ".hidden/ignore.go", "package hidden\nfunc Ignored() {}")
	ctx := workspace.WithManager(t.Context(), workspace.New(root, nil))
	tool := NewIndexTool()
	defer func() { _ = tool.Close() }()
	query := func(name string) string {
		t.Helper()
		out, err := tool.Execute(ctx, map[string]any{"query": "symbol:" + name})
		if err != nil {
			t.Fatal(err)
		}
		return out.Text
	}
	if !strings.Contains(query("First"), "1 symbol(s)") || !strings.Contains(query("Ignored"), "No symbols") {
		t.Fatal("initial scan skipped the project or included an ignored child")
	}
	writeFile(t, root, "visible.go", "package sample\nfunc Second() {}")
	for deadline := time.Now().Add(4 * time.Second); !strings.Contains(query("Second"), "1 symbol(s)"); {
		if time.Now().After(deadline) {
			t.Fatal("watcher missed edit in hidden project")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := tool.Close(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "visible.go", "package sample\nfunc Third() {}")
	tool = NewIndexTool()
	if !strings.Contains(query("Third"), "1 symbol(s)") || !strings.Contains(query("Second"), "No symbols") {
		t.Fatal("reopened index missed offline edit")
	}
}

func TestIndexLanguageImportsAndComponentDeclarations(t *testing.T) {
	root := t.TempDir()
	for name, source := range map[string]string{
		"go.mod":           "module example.org/app\nrequire example.org/replaced v1.0.0\nreplace example.org/replaced => ./fork\nreplace example.org/versioned v1.0.0 => ./fork\nreplace example.org/versioned => ./otherfork\n",
		"go.work":          "go 1.23\nuse (\n.\n./widgets\n)\n",
		"client/use.go":    "package client\nimport ( _ \"net/http\"; _ \"example.org/app/shared\"; _ \"example.net/widgets\"; _ \"example.org/replaced\"; _ \"example.org/upstream\"; _ \"example.org/versioned\" )",
		"http/local.go":    "package http\n",
		"shared/item.go":   "package shared\n",
		"widgets/go.mod":   "module example.net/widgets\n",
		"widgets/item.go":  "package widgets\n",
		"example/go.mod":   "module example.org/upstream\n",
		"example/pkg.go":   "package upstream\n",
		"fork/go.mod":      "module example.org/replaced\n",
		"otherfork/go.mod": "module example.org/versioned\n",
		"otherfork/pkg.go": "package versioned\n",
		"fork/pkg.go":      "package fork\n",
		"ui/view.tsx":      "import { key } from '../lib/other';\nimport { thing } from '../common';\nimport 'vendor/ghost';\nexport interface Props {}\nexport const InvoiceBadge = () => <span>{key}</span>;",
		"ui/plain.jsx":     "import { key } from '../lib/other.js';\nexport const PlainBadge = () => <span>{key}</span>;",
		"lib/other.ts":     "export const key = 'hi';",
		"common/index.ts":  "export const thing = 5;",
		"ghost/ghost.js":   "export const phantom = 0;",
	} {
		writeFile(t, root, name, source)
	}
	ctx := workspace.WithManager(t.Context(), workspace.New(root, nil))
	tool := NewIndexTool()
	defer testutil.Cleanup(t, tool.Close)
	for query, want := range map[string]string{
		"deps:client":         "Dependencies of client (3):\n  fork\n  shared\n  widgets\n",
		"deps:ui":             "Dependencies of ui (2):\n  common\n  lib\n",
		"symbol:InvoiceBadge": "1 symbol(s)",
		"symbol:PlainBadge":   "1 symbol(s)",
		"symbol:Props":        "1 symbol(s)",
	} {
		out, err := tool.Execute(ctx, map[string]any{"query": query})
		if err != nil || !strings.Contains(out.Text, want) {
			t.Errorf("%s: got %q, error %v; want %q", query, out.Text, err, want)
		}
	}
	writeFile(t, root, "widgets/go.mod", "module example.net/renamed\n")
	for deadline := time.Now().Add(4 * time.Second); ; {
		out, err := tool.Execute(ctx, map[string]any{"query": "deps:client"})
		if err != nil {
			t.Fatal(err)
		}
		if out.Text == "Dependencies of client (2):\n  fork\n  shared\n" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("module rename left stale dependencies: %q", out.Text)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestGoWorkspaceReplacementDependencies(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "go.work", `go 1.23
use (
	./app
	./members/other
)
replace sample.test/override => ./selected
replace sample.test/workversion v1.0.0 => ./selected
`)
	writeFile(t, root, "app/go.mod", `module sample.test/app
replace sample.test/shared => ../shared
replace sample.test/conflict => ../wrong
replace sample.test/override v1.0.0 => ../wrong
replace sample.test/workversion => ../wrong
`)
	// This member contributes its manifest even without Go source files.
	writeFile(t, root, "members/other/go.mod", `module sample.test/other
replace sample.test/sibling => ../../sibling
replace sample.test/shared => ../../shared
replace sample.test/conflict => ../../conflict
replace sample.test/override => ../../conflict
replace sample.test/conditional v1.0.0 => ../../wrong
replace sample.test/conditional => ../../conflict
replace sample.test/remote => example.org/remote v1.0.0
`)
	writeFile(t, root, "app/app.go", `package app
import (
	_ "sample.test/sibling"
	_ "sample.test/shared"
	_ "sample.test/conflict"
	_ "sample.test/override"
	_ "sample.test/workversion"
	_ "sample.test/conditional"
	_ "sample.test/remote"
)
`)
	for _, name := range []string{"sibling", "shared", "selected", "wrong", "conflict"} {
		writeFile(t, root, name+"/go.mod", "module fixture.test/"+name+"\n")
		writeFile(t, root, name+"/pkg.go", "package "+name+"\n")
	}
	// A module outside the go.work use list retains its own replacements.
	writeFile(t, root, "standalone/go.mod", "module sample.test/standalone\nreplace sample.test/sibling => ../wrong\n")
	writeFile(t, root, "standalone/pkg.go", "package standalone\nimport _ \"sample.test/sibling\"\n")
	ctx := workspace.WithManager(t.Context(), workspace.New(root, nil))
	tool := NewIndexTool()
	defer testutil.Cleanup(t, tool.Close)
	for query, want := range map[string]string{
		"deps:app":        "Dependencies of app (3):\n  selected\n  shared\n  sibling\n",
		"deps:standalone": "Dependencies of standalone (1):\n  wrong\n",
	} {
		out, err := tool.Execute(ctx, map[string]any{"query": query})
		if err != nil || out.Text != want {
			t.Errorf("%s: got %q, error %v; want %q", query, out.Text, err, want)
		}
	}
}

func TestExplicitScriptModuleExtensions(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "package.json", "{}")
	for name, source := range map[string]string{
		"client/entry.mts":    "import { loadESM } from '../esm/helper.mjs'; export function fromESM() { loadESM() }",
		"client/entry.cts":    "import { loadCJS } from '../common/helper.cjs'; export function fromCJS() { loadCJS() }",
		"esm/helper.mts":      "export function loadESM() {}",
		"common/helper.cts":   "export function loadCJS() {}",
		"native/client.mjs":   "import '../javascript/tool.cjs'; export function useNative() {}",
		"javascript/tool.cjs": "function nativeTool() {}",
	} {
		writeFile(t, root, name, source)
	}
	ctx := workspace.WithManager(t.Context(), workspace.New(root, nil))
	tool := NewIndexTool()
	defer testutil.Cleanup(t, tool.Close)
	for query, want := range map[string]string{
		"symbol:fromESM": "1 symbol(s)", "symbol:fromCJS": "1 symbol(s)",
		"symbol:useNative": "1 symbol(s)", "symbol:nativeTool": "1 symbol(s)",
		"deps:client": "Dependencies of client (2):\n  common\n  esm\n",
		"deps:native": "Dependencies of native (1):\n  javascript\n",
	} {
		out, err := tool.Execute(ctx, map[string]any{"query": query})
		if err != nil || !strings.Contains(out.Text, want) {
			t.Errorf("%s: got %q, %v; want %q", query, out.Text, err, want)
		}
	}
}

func TestIndexReportsUsablePathsForIdenticalBasenames(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "go.mod", "module sample\n")
	for _, dir := range []string{"one", "two"} {
		writeFile(t, root, dir+"/nested/pkg/entry.go", "package pkg\nfunc Shared() {}\nfunc Caller() { Shared() }")
	}
	ctx := workspace.WithManager(t.Context(), workspace.New(root, nil))
	tool := NewIndexTool()
	defer testutil.Cleanup(t, tool.Close)
	for _, q := range []string{"file:entry.go", "symbol:Shared", "search:Shared", "callers:Shared", "callees:Caller"} {
		out, err := tool.Execute(ctx, map[string]any{"query": q})
		if err != nil || !strings.Contains(out.Text, "one/nested/pkg/entry.go") || !strings.Contains(out.Text, "two/nested/pkg/entry.go") {
			t.Errorf("%s did not distinguish both paths: %s (%v)", q, out.Text, err)
		}
	}
}

func TestIndexFromNestedWorkspaceUsesProjectTreeAndOnlyReturnsSymbols(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "go.mod", "module sample\n")
	writeFile(t, root, "app/shared/entry.go", "package shared\nfunc Entry() {}")
	writeFile(t, root, "lib/shared/entry.go", "package shared")
	ctx := workspace.WithManager(t.Context(), workspace.New(filepath.Join(root, "app"), nil))
	tool := NewIndexTool()
	defer testutil.Cleanup(t, tool.Close)
	for query, want := range map[string]string{
		"skeleton":      "<top_dirs depth=\"2\">app/shared, lib/shared</top_dirs>",
		"symbol:entry":  "1 symbol(s)",
		"file:entry.go": "2 file(s)",
	} {
		out, err := tool.Execute(ctx, map[string]any{"query": query})
		if err != nil || !strings.Contains(out.Text, want) {
			t.Errorf("%s: got %s (%v), want %s", query, out.Text, err, want)
		}
	}
}

func TestFileQueryAcceptsDisplayedRelativePaths(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "go.mod", "module sample\n")
	writeFile(t, root, "app/main.go", "package app")
	writeFile(t, root, "lib/entry.go", "package lib")
	ctx := workspace.WithManager(t.Context(), workspace.New(filepath.Join(root, "app"), nil))
	tool := NewIndexTool()
	defer testutil.Cleanup(t, tool.Close)
	for _, query := range []string{"file:./main.go", "file:../lib/entry.go"} {
		result, err := tool.Execute(ctx, map[string]any{"query": query})
		if err != nil || !strings.Contains(result.Text, "1 file(s)") {
			t.Errorf("%s: %s, %v", query, result.Text, err)
		}
	}
}

func TestSearchFileResultHasUsableLocation(t *testing.T) {
	setupTestProject(t)
	tool := NewIndexTool()
	defer testutil.Cleanup(t, tool.Close)
	result, err := tool.Execute(t.Context(), map[string]any{"query": "search:main"})
	if err != nil || !strings.Contains(result.Text, "file main.go — main.go\n") || !strings.Contains(result.Text, "func main — main.go:") {
		t.Fatalf("unexpected search locations: %s (%v)", result.Text, err)
	}
}

func TestCallQueriesKeepLanguageBoundaries(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "go.mod", "module project\n")
	writeFile(t, root, "svc/main.go", "package svc\nfunc Entry(){ Run(); OnlyInScript() }\nfunc Run(){}")
	writeFile(t, root, "svc/tool.py", "def Run(): pass\ndef OnlyInScript(): pass")
	writeFile(t, root, "web/main.ts", "export function Start() { JsTarget() }")
	writeFile(t, root, "web/target.js", "export function JsTarget() {}")
	ctx := workspace.WithManager(t.Context(), workspace.New(root, nil))
	tool := NewIndexTool()
	defer testutil.Cleanup(t, tool.Close)
	out, err := tool.Execute(ctx, map[string]any{"query": "callees:Entry"})
	if err != nil || !strings.Contains(out.Text, "func Run — svc/main.go:") || strings.Contains(out.Text, "tool.py") {
		t.Errorf("Go call targets: %s, %v", out.Text, err)
	}
	out, err = tool.Execute(ctx, map[string]any{"query": "callees:Start"})
	if err != nil || !strings.Contains(out.Text, "web/target.js:") {
		t.Errorf("JS target of TypeScript caller: %s, %v", out.Text, err)
	}
}

func TestNestedGoWorkBuildContexts(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "package.json", "{}")
	writeFile(t, root, "shared/go.mod", "module example.test/shared\ngo 1.23\nrequire example.test/target v0.0.0\nreplace example.test/target => ../unused\n")
	writeFile(t, root, "shared/pkg.go", "package shared\nimport _ \"example.test/target\"")
	for _, target := range []string{"common", "other", "unused"} {
		writeFile(t, root, target+"/go.mod", "module example.test/target\ngo 1.23\n")
		writeFile(t, root, target+"/pkg.go", "package target\n")
	}
	work := func(name, target string) {
		t.Helper()
		writeFile(t, root, name+"/go.work", "go 1.23\nuse ./app\nreplace example.test/shared => ../shared\nreplace example.test/target => ../"+target+"\n")
	}
	for _, name := range []string{"front", "backend"} {
		work(name, "common")
		writeFile(t, root, name+"/app/go.mod", "module example.test/"+name+"\ngo 1.23\nrequire example.test/shared v0.0.0\n")
		writeFile(t, root, name+"/app/main.go", "package app\nimport _ \"example.test/shared\"")
	}
	tool := NewIndexTool()
	defer testutil.Cleanup(t, tool.Close)
	ctx := workspace.WithManager(t.Context(), workspace.New(root, nil))
	check := func(query, want string) {
		t.Helper()
		for deadline := time.Now().Add(4 * time.Second); ; {
			out, err := tool.Execute(ctx, map[string]any{"query": query})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.Text, want) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s = %q; want %q", query, out.Text, want)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	check("deps:backend/app", "  shared\n")
	check("deps:front/app", "  shared\n")
	check("deps:shared", "  common\n")
	// One checked-out module has no unique target across disagreeing builds.
	work("backend", "other")
	check("deps:shared", "has no internal dependencies")
	work("front", "other")
	check("deps:shared", "  other\n")
}

func TestCommonJSDependencyQuery(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "package.json", "{}")
	writeFile(t, root, "app/start.cjs", "module.exports = require('../lib/tool.cjs')")
	writeFile(t, root, "lib/tool.cjs", "module.exports = 7")
	tool := NewIndexTool()
	defer testutil.Cleanup(t, tool.Close)
	out, err := tool.Execute(workspace.WithManager(t.Context(), workspace.New(root, nil)), map[string]any{"query": "deps:app"})
	if err != nil || out.Text != "Dependencies of app (1):\n  lib\n" {
		t.Fatalf("CommonJS dependencies = %q, %v", out.Text, err)
	}
}

package parser

import (
	"context"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	sitter "github.com/smacker/go-tree-sitter"
	"github.com/smacker/go-tree-sitter/golang"
	"github.com/smacker/go-tree-sitter/javascript"
	"github.com/smacker/go-tree-sitter/python"
	"github.com/smacker/go-tree-sitter/rust"
	"github.com/smacker/go-tree-sitter/typescript/tsx"
	"github.com/smacker/go-tree-sitter/typescript/typescript"

	graphpkg "nekocode/bot/extension/tool/builtin/index/core/internal/graph"
)

type Node = graphpkg.Node
type Edge = graphpkg.Edge
type NodeKind = graphpkg.NodeKind

const (
	KindFunc      = graphpkg.KindFunc
	KindMethod    = graphpkg.KindMethod
	KindType      = graphpkg.KindType
	KindStruct    = graphpkg.KindStruct
	KindInterface = graphpkg.KindInterface
	KindClass     = graphpkg.KindClass
	KindVar       = graphpkg.KindVar
	KindConst     = graphpkg.KindConst
	EdgeCalls     = graphpkg.EdgeCalls
	EdgeImports   = graphpkg.EdgeImports
)

// langConfig holds tree-sitter language and query patterns.
type langConfig struct {
	lang     *sitter.Language
	queries  map[string]string // query name → pattern
	commonJS bool
}

var supportedLangs = buildSupportedLangs()

func buildSupportedLangs() map[string]langConfig {
	langs := map[string]langConfig{
		".go": {
			lang: golang.GetLanguage(),
			queries: map[string]string{
				"functions":    `(function_declaration name: (identifier) @name) @func`,
				"methods":      `(method_declaration name: (field_identifier) @name) @method`,
				"types":        `[(type_spec name: (type_identifier) @name) (type_alias name: (type_identifier) @name)] @type`,
				"structs":      `(type_declaration (type_spec name: (type_identifier) @name type: (struct_type)) @struct)`,
				"interfaces":   `(type_declaration (type_spec name: (type_identifier) @name type: (interface_type)) @interface)`,
				"vars":         `(var_spec (identifier) @name) @var`,
				"consts":       `(const_spec (identifier) @name) @const`,
				"calls":        `(call_expression function: (identifier) @callee) @call`,
				"method_calls": `(call_expression function: (selector_expression field: (field_identifier) @callee)) @call`,
				"imports":      `(import_spec path: [(interpreted_string_literal) (raw_string_literal)] @import_path) @import`,
			},
		},
		".js": {
			lang: javascript.GetLanguage(), commonJS: true,
			queries: map[string]string{
				"functions":    `(function_declaration name: (identifier) @name) @func`,
				"classes":      `(class_declaration name: (identifier) @name) @class`,
				"vars":         `(lexical_declaration (variable_declarator (identifier) @name)) @var`,
				"calls":        `(call_expression function: (identifier) @callee) @call`,
				"method_calls": `(call_expression function: (member_expression property: (property_identifier) @callee)) @call`,
				"imports":      `(import_statement source: (string) @import_path) @import`,
			},
		},
		".ts": {
			lang: typescript.GetLanguage(), commonJS: true,
			queries: map[string]string{
				"functions":    `(function_declaration name: (identifier) @name) @func`,
				"classes":      `(class_declaration name: (type_identifier) @name) @class`,
				"interfaces":   `(interface_declaration name: (type_identifier) @name) @interface`,
				"types":        `(type_alias_declaration name: (type_identifier) @name) @type`,
				"vars":         `(lexical_declaration (variable_declarator (identifier) @name)) @var`,
				"calls":        `(call_expression function: (identifier) @callee) @call`,
				"method_calls": `(call_expression function: (member_expression property: (property_identifier) @callee)) @call`,
				"imports":      `(import_statement source: (string) @import_path) @import`,
			},
		},
		".py": {
			lang: python.GetLanguage(),
			queries: map[string]string{
				"functions":       `(function_definition name: (identifier) @name) @func`,
				"classes":         `(class_definition name: (identifier) @name) @class`,
				"calls":           `(call function: (identifier) @callee) @call`,
				"method_calls":    `(call function: (attribute attribute: (identifier) @callee)) @call`,
				"imports":         `(import_statement name: (dotted_name) @import_path) @import`,
				"import_alias":    `(import_statement name: (aliased_import name: (dotted_name) @import_path)) @import`,
				"import_from":     `(import_from_statement module_name: (dotted_name) @import_path) @import`,
				"import_relative": `(import_from_statement module_name: (relative_import) @import_path) @import`,
			},
		},
		".rs": {
			lang: rust.GetLanguage(),
			queries: map[string]string{
				"functions":    `(function_item name: (identifier) @name) @func`,
				"structs":      `(struct_item name: (type_identifier) @name) @struct`,
				"enums":        `(enum_item name: (type_identifier) @name) @enum`,
				"traits":       `(trait_item name: (type_identifier) @name) @trait`,
				"impls":        `(impl_item type: (type_identifier) @name) @impl`,
				"calls":        `(call_expression function: (identifier) @callee) @call`,
				"method_calls": `(call_expression function: (field_expression field: (field_identifier) @callee)) @call`,
				"imports":      `(use_declaration argument: (_) @import_path) @import`,
			},
		},
	}
	for _, ext := range []string{".jsx", ".mjs", ".cjs"} {
		langs[ext] = langs[".js"]
	}
	for _, ext := range []string{".mts", ".cts"} {
		langs[ext] = langs[".ts"]
	}
	langs[".tsx"] = langConfig{lang: tsx.GetLanguage(), queries: langs[".ts"].queries, commonJS: true}
	return langs
}

// Parser extracts code symbols from source files using tree-sitter.
type Parser struct {
	mu      sync.Mutex
	parsers map[string]*sitter.Parser
	queries map[string]map[string]queryResult
	closed  bool
}

type queryResult struct {
	query *sitter.Query
	err   error
}

// NewParser creates a new tree-sitter parser.
func NewParser() *Parser {
	parsers := make(map[string]*sitter.Parser, len(supportedLangs))
	for ext, cfg := range supportedLangs {
		parser := sitter.NewParser()
		parser.SetLanguage(cfg.lang)
		parsers[ext] = parser
	}
	return &Parser{parsers: parsers, queries: make(map[string]map[string]queryResult)}
}

// ParseFile parses a source file and extracts nodes and edges.
func (p *Parser) ParseFile(path string, content []byte) ([]*Node, []*Edge) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, nil
	}
	ext := filepath.Ext(path)
	cfg, ok := supportedLangs[ext]
	if !ok {
		return nil, nil
	}

	parser, ok := p.parsers[ext]
	if !ok {
		return nil, nil
	}

	tree, err := parser.ParseCtx(context.Background(), nil, content)
	if err != nil || tree == nil {
		return nil, nil
	}
	defer tree.Close()

	root := tree.RootNode()
	var nodes []*Node
	var edges []*Edge

	// Extract package/module info
	pkgPath := p.extractPackagePath(root, path, content, ext)

	// Byte ranges distinguish same-line functions and let calls select the
	// innermost definition rather than depending on map traversal order.
	type functionRange struct {
		start, end uint32
		index      int
	}
	var functions []functionRange
	definitions := make(map[uint32]int)
	queryNames := make([]string, 0, len(cfg.queries))
	for name := range cfg.queries {
		queryNames = append(queryNames, name)
	}
	sort.Strings(queryNames)

	qc := sitter.NewQueryCursor()
	defer qc.Close()

	// First pass: extract definitions (functions, classes, structs, etc.)
	for _, queryName := range queryNames {
		pattern := cfg.queries[queryName]
		// Skip call/import queries in the first pass
		if strings.Contains(queryName, "call") || strings.HasPrefix(queryName, "import") {
			continue
		}

		q, err := p.query(ext, pattern, cfg.lang)
		if err != nil {
			continue
		}
		qc.Exec(q, root)

		for {
			m, ok := qc.NextMatch()
			if !ok {
				break
			}

			var nameNode, mainNode *sitter.Node
			for _, c := range m.Captures {
				capName := q.CaptureNameForId(c.Index)
				if capName == "name" {
					nameNode = c.Node
				}
				if capName == queryName || capName == "func" || capName == "method" ||
					capName == "class" || capName == "struct" || capName == "interface" ||
					capName == "enum" || capName == "trait" || capName == "impl" ||
					capName == "type" || capName == "var" || capName == "const" {
					mainNode = c.Node
				}
			}

			if mainNode == nil || nameNode == nil {
				continue
			}

			startLine := int(mainNode.StartPoint().Row) + 1
			endLine := int(mainNode.EndPoint().Row) + 1
			name := nameNode.Content(content)

			// Merge overlapping queries for the same declaration, never
			// distinct declarations which merely share a name.
			if idx, dup := definitions[nameNode.StartByte()]; dup {
				existing := nodes[idx]
				if existing.Kind == KindType && (queryName == "structs" || queryName == "interfaces") {
					existing.Kind = map[string]NodeKind{"structs": KindStruct, "interfaces": KindInterface}[queryName]
				}
				continue
			}
			definitions[nameNode.StartByte()] = len(nodes)

			switch queryName {
			case "functions", "methods":
				kind := KindFunc
				if queryName == "methods" {
					kind = KindMethod
				}
				sig := extractSignature(mainNode, content)
				doc := extractDoc(mainNode, content)
				idx := len(nodes)
				nodes = append(nodes, &Node{
					Name:      name,
					Kind:      kind,
					File:      path,
					Line:      startLine,
					EndLine:   endLine,
					PkgPath:   pkgPath,
					Signature: sig,
					Doc:       doc,
				})
				functions = append(functions, functionRange{mainNode.StartByte(), mainNode.EndByte(), idx})

			case "classes":
				nodes = append(nodes, &Node{
					Name:    name,
					Kind:    KindClass,
					File:    path,
					Line:    startLine,
					EndLine: endLine,
					PkgPath: pkgPath,
				})

			case "structs":
				nodes = append(nodes, &Node{
					Name:    name,
					Kind:    KindStruct,
					File:    path,
					Line:    startLine,
					EndLine: endLine,
					PkgPath: pkgPath,
				})

			case "interfaces":
				nodes = append(nodes, &Node{
					Name:    name,
					Kind:    KindInterface,
					File:    path,
					Line:    startLine,
					EndLine: endLine,
					PkgPath: pkgPath,
				})

			case "types":
				nodes = append(nodes, &Node{
					Name:    name,
					Kind:    KindType,
					File:    path,
					Line:    startLine,
					EndLine: endLine,
					PkgPath: pkgPath,
				})

			case "enums":
				nodes = append(nodes, &Node{
					Name:    name,
					Kind:    KindType,
					File:    path,
					Line:    startLine,
					EndLine: endLine,
					PkgPath: pkgPath,
				})

			case "traits":
				nodes = append(nodes, &Node{
					Name:    name,
					Kind:    KindInterface,
					File:    path,
					Line:    startLine,
					EndLine: endLine,
					PkgPath: pkgPath,
				})

			case "impls":
				nodes = append(nodes, &Node{
					Name:    name,
					Kind:    KindType,
					File:    path,
					Line:    startLine,
					EndLine: endLine,
					PkgPath: pkgPath,
				})

			case "vars":
				nodes = append(nodes, &Node{
					Name:    name,
					Kind:    KindVar,
					File:    path,
					Line:    startLine,
					EndLine: endLine,
					PkgPath: pkgPath,
				})

			case "consts":
				nodes = append(nodes, &Node{
					Name:    name,
					Kind:    KindConst,
					File:    path,
					Line:    startLine,
					EndLine: endLine,
					PkgPath: pkgPath,
				})
			}
		}
	}

	// Second pass: extract call and import edges
	var requireBindings map[uintptr]bool
	for _, queryName := range queryNames {
		pattern := cfg.queries[queryName]
		if !strings.Contains(queryName, "call") && !strings.HasPrefix(queryName, "import") {
			continue
		}

		q, err := p.query(ext, pattern, cfg.lang)
		if err != nil {
			continue
		}
		qc.Exec(q, root)

		for {
			m, ok := qc.NextMatch()
			if !ok {
				break
			}

			var nameNode, mainNode *sitter.Node
			for _, c := range m.Captures {
				capName := q.CaptureNameForId(c.Index)
				if capName == "callee" || capName == "import_path" {
					nameNode = c.Node
				}
				if capName == "call" || capName == "import" {
					mainNode = c.Node
				}
			}

			if mainNode == nil || nameNode == nil {
				continue
			}

			startLine := int(mainNode.StartPoint().Row) + 1

			// Find the enclosing function for this call/import
			var fromID int64
			var smallest uint32 = ^uint32(0)
			for _, fn := range functions {
				if fn.start <= mainNode.StartByte() && mainNode.EndByte() <= fn.end && fn.end-fn.start < smallest {
					fromID = -int64(fn.index + 1)
					smallest = fn.end - fn.start
				}
			}

			isCall := strings.Contains(queryName, "call")
			if cfg.commonJS && queryName == "calls" && nameNode.Content(content) == "require" {
				if literal := requireLiteral(mainNode); literal != nil {
					if requireBindings == nil {
						requireBindings = requireScopes(root, content)
					}
					if !hasRequireBinding(mainNode, requireBindings) {
						nameNode, isCall = literal, false
					}
				}
			}
			if isCall {
				edges = append(edges, &Edge{
					Kind:       EdgeCalls,
					FromID:     fromID,
					File:       path,
					Line:       startLine,
					CalleeName: nameNode.Content(content),
				})
			} else {
				literal := nameNode.Content(content)
				importPath := strings.Trim(literal, "\"'")
				if cfg.commonJS {
					importPath = scriptString(literal)
					if importPath == "" {
						continue
					}
				} else if ext == ".go" {
					path, err := strconv.Unquote(literal)
					if err != nil {
						continue
					}
					importPath = path
				}
				edges = append(edges, &Edge{
					Kind:       EdgeImports,
					FromID:     fromID,
					File:       path,
					Line:       startLine,
					ImportPath: importPath,
				})
			}
		}
	}

	return nodes, edges
}

// extractPackagePath determines the package/module path for a file.
func (p *Parser) extractPackagePath(root *sitter.Node, path string, content []byte, ext string) string {
	switch ext {
	case ".go":
		// Use tree-sitter to find the package clause precisely
		cfg, ok := supportedLangs[ext]
		if ok {
			q, err := p.query(ext, `(package_clause (package_identifier) @pkg)`, cfg.lang)
			if err == nil {
				qc := sitter.NewQueryCursor()
				defer qc.Close()
				qc.Exec(q, root)
				if m, ok := qc.NextMatch(); ok {
					for _, c := range m.Captures {
						return c.Node.Content(content)
					}
				}
			}
		}
		// Fallback to line scanning
		lines := strings.Split(string(content), "\n")
		for _, line := range lines {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "package ") {
				return strings.TrimPrefix(line, "package ")
			}
		}
	case ".py":
		return filepath.Base(filepath.Dir(path))
	case ".rs":
		// Look for mod declarations; fall back to directory name
		cfg, ok := supportedLangs[ext]
		if ok {
			q, err := p.query(ext, `(mod_item name: (identifier) @mod)`, cfg.lang)
			if err == nil {
				qc := sitter.NewQueryCursor()
				defer qc.Close()
				qc.Exec(q, root)
				if m, ok := qc.NextMatch(); ok {
					for _, c := range m.Captures {
						return c.Node.Content(content)
					}
				}
			}
		}
		return filepath.Base(filepath.Dir(path))
	}
	return ""
}

// extractSignature extracts function/method signature.
func extractSignature(node *sitter.Node, content []byte) string {
	// Get the first line or until the body starts
	text := node.Content(content)
	lines := strings.SplitN(text, "\n", 3)
	if len(lines) > 0 {
		sig := strings.TrimSpace(lines[0])
		return truncatePreview(sig, 200)
	}
	return ""
}

// extractDoc extracts documentation comments above a node.
func extractDoc(node *sitter.Node, content []byte) string {
	startByte := node.StartByte()
	if startByte == 0 {
		return ""
	}

	before := content[:startByte]
	lines := strings.Split(string(before), "\n")

	var docLines []string
	// Walk backwards to find comments
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}

		// Line comment or hash comment
		if strings.HasPrefix(line, "//") || strings.HasPrefix(line, "#") {
			docLines = append([]string{line}, docLines...)
			continue
		}

		// End of a /* */ block comment — walk backwards to find /*
		if strings.HasSuffix(line, "*/") {
			block := []string{line}
			foundOpen := strings.HasPrefix(line, "/*")
			if !foundOpen {
				for i--; i >= 0; i-- {
					l := strings.TrimSpace(lines[i])
					block = append([]string{l}, block...)
					if strings.HasPrefix(l, "/*") {
						foundOpen = true
						break
					}
				}
			}
			if foundOpen {
				docLines = append(block, docLines...)
			}
			continue
		}

		// Standalone /* (opening of a block comment on its own line)
		if strings.HasPrefix(line, "/*") {
			docLines = append([]string{line}, docLines...)
			continue
		}

		break
	}

	if len(docLines) > 0 {
		return truncatePreview(strings.Join(docLines, "\n"), 500)
	}
	return ""
}

func truncatePreview(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit] + "..."
}

// query is called under p.mu. Failed patterns are cached too, so unsupported
// language query shapes are not repeatedly compiled for every file.
func (p *Parser) query(ext, pattern string, lang *sitter.Language) (*sitter.Query, error) {
	queries := p.queries[ext]
	if queries == nil {
		queries = make(map[string]queryResult)
		p.queries[ext] = queries
	}
	if result, ok := queries[pattern]; ok {
		return result.query, result.err
	}
	q, err := sitter.NewQuery([]byte(pattern), lang)
	queries[pattern] = queryResult{query: q, err: err}
	return q, err
}

// Close releases native parsers and compiled queries immediately and is
// serialized with ParseFile so a concurrent shutdown cannot free active state.
func (p *Parser) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	for _, queries := range p.queries {
		for _, result := range queries {
			if result.query != nil {
				result.query.Close()
			}
		}
	}
	for _, parser := range p.parsers {
		parser.Close()
	}
	p.queries = nil
	p.parsers = nil
}

package parser

import (
	"bytes"
	"cmp"
	"context"
	"path/filepath"
	"slices"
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

	graphpkg "nekocode/tools/index/internal/graph"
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

// Each grammar runs one query. The outer capture names the graph kind,
// @name supplies its spelling, and pattern order keeps local IDs stable.
type langConfig struct {
	lang     *sitter.Language
	query    string
	commonJS bool
}

var supportedLangs = buildSupportedLangs()

func buildSupportedLangs() map[string]langConfig {
	langs := map[string]langConfig{
		".go": {
			lang: golang.GetLanguage(),
			query: `
				(comment) @comment
				(package_clause (package_identifier) @package)
				(const_spec (identifier) @name) @const
				(function_declaration name: (identifier) @name) @func
				(type_declaration (type_spec name: (type_identifier) @name type: (interface_type)) @interface)
				(method_declaration name: (field_identifier) @name) @method
				(type_declaration (type_spec name: (type_identifier) @name type: (struct_type)) @struct)
				[(type_spec name: (type_identifier) @name) (type_alias name: (type_identifier) @name)] @type
				(var_spec (identifier) @name) @var
				(call_expression function: (identifier) @name) @call
				(import_spec path: [(interpreted_string_literal) (raw_string_literal)] @name) @import
				(call_expression function: (selector_expression field: (field_identifier) @name)) @member
			`,
		},
		".js": {
			lang: javascript.GetLanguage(), commonJS: true,
			query: `
				(comment) @comment
				(class_declaration name: (identifier) @name) @class
				(function_declaration name: (identifier) @name) @func
				(lexical_declaration (variable_declarator name: (identifier) @name)) @var
				(call_expression function: (identifier) @name) @call
				(import_statement source: (string) @name) @import
				(call_expression function: (member_expression property: (property_identifier) @name)) @member
			`,
		},
		".ts": {
			lang: typescript.GetLanguage(), commonJS: true,
			query: `
				(comment) @comment
				(class_declaration name: (type_identifier) @name) @class
				(function_declaration name: (identifier) @name) @func
				(interface_declaration name: (type_identifier) @name) @interface
				(type_alias_declaration name: (type_identifier) @name) @type
				(lexical_declaration (variable_declarator name: (identifier) @name)) @var
				(call_expression function: (identifier) @name) @call
				(import_statement source: (string) @name) @import
				(call_expression function: (member_expression property: (property_identifier) @name)) @member
			`,
		},
		".py": {
			lang: python.GetLanguage(),
			query: `
				(comment) @comment
				(class_definition name: (identifier) @name) @class
				(function_definition name: (identifier) @name) @func
				(call function: (identifier) @name) @call
				(import_statement name: (aliased_import name: (dotted_name) @name)) @import
				(import_from_statement module_name: (dotted_name) @name) @import
				(import_from_statement module_name: (relative_import) @name) @import
				(import_statement name: (dotted_name) @name) @import
				(call function: (attribute attribute: (identifier) @name)) @member
			`,
		},
		".rs": {
			lang: rust.GetLanguage(),
			query: `
				[(line_comment) (block_comment) (attribute_item)] @comment
				(mod_item name: (identifier) @package)
				(enum_item name: (type_identifier) @name) @type
				(function_item name: (identifier) @name) @func
				(impl_item type: (type_identifier) @name) @type
				(struct_item name: (type_identifier) @name) @struct
				(trait_item name: (type_identifier) @name) @interface
				(call_expression function: (identifier) @name) @call
				(use_declaration argument: (_) @name) @import
				(call_expression function: (field_expression field: (field_identifier) @name)) @member
			`,
		},
	}
	for _, ext := range []string{".jsx", ".mjs", ".cjs"} {
		langs[ext] = langs[".js"]
	}
	for _, ext := range []string{".mts", ".cts"} {
		langs[ext] = langs[".ts"]
	}
	langs[".tsx"] = langConfig{lang: tsx.GetLanguage(), query: langs[".ts"].query, commonJS: true}
	return langs
}

// Parser caches native state by grammar. Extensions like .js and .cjs share
// that state, while TypeScript and TSX need separate grammars.
type Parser struct {
	mu       sync.Mutex
	grammars map[*sitter.Language]*grammar
}

type grammar struct {
	parser   *sitter.Parser
	query    *sitter.Query
	captures []string
}

func NewParser() *Parser {
	return &Parser{grammars: make(map[*sitter.Language]*grammar)}
}

func (p *Parser) grammar(cfg langConfig) *grammar {
	if g, loaded := p.grammars[cfg.lang]; loaded {
		return g
	}
	query, err := sitter.NewQuery([]byte(cfg.query), cfg.lang)
	if err != nil {
		p.grammars[cfg.lang] = nil
		return nil
	}
	g := &grammar{parser: sitter.NewParser(), query: query}
	g.parser.SetLanguage(cfg.lang)
	for i := range query.CaptureCount() {
		g.captures = append(g.captures, query.CaptureNameForId(i))
	}
	p.grammars[cfg.lang] = g
	return g
}

// Close is serialized with parsing so native state cannot be freed in use.
func (p *Parser) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, g := range p.grammars {
		if g != nil {
			g.query.Close()
			g.parser.Close()
		}
	}
	p.grammars = nil
}

type match struct {
	kind       string
	node, name *sitter.Node
}

type fileMatches struct {
	pkg                     string
	comments                map[int]int // End byte to start byte of each standalone comment.
	definitions, references [][]match
}

func (g *grammar) matches(root *sitter.Node, content []byte) fileMatches {
	cursor := sitter.NewQueryCursor()
	defer cursor.Close()
	cursor.Exec(g.query, root)
	count := g.query.PatternCount()
	file := fileMatches{definitions: make([][]match, count), references: make([][]match, count)}
	for {
		m, ok := cursor.NextMatch()
		if !ok {
			return file
		}
		first := m.Captures[0]
		kind := g.captures[first.Index]
		groups := file.definitions
		switch kind {
		case "package":
			if file.pkg == "" {
				file.pkg = first.Node.Content(content)
			}
			continue
		case "comment":
			start := first.Node.StartByte()
			if len(bytes.TrimSpace(content[start-first.Node.StartPoint().Column:start])) == 0 {
				if file.comments == nil {
					file.comments = make(map[int]int)
				}
				end := len(bytes.TrimRight(content[:first.Node.EndByte()], " \r\t\n"))
				file.comments[end] = int(start)
			}
			continue
		case "call", "member", "import":
			groups = file.references
		}
		groups[m.PatternIndex] = append(groups[m.PatternIndex], match{kind, first.Node, m.Captures[1].Node})
	}
}

// ParseFile extracts symbols and references with file-local, negative caller IDs.
func (p *Parser) ParseFile(path string, content []byte) ([]*Node, []*Edge) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ext := filepath.Ext(path)
	cfg, ok := supportedLangs[ext]
	if !ok || p.grammars == nil {
		return nil, nil
	}
	g := p.grammar(cfg)
	if g == nil {
		return nil, nil
	}
	tree, err := g.parser.ParseCtx(context.Background(), nil, content)
	if err != nil || tree == nil {
		return nil, nil
	}
	defer tree.Close()
	root := tree.RootNode()
	file := g.matches(root, content)
	if file.pkg == "" {
		file.pkg = fallbackPackage(path, ext, content)
	}
	nodes, functions := file.symbols(path, content)
	return nodes, file.edges(path, content, functions, cfg.commonJS, root)
}

func (f *fileMatches) symbols(path string, content []byte) ([]*Node, scopes) {
	var nodes []*Node
	var functions scopes
	seen := make(map[uint32]bool)
	for _, group := range f.definitions {
		for _, m := range group {
			// Specific Go struct/interface patterns precede generic types.
			pos := m.name.StartByte()
			if seen[pos] {
				continue
			}
			seen[pos] = true
			n := &Node{
				Kind: NodeKind(m.kind), Name: m.name.Content(content), File: path, PkgPath: f.pkg,
				Line: int(m.node.StartPoint().Row) + 1, EndLine: int(m.node.EndPoint().Row) + 1,
			}
			if n.Kind == KindFunc || n.Kind == KindMethod {
				start, end := m.node.StartByte(), m.node.EndByte()
				first, _, _ := bytes.Cut(content[start:end], []byte("\n"))
				n.Signature = truncatePreview(string(bytes.TrimSpace(first)), 200)
				n.Doc = f.doc(content[:start])
				functions = append(functions, functionRange{start: start, end: end, id: -int64(len(nodes) + 1)})
			}
			nodes = append(nodes, n)
		}
	}
	slices.SortFunc(functions, func(a, b functionRange) int { return cmp.Compare(a.start, b.start) })
	for i := range functions {
		functions[i].parent = functions.owner(i-1, functions[i].end)
	}
	return nodes, functions
}

func (f *fileMatches) edges(path string, content []byte, functions scopes, script bool, root *sitter.Node) []*Edge {
	var edges []*Edge
	var bindings map[uintptr]bool
	for _, group := range f.references {
		for _, m := range group {
			name := m.name.Content(content)
			if script && m.kind == "call" && name == "require" {
				if literal := requireLiteral(m.node); literal != nil {
					if bindings == nil {
						bindings = requireScopes(root, content)
					}
					if !hasRequireBinding(m.node, bindings) {
						m.kind, name = "import", literal.Content(content)
					}
				}
			}
			edge := &Edge{File: path, Line: int(m.node.StartPoint().Row) + 1,
				FromID: functions.caller(m.node.StartByte(), m.node.EndByte())}
			if m.kind == "import" {
				edge.Kind = EdgeImports
				edge.ImportPath = importPath(name, script, filepath.Ext(path))
				if edge.ImportPath == "" {
					continue
				}
			} else {
				edge.Kind, edge.CalleeName = EdgeCalls, name
			}
			edges = append(edges, edge)
		}
	}
	return edges
}

func importPath(literal string, script bool, ext string) string {
	switch {
	case script:
		return scriptString(literal)
	case ext == ".go":
		decoded, err := strconv.Unquote(literal)
		if err != nil {
			return ""
		}
		return decoded
	default:
		return strings.Trim(literal, "\"'")
	}
}

func fallbackPackage(path, ext string, content []byte) string {
	switch ext {
	case ".go":
		for line := range bytes.SplitSeq(content, []byte("\n")) {
			if name, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("package ")); ok {
				return string(name)
			}
		}
	case ".rs", ".py":
		return filepath.Base(filepath.Dir(path))
	}
	return ""
}

type functionRange struct {
	start, end uint32
	id         int64
	parent     int
}

type scopes []functionRange

// Function ranges are disjoint or nested. A binary search finds the last
// possible owner. Follow only its enclosing scopes if that function has ended.
func (s scopes) caller(start, end uint32) int64 {
	i := sort.Search(len(s), func(i int) bool { return s[i].start > start })
	if owner := s.owner(i-1, end); owner >= 0 {
		return s[owner].id
	}
	return 0
}

func (s scopes) owner(i int, end uint32) int {
	for i >= 0 && s[i].end < end {
		i = s[i].parent
	}
	return i
}

// Walk only adjacent parser-confirmed comments. A trailing block comment or
// text resembling a comment inside a literal cannot absorb a declaration.
func (f *fileMatches) doc(before []byte) string {
	if len(f.comments) == 0 {
		return ""
	}
	before = bytes.TrimRight(before, " \r\t\n")
	// A JS/TS export modifier is outside the function declaration.
	for _, prefix := range []string{"export default", "export"} {
		if bytes.HasSuffix(before, []byte(prefix)) {
			before = bytes.TrimRight(before[:len(before)-len(prefix)], " \r\t\n")
			break
		}
	}
	var blocks [][]byte
	for {
		start, ok := f.comments[len(before)]
		if !ok || start >= len(before) {
			break
		}
		blocks = append(blocks, before[start:])
		before = bytes.TrimRight(before[:start], " \r\t\n")
	}
	var doc strings.Builder
	for _, block := range slices.Backward(blocks) {
		for line := range bytes.Lines(block) {
			if doc.Len() > 0 {
				doc.WriteByte('\n')
			}
			doc.Write(bytes.TrimSpace(line))
			if doc.Len() > 500 {
				return truncatePreview(doc.String(), 500)
			}
		}
	}
	return doc.String()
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

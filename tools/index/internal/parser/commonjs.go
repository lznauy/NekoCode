package parser

import (
	"strings"

	"github.com/dop251/goja/ast"
	jsparser "github.com/dop251/goja/parser"
	sitter "github.com/smacker/go-tree-sitter"
)

// Decode JS escapes only for the uncommon specifiers that contain them.
func scriptString(literal string) string {
	if len(literal) < 2 || literal[0] != literal[len(literal)-1] {
		return ""
	}
	if !strings.ContainsRune(literal, '\\') {
		return literal[1 : len(literal)-1]
	}
	program, err := jsparser.ParseFile(nil, "", literal, 0, jsparser.WithDisableSourceMaps)
	if err == nil && len(program.Body) == 1 {
		if stmt, ok := program.Body[0].(*ast.ExpressionStatement); ok {
			if str, ok := stmt.Expression.(*ast.StringLiteral); ok {
				return str.Value.String()
			}
		}
	}
	return ""
}

// Only a single string literal passed directly to require denotes a static path.
func requireLiteral(call *sitter.Node) *sitter.Node {
	args := call.ChildByFieldName("arguments")
	if args == nil || args.Type() != "arguments" {
		return nil
	}
	var literal *sitter.Node
	for j := 0; j < int(args.NamedChildCount()); j++ {
		arg := args.NamedChild(j)
		if arg.IsExtra() {
			continue
		}
		if arg.Type() != "string" || literal != nil {
			return nil
		}
		literal = arg
	}
	return literal
}

func hasRequireBinding(node *sitter.Node, scopes map[uintptr]bool) bool {
	for n := node; n != nil; n = n.Parent() {
		if scopes[n.ID()] {
			return true
		}
	}
	return false
}

// Collect lexical bindings only when the file contains a literal require call.
// Local loaders must not create project dependencies, even before their
// declaration (var hoisting and lexical shadowing).
func requireScopes(root *sitter.Node, content []byte) map[uintptr]bool {
	scopes := make(map[uintptr]bool)
	var visit func(*sitter.Node)
	visit = func(n *sitter.Node) {
		switch n.Type() {
		case "identifier", "shorthand_property_identifier_pattern":
			if n.Content(content) == "require" {
				if scope := requireBindingScope(n); scope != nil {
					scopes[scope.ID()] = true
				}
			}
		}
		for j := 0; j < int(n.NamedChildCount()); j++ {
			visit(n.NamedChild(j))
		}
	}
	visit(root)
	return scopes
}

func requireBindingScope(id *sitter.Node) *sitter.Node {
	for child, p := id, id.Parent(); p != nil; child, p = p, p.Parent() {
		switch p.Type() {
		case "object_pattern", "array_pattern", "rest_pattern", "formal_parameters":
			continue
		case "pair_pattern", "assignment_pattern", "object_assignment_pattern", "required_parameter", "optional_parameter":
			if (p.Type() == "pair_pattern" && fieldIs(p, "value", child)) ||
				fieldIs(p, "left", child) || fieldIs(p, "pattern", child) {
				continue
			}
		case "variable_declarator":
			if fieldIs(p, "name", child) {
				decl := p.Parent()
				return bindingScope(decl, decl.Type() == "variable_declaration")
			}
		case "function_declaration", "generator_function_declaration", "class_declaration":
			if fieldIs(p, "name", child) {
				return bindingScope(p.Parent(), false)
			}
			if fieldIs(p, "parameters", child) {
				return p
			}
		case "function_expression", "generator_function", "class", "method_definition", "arrow_function", "catch_clause":
			if (p.Type() != "method_definition" && fieldIs(p, "name", child)) ||
				fieldIs(p, "parameter", child) || fieldIs(p, "parameters", child) {
				return p
			}
		case "import_specifier":
			if alias := p.ChildByFieldName("alias"); alias != nil && !child.Equal(alias) {
				return nil
			}
			fallthrough
		case "import_clause", "namespace_import":
			return bindingScope(p, true)
		case "for_in_statement":
			if kind := p.ChildByFieldName("kind"); kind != nil && fieldIs(p, "left", child) {
				if kind.Type() == "var" {
					return bindingScope(p, true)
				}
				return p
			}
		}
		return nil
	}
	return nil
}

func fieldIs(n *sitter.Node, field string, child *sitter.Node) bool {
	part := n.ChildByFieldName(field)
	return part != nil && child.Equal(part)
}

func bindingScope(n *sitter.Node, functionOnly bool) *sitter.Node {
	for ; n != nil; n = n.Parent() {
		switch n.Type() {
		case "program", "arrow_function", "function_expression", "function_declaration",
			"generator_function", "generator_function_declaration", "method_definition":
			return n
		case "statement_block", "for_in_statement", "for_statement", "switch_body", "class_static_block":
			if !functionOnly {
				return n
			}
		}
	}
	return nil
}

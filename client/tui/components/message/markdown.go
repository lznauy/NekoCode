package message

import (
	"strings"
	"sync"

	"nekocode/client/tui/styles"

	"charm.land/glamour/v2/ansi"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// nekocodeStyle is a custom glamour StyleConfig tuned for the "深夜书房" TUI
// theme. It keeps the structural formatting (table layout, list bullets,
// heading prefixes) from glamour's dark styles but re-maps the color palette
// to the project's teal / dark-gold / cat-eye-blue accents so rendered
// markdown blends with the surrounding chat UI instead of clashing with it.
var nekocodeStyle = ansi.StyleConfig{
	Document: ansi.StyleBlock{
		StylePrimitive: ansi.StylePrimitive{
			BlockPrefix: "\n",
			BlockSuffix: "\n",
			Color:       stringPtr("#a0a0a0"),
		},
		Margin: uintPtr(defaultMargin),
	},
	BlockQuote: ansi.StyleBlock{
		StylePrimitive: ansi.StylePrimitive{
			Color: stringPtr("#808080"),
		},
		Indent:      uintPtr(1),
		IndentToken: stringPtr("│ "),
	},
	List: ansi.StyleList{
		StyleBlock: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: stringPtr("#a0a0a0"),
			},
		},
		LevelIndent: defaultListIndent,
	},
	Heading: ansi.StyleBlock{
		StylePrimitive: ansi.StylePrimitive{
			BlockSuffix: "\n",
			Color:       stringPtr("#4ec9b0"),
			Bold:        boolPtr(true),
		},
	},
	H1: ansi.StyleBlock{
		StylePrimitive: ansi.StylePrimitive{
			Prefix: "# ",
			Bold:   boolPtr(true),
		},
	},
	H2: ansi.StyleBlock{
		StylePrimitive: ansi.StylePrimitive{
			Prefix: "## ",
		},
	},
	H3: ansi.StyleBlock{
		StylePrimitive: ansi.StylePrimitive{
			Prefix: "### ",
		},
	},
	H4: ansi.StyleBlock{
		StylePrimitive: ansi.StylePrimitive{
			Prefix: "#### ",
		},
	},
	H5: ansi.StyleBlock{
		StylePrimitive: ansi.StylePrimitive{
			Prefix: "##### ",
		},
	},
	H6: ansi.StyleBlock{
		StylePrimitive: ansi.StylePrimitive{
			Prefix: "###### ",
		},
	},
	Strikethrough: ansi.StylePrimitive{
		CrossedOut: boolPtr(true),
	},
	Emph: ansi.StylePrimitive{
		Italic: boolPtr(true),
	},
	Strong: ansi.StylePrimitive{
		Bold: boolPtr(true),
	},
	HorizontalRule: ansi.StylePrimitive{
		Color:  stringPtr("#434343"),
		Format: "\n" + strings.Repeat(styles.Horizontal, 32) + "\n",
	},
	Item: ansi.StylePrimitive{
		BlockPrefix: "• ",
	},
	Enumeration: ansi.StylePrimitive{
		BlockPrefix: ". ",
		Color:       stringPtr("#c9a96e"),
	},
	Task: ansi.StyleTask{
		StylePrimitive: ansi.StylePrimitive{},
		Ticked:         "✓ ",
		Unticked:       "· ",
	},
	Link: ansi.StylePrimitive{
		Color:     stringPtr("#7ec8e3"),
		Underline: boolPtr(true),
	},
	LinkText: ansi.StylePrimitive{
		Color: stringPtr("#7ec8e3"),
	},
	Image: ansi.StylePrimitive{
		Color:     stringPtr("#7ec8e3"),
		Underline: boolPtr(true),
	},
	ImageText: ansi.StylePrimitive{
		Color:  stringPtr("#7ec8e3"),
		Format: "image: {{.text}}",
	},
	Code: ansi.StyleBlock{
		StylePrimitive: ansi.StylePrimitive{
			Color: stringPtr("#c9a96e"),
		},
	},
	CodeBlock: ansi.StyleCodeBlock{
		StyleBlock: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: stringPtr("#d4b85a"),
			},
			Margin: uintPtr(defaultMargin),
		},
		Chroma: &ansi.Chroma{
			Text: ansi.StylePrimitive{
				Color: stringPtr("#a0a0a0"),
			},
			Error: ansi.StylePrimitive{
				Color: stringPtr("#e06c75"),
			},
			Comment: ansi.StylePrimitive{
				Color: stringPtr("#666666"),
			},
			CommentPreproc: ansi.StylePrimitive{
				Color: stringPtr("#7ec8e3"),
			},
			Keyword: ansi.StylePrimitive{
				Color: stringPtr("#7ec8e3"),
			},
			KeywordReserved: ansi.StylePrimitive{
				Color: stringPtr("#7ec8e3"),
			},
			KeywordNamespace: ansi.StylePrimitive{
				Color: stringPtr("#7ec8e3"),
			},
			KeywordType: ansi.StylePrimitive{
				Color: stringPtr("#c9a96e"),
			},
			Operator: ansi.StylePrimitive{
				Color: stringPtr("#4ec9b0"),
			},
			Punctuation: ansi.StylePrimitive{
				Color: stringPtr("#808080"),
			},
			Name: ansi.StylePrimitive{
				Color: stringPtr("#a0a0a0"),
			},
			NameConstant: ansi.StylePrimitive{
				Color: stringPtr("#4ec9b0"),
			},
			NameBuiltin: ansi.StylePrimitive{
				Color: stringPtr("#c9a96e"),
			},
			NameTag: ansi.StylePrimitive{
				Color: stringPtr("#7ec8e3"),
			},
			NameAttribute: ansi.StylePrimitive{
				Color: stringPtr("#98c379"),
			},
			NameClass: ansi.StylePrimitive{
				Color: stringPtr("#4ec9b0"),
			},
			NameDecorator: ansi.StylePrimitive{
				Color: stringPtr("#98c379"),
			},
			NameFunction: ansi.StylePrimitive{
				Color: stringPtr("#4ec9b0"),
			},
			LiteralNumber: ansi.StylePrimitive{
				Color: stringPtr("#d4b85a"),
			},
			LiteralString: ansi.StylePrimitive{
				Color: stringPtr("#98c379"),
			},
			LiteralStringEscape: ansi.StylePrimitive{
				Color: stringPtr("#7ec8e3"),
			},
			GenericDeleted: ansi.StylePrimitive{
				Color: stringPtr("#e06c75"),
			},
			GenericEmph: ansi.StylePrimitive{
				Italic: boolPtr(true),
			},
			GenericInserted: ansi.StylePrimitive{
				Color: stringPtr("#98c379"),
			},
			GenericStrong: ansi.StylePrimitive{
				Bold: boolPtr(true),
			},
			GenericSubheading: ansi.StylePrimitive{
				Color: stringPtr("#4ec9b0"),
			},
			Background: ansi.StylePrimitive{
				BackgroundColor: stringPtr("#1a1b26"),
			},
		},
	},
	Table: ansi.StyleTable{
		ColumnSeparator: stringPtr(tableColumn), CenterSeparator: stringPtr(tableCross), RowSeparator: stringPtr("─"),
		StyleBlock: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{},
		},
	},
	DefinitionDescription: ansi.StylePrimitive{
		BlockPrefix: "→ ",
	},
}

// Reuse glamour's default constants so structural formatting (margins,
// indents) stays consistent with the upstream dark styles.
const (
	defaultMargin     = 2
	defaultListIndent = 2
)

func boolPtr(b bool) *bool       { return &b }
func stringPtr(s string) *string { return &s }
func uintPtr(u uint) *uint       { return &u }

var (
	renderMu       sync.Mutex
	markdownParser = goldmark.New(
		goldmark.WithExtensions(extension.GFM, extension.DefinitionList),
		goldmark.WithParserOptions(
			parser.WithAutoHeadingID(),
			parser.WithInlineParsers(util.Prioritized(inlineMathParser{}, 150)),
			parser.WithBlockParsers(util.Prioritized(displayMathParser{}, 150)),
		),
	).Parser()
	renderers = map[renderKey]renderer.Renderer{}
)

type renderKey struct {
	width     int
	assistant bool
}

func getRenderer(key renderKey) renderer.Renderer {
	if r := renderers[key]; r != nil {
		return r
	}
	style := nekocodeStyle
	if key.assistant {
		// The assistant uses color and weight for headings. Keep source markers
		// in the user's prompt, where their literal text matters.
		for _, h := range []*ansi.StyleBlock{&style.H1, &style.H2, &style.H3, &style.H4, &style.H5, &style.H6} {
			h.Prefix = ""
		}
	}
	ansiRenderer := ansi.NewRenderer(ansi.Options{Styles: style, WordWrap: key.width})
	r := renderer.NewRenderer(renderer.WithNodeRenderers(util.Prioritized(ansiRenderer, 1000)))
	renderers[key] = r
	return r
}

func RenderMarkdown(content string, width int) string {
	return strings.TrimSpace(renderMarkdownDocument(content, width))
}

// Keep the document margins available to callers that supply their own gutter.
func renderMarkdownDocument(content string, width int) string {
	return renderDocument(content, width, false)
}

func renderDocument(content string, width int, assistant bool) string {
	if width <= 0 {
		width = 80
	}
	if strings.TrimSpace(content) == "" {
		return ""
	}
	// History preparation and the foreground UI share stateful Markdown renderers.
	renderMu.Lock()
	defer renderMu.Unlock()
	source := []byte(content)
	root := markdownParser.Parse(text.NewReader(source))
	if strings.ContainsAny(content, "$\\") {
		source = typesetMath(root, source, max(1, width-3*defaultMargin))
	}
	beforeWrap := len(source)
	source = withChineseBreaks(root, source)
	var rendered strings.Builder
	if err := getRenderer(renderKey{width: width, assistant: assistant}).Render(&rendered, source, root); err != nil {
		return content
	}
	out := rendered.String()
	if len(source) > beforeWrap {
		out = strings.ReplaceAll(out, cjkWrapHint, "")
	}
	return compactDescriptionTables(out)
}

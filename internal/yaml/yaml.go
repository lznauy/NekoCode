// Package yaml provides YAML frontmatter parsing.
package yaml

import (
	"fmt"
	"strings"
	"unicode"
)

// ParseYAMLFrontmatter extracts YAML frontmatter between --- delimiters.
// Returns the YAML bytes and the body text after the closing ---.
func ParseYAMLFrontmatter(content string) (yamlBytes []byte, body string, err error) {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.TrimLeftFunc(strings.TrimPrefix(content, "\ufeff"), unicode.IsSpace)
	opening, header, _ := strings.Cut(content, "\n")
	if strings.TrimRight(opening, " \t") != "---" {
		return nil, "", fmt.Errorf("missing frontmatter (---)")
	}
	for offset := 0; offset < len(header); {
		line, rest, more := strings.Cut(header[offset:], "\n")
		if strings.TrimRight(line, " \t") == "---" {
			// Trim surrounding blank lines without losing Markdown indentation.
			lines := strings.Split(rest, "\n")
			for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
				lines = lines[1:]
			}
			for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
				lines = lines[:len(lines)-1]
			}
			return []byte(header[:offset]), strings.Join(lines, "\n"), nil
		}
		if !more {
			break
		}
		offset += len(line) + 1
	}
	return nil, "", fmt.Errorf("unclosed frontmatter")
}

// Package text provides string formatting and parsing utilities.
package text

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// NormalizeTerminalOutput converts terminal-oriented output into stable plain text.
func NormalizeTerminalOutput(value string) string {
	// Plain UTF-8 has no escape sequences without ESC. A raw 8-bit C1
	// control makes the string invalid UTF-8 and must still reach the parser.
	if strings.Contains(value, "\x1b") || !utf8.ValidString(value) {
		value = ansi.Strip(value)
	}
	if !strings.Contains(value, "\r") {
		return value
	}
	value = strings.ReplaceAll(value, "\r\n", "\n")
	value = strings.ReplaceAll(value, "\n\r", "\n")
	return strings.ReplaceAll(value, "\r", "\n")
}

// TruncateByRune truncates s to max runes.
func TruncateByRune(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	for i := range s {
		if max == 0 {
			// Detach the preview from the large source and preserve rune conversion
			// semantics for malformed UTF-8 in a truncated prefix.
			if !utf8.ValidString(s[:i]) {
				return string([]rune(s[:i]))
			}
			return strings.Clone(s[:i])
		}
		max--
	}
	return s
}

// SplitPairs splits on commas that are not inside double-quoted segments.
func SplitPairs(s string) []string {
	var pairs []string
	start := 0
	inQuote := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			inQuote = !inQuote
		case '\\':
			if inQuote && i+1 < len(s) {
				i++ // skip escaped char
			}
		case ',':
			if !inQuote {
				pairs = append(pairs, s[start:i])
				start = i + 1
			}
		}
	}
	pairs = append(pairs, s[start:])
	return pairs
}

// FormatTokens formats a token count for display (e.g. 1200 → "1.2k", 1500000 → "1.5m").
func FormatTokens(n int) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fm", float64(n)/1_000_000)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

package lspcore

import (
	"fmt"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// Position is a zero-based LSP position. Character is counted in the encoding
// the server negotiated at initialize (utf-16 by default, utf-8 when both sides
// agree).
type Position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

// Range is a half-open span between two positions.
type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

// Location is a file URI plus a range, the shape definition/references return.
type Location struct {
	URI   string `json:"uri"`
	Range Range  `json:"range"`
}

func pathToURI(p string) string {
	p = filepath.ToSlash(p)
	u := url.URL{Scheme: "file", Path: p}
	if runtime.GOOS == "windows" {
		if strings.HasPrefix(p, "//") {
			host, path, _ := strings.Cut(p[2:], "/")
			u.Host, u.Path = host, "/"+path
		} else if len(p) > 1 && p[1] == ':' {
			u.Path = "/" + p
		}
	}
	return u.String()
}

// uriToPath returns an empty string for locations outside the local filesystem.
func uriToPath(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" || u.User != nil || u.Path == "" {
		return ""
	}
	p := u.Path
	localHost := u.Host == "" || strings.EqualFold(u.Host, "localhost")
	if runtime.GOOS == "windows" {
		if localHost && len(p) > 2 && p[0] == '/' && p[2] == ':' {
			p = p[1:]
		} else if u.Host != "" {
			p = "//" + u.Host + p
		}
	} else if !localHost {
		return ""
	}
	path := filepath.FromSlash(p)
	if !filepath.IsAbs(path) {
		return ""
	}
	return path
}

// LSP counts CRLF, standalone CR and LF as one line break each.
func documentLines(content string) []string {
	if strings.Contains(content, "\r") {
		content = strings.ReplaceAll(content, "\r\n", "\n")
		content = strings.ReplaceAll(content, "\r", "\n")
	}
	return strings.Split(content, "\n")
}

// locate finds symbol on the 1-based line of content and returns the LSP
// position of its first byte, converting the byte column into the server's
// encoding. For a qualified symbol ("greet.Greet", "json.loads") the cursor
// must land on the identifier after the last dot: pointing at the package or
// module prefix makes gopls/pyright resolve the import line or module file
// instead of the symbol.
func locate(content string, line1 int, symbol, enc string, occurrence ...int) (Position, error) {
	lines := documentLines(content)
	if line1 < 1 || line1 > len(lines) {
		return Position{}, fmt.Errorf("line %d out of range (file has %d lines)", line1, len(lines))
	}
	text := lines[line1-1]
	if strings.TrimSpace(symbol) == "" || strings.HasSuffix(symbol, ".") {
		return Position{}, fmt.Errorf("symbol must contain a nonempty identifier")
	}
	columns := symbolColumns(text, symbol)
	if len(columns) == 0 {
		if i := strings.LastIndex(symbol, "."); i >= 0 {
			// Symbol not verbatim on the line; try its final identifier alone.
			columns = symbolColumns(text, symbol[i+1:])
			symbol = symbol[i+1:]
		}
	}
	if len(columns) == 0 {
		return Position{}, fmt.Errorf("symbol %q not found on line %d", symbol, line1)
	}
	index := 0
	if len(occurrence) > 0 && occurrence[0] != 0 {
		if occurrence[0] < 1 || occurrence[0] > len(columns) {
			return Position{}, fmt.Errorf("occurrence must be between 1 and %d for symbol %q on line %d", len(columns), symbol, line1)
		}
		index = occurrence[0] - 1
	} else if len(columns) > 1 {
		return Position{}, fmt.Errorf("symbol %q matches %d times on line %d; supply occurrence (1-based, left to right) or a more qualified symbol", symbol, len(columns), line1)
	}
	col := columns[index]
	if i := strings.LastIndex(symbol, "."); i >= 0 {
		col += i + 1
	}
	return Position{Line: line1 - 1, Character: encodeChar(text[:col], enc)}, nil
}

func symbolColumns(text, symbol string) []int {
	var columns []int
	first, _ := utf8.DecodeRuneInString(symbol)
	last, _ := utf8.DecodeLastRuneInString(symbol)
	for offset := 0; offset < len(text); {
		i := strings.Index(text[offset:], symbol)
		if i < 0 {
			break
		}
		i += offset
		end := i + len(symbol)
		before, _ := utf8.DecodeLastRuneInString(text[:i])
		after, _ := utf8.DecodeRuneInString(text[end:])
		if (!identifierRune(first) || !identifierRune(before)) && (!identifierRune(last) || !identifierRune(after)) {
			columns = append(columns, i)
		}
		// Qualified names can overlap (a.a appears twice in a.a.a).
		_, width := utf8.DecodeRuneInString(text[i:])
		offset = i + width
	}
	return columns
}

func identifierRune(r rune) bool {
	return r == '_' || r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)
}

func encodeChar(prefix, enc string) int {
	if enc == encodingUTF8 {
		return len(prefix)
	}
	return len(utf16.Encode([]rune(prefix)))
}

const (
	encodingUTF8  = "utf-8"
	encodingUTF16 = "utf-16"
)

// Package secrets prevents loaded application credentials from being echoed by
// tool output. It is not a general secret detector or filesystem isolation.
package secrets

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"sync"
)

const Replacement = "[REDACTED_CREDENTIAL]"

// Published tables are immutable. A stream takes one snapshot per chunk so
// registration can proceed without waiting for a large output to be scanned.
type patterns [256][]string

var registry struct {
	sync.Mutex
	values       map[string]struct{}
	plain, lines *patterns
}

// Register retains known credential values only in memory for output filtering.
func Register(values ...string) {
	registry.Lock()
	defer registry.Unlock()
	if registry.values == nil {
		registry.values = map[string]struct{}{}
	}
	before := len(registry.values)
	for _, v := range values {
		if v == "" {
			continue
		}
		// JSON file readers may echo the escaped spelling rather than its value.
		b, _ := json.Marshal(v)
		registry.values[v] = struct{}{}
		registry.values[string(b[1:len(b)-1])] = struct{}{}
	}
	if len(registry.values) != before {
		registry.plain, registry.lines = nil, nil
	}
}

// Build once on demand. Loading a configuration may register many values
// before the first output, and only file previews need normalized patterns.
func current(keepLineBreaks bool) *patterns {
	registry.Lock()
	defer registry.Unlock()
	if len(registry.values) == 0 {
		return nil
	}
	slot := &registry.plain
	if keepLineBreaks {
		slot = &registry.lines
	}
	if *slot != nil {
		return *slot
	}
	table := &patterns{}
	for s := range registry.values {
		table[s[0]] = append(table[s[0]], s)
		if keepLineBreaks && strings.ContainsRune(s, '\r') {
			// File editing normalizes CRLF and bare CR to LF before diffing.
			n := strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
			table[n[0]] = append(table[n[0]], n)
		}
	}
	for i := range table {
		slices.SortFunc(table[i], func(a, b string) int { return len(b) - len(a) })
	}
	*slot = table
	return table
}

type Filter struct {
	pending []byte
}

// NewFilter follows loaded credentials for one output stream. A filter must
// not be shared by concurrent streams. Finish with Transform(nil, true).
func NewFilter() *Filter { return &Filter{} }

func (f *Filter) Transform(p []byte, final bool) []byte {
	if len(f.pending) != 0 {
		p = append(f.pending, p...)
	}
	table := current(false)
	out, consumed := table.replace(p, final, false)
	f.pending = bytes.Clone(p[consumed:])
	if out == nil {
		return bytes.Clone(p[:consumed])
	}
	return out
}

func Redact(text string) string { return redact(text, false) }

// RedactPreservingLines keeps source line numbers intact for file previews.
func RedactPreservingLines(text string) string { return redact(text, true) }

func redact(text string, keepLineBreaks bool) string {
	table := current(keepLineBreaks)
	if table == nil {
		return text
	}
	out, _ := table.replace([]byte(text), true, keepLineBreaks)
	if out == nil {
		return text
	}
	return string(out)
}

// replace returns nil for an unchanged prefix. Bytes after consumed are a
// possible partial credential or marker, held until the next stream chunk.
func (table *patterns) replace(data []byte, final, keepLineBreaks bool) (out []byte, consumed int) {
	start := 0
scan:
	for consumed < len(data) {
		i := consumed
		remaining := data[i:]
		protected := false
		if data[i] == Replacement[0] {
			protected = bytes.HasPrefix(remaining, []byte(Replacement))
			if !final && len(remaining) < len(Replacement) && bytes.HasPrefix([]byte(Replacement), remaining) {
				break
			}
		}
		if table != nil {
			for _, s := range table[data[i]] {
				if protected && len(s) <= len(Replacement) {
					continue
				}
				if len(remaining) < len(s) && !final && bytes.HasPrefix([]byte(s), remaining) {
					break scan
				}
				if !bytes.HasPrefix(remaining, []byte(s)) {
					continue
				}
				if out == nil {
					out = make([]byte, 0, len(data))
				}
				out = append(out, data[start:i]...)
				out = append(out, Replacement...)
				if keepLineBreaks {
					for range strings.Count(s, "\n") {
						out = append(out, '\n')
					}
				}
				consumed += len(s)
				start = consumed
				continue scan
			}
		}
		if protected {
			consumed += len(Replacement)
		} else {
			consumed++
		}
	}
	if out != nil {
		out = append(out, data[start:consumed]...)
	}
	return out, consumed
}

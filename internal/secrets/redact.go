// Package secrets prevents loaded application credentials from being echoed by
// tool output. It is not a general secret detector or filesystem isolation.
package secrets

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

const Replacement = "[REDACTED_CREDENTIAL]"

// Published tables are immutable. A stream takes one snapshot per chunk so
// registration can proceed without waiting for a large output to be scanned.
type patterns struct {
	buckets [256][]string
	active  [256]bool // true if byte may start a registered secret or Replacement
}

var registry struct {
	sync.Mutex
	values     map[string]struct{}
	plainPtr   atomic.Pointer[patterns]
	linesPtr   atomic.Pointer[patterns]
	hasEntries atomic.Bool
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
		registry.plainPtr.Store(nil)
		registry.linesPtr.Store(nil)
		registry.hasEntries.Store(len(registry.values) > 0)
	}
}

// Build once on demand. Loading a configuration may register many values
// before the first output, and only file previews need normalized patterns.
func current(keepLineBreaks bool) *patterns {
	if !registry.hasEntries.Load() {
		return nil
	}
	slot := &registry.plainPtr
	if keepLineBreaks {
		slot = &registry.linesPtr
	}
	if cached := slot.Load(); cached != nil {
		return cached
	}
	registry.Lock()
	defer registry.Unlock()
	if len(registry.values) == 0 {
		return nil
	}
	if cached := slot.Load(); cached != nil {
		return cached
	}
	table := &patterns{}
	table.active[Replacement[0]] = true
	for s := range registry.values {
		table.buckets[s[0]] = append(table.buckets[s[0]], s)
		table.active[s[0]] = true
		if keepLineBreaks && strings.ContainsRune(s, '\r') {
			// File editing normalizes CRLF and bare CR to LF before diffing.
			n := strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
			table.buckets[n[0]] = append(table.buckets[n[0]], n)
			table.active[n[0]] = true
		}
	}
	for i := range table.buckets {
		slices.SortFunc(table.buckets[i], func(a, b string) int { return len(b) - len(a) })
	}
	slot.Store(table)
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
	if table == nil {
		return nil, len(data)
	}
	start := 0
	n := len(data)
scan:
	for consumed < n {
		// Fast inner loop skips bytes that cannot start any registered secret or Replacement.
		for consumed < n && !table.active[data[consumed]] {
			consumed++
		}
		if consumed >= n {
			break
		}
		i := consumed
		remaining := data[i:]
		protected := false
		if data[i] == Replacement[0] {
			protected = bytes.HasPrefix(remaining, []byte(Replacement))
			if !final && len(remaining) < len(Replacement) && bytes.HasPrefix([]byte(Replacement), remaining) {
				break
			}
		}
		for _, s := range table.buckets[data[i]] {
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
				out = make([]byte, 0, n)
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

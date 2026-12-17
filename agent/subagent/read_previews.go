package subagent

import (
	"strings"
	"sync/atomic"

	textutil "nekocode/internal/text"
	"nekocode/provider/types"
)

// Keep references only to projected read results for this request. Tool calls in
// one batch may run concurrently. No transcript, file or output store lookup.
type readPreviews struct{ current atomic.Pointer[[]string] }

func (p *readPreviews) replace(messages []types.Message) {
	var reads []string
	for _, m := range messages {
		if m.Role != "tool" || m.ReadID == "" || m.IsError {
			continue
		}
		content := m.Content
		if strings.HasPrefix(content, "[Tool output truncated.") {
			_, content, _ = strings.Cut(content, "\n")
		}
		header, body, ok := strings.Cut(content, "\n")
		if ok && strings.HasPrefix(header, "[") && strings.HasSuffix(header, "]") && strings.Contains(header, "#") && body != "" {
			reads = append(reads, content)
		}
	}
	p.current.Store(&reads)
}

func (p *readPreviews) find(query string) string {
	const empty = "No match in visible read previews. Files may contain other matches."
	reads := p.current.Load()
	if reads == nil {
		return empty
	}
	var out strings.Builder
	seen := map[string]bool{}
	for i := len(*reads) - 1; i >= 0; i-- {
		header, body, ok := strings.Cut((*reads)[i], "\n")
		if !ok || !strings.Contains(body, query) {
			continue
		}
		lines := strings.Split(body, "\n")
		for j, line := range lines {
			if !strings.Contains(line, query) || seen[header+line] {
				continue
			}
			if len(seen) == 8 {
				return out.String() + "\nMore matches omitted."
			}
			seen[header+line] = true
			out.WriteString(textutil.TruncateByRune(header, 240) + "\n")
			for _, s := range lines[max(0, j-1):min(len(lines), j+2)] {
				// Mark clipped lines and keep a late match visible even on long lines.
				if pos := strings.Index(s, query); s == line && pos+len(query) > 220 {
					prefix, _, _ := strings.Cut(s, ":")
					s = textutil.TruncateByRune(prefix, 12) + ":…" + s[pos:]
				}
				if clipped := textutil.TruncateByRune(s, 220); clipped != s {
					s = clipped + "…"
				}
				out.WriteString(s + "\n")
			}
		}
	}
	if out.Len() == 0 {
		return empty
	}
	return out.String()
}

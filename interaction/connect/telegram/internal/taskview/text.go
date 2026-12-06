package taskview

import (
	"fmt"
	"html"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	nethtml "golang.org/x/net/html"

	"nekocode/interaction/connect"
	"nekocode/util/text"
)

const maxTelegramBody = 3600

// HTMLEscape escapes s for Telegram's HTML parse mode.
func HTMLEscape(s string) string {
	return html.EscapeString(s)
}

func htmlTitle(s string) string {
	return "<b>" + HTMLEscape(s) + "</b>"
}

func htmlCode(s string) string {
	return "<code>" + HTMLEscape(s) + "</code>"
}

func htmlPre(s string) string {
	return "<pre>" + HTMLEscape(s) + "</pre>"
}

// markdownBody renders LLM result text as Telegram HTML via the markdown
// converter, truncated to max runes first (truncation may leave an unclosed
// construct; the converter degrades those gracefully).
func markdownBody(s string, max int) string {
	return MarkdownToHTML(connect.TruncateRunes(strings.TrimSpace(s), max))
}

func labelText(label, value string) string {
	if strings.TrimSpace(value) == "" {
		return HTMLEscape(label + ":")
	}
	return HTMLEscape(label + ": " + value)
}

func labelCode(label, value string) string {
	if strings.TrimSpace(value) == "" {
		return HTMLEscape(label + ":")
	}
	return HTMLEscape(label+": ") + htmlCode(value)
}

func compactMessage(parts ...string) string {
	lines := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			if len(lines) > 0 && lines[len(lines)-1] != "" {
				lines = append(lines, "")
			}
			continue
		}
		lines = append(lines, part)
	}
	out := strings.TrimSpace(strings.Join(lines, "\n"))
	return splitMessageHTML(out, maxTelegramBody, true)[0]
}

// PlainText renders the message as unformatted text, spelling out link targets.
func PlainText(body string) string {
	text, _ := plainMessage(body, 0)
	return text
}

// TextLink uses the UTF-16 offsets required by Telegram message entities.
type TextLink struct {
	Type   string `json:"type"`
	Offset int    `json:"offset"`
	Length int    `json:"length"`
	URL    string `json:"url"`
}

// PlainRetry keeps link destinations readable when Telegram rejects generated HTML.
// If spelling out the URLs would overflow a single message or edit, keep the
// original labels and attach their destinations as explicit text_link entities.
func PlainRetry(body string) (string, []TextLink) {
	return plainMessage(body, 4096)
}

func plainMessage(body string, limit int) (string, []TextLink) {
	var visible, expanded strings.Builder
	var links []TextLink
	var url string
	var labelStart, labelOffset, offset int
	finishLink := func() {
		if url == "" {
			return
		}
		label := visible.String()[labelStart:]
		switch label {
		case "":
			expanded.WriteString(url)
			// A link needs a visible label even if the URL alone exceeds the limit.
			visible.WriteRune('↗')
			offset++
		case url:
			// The label already spells out the destination.
		default:
			expanded.WriteString(" (")
			expanded.WriteString(url)
			expanded.WriteByte(')')
		}
		links = append(links, TextLink{Type: "text_link", Offset: labelOffset, Length: offset - labelOffset, URL: url})
		url = ""
	}

	tokens := nethtml.NewTokenizer(strings.NewReader(body))
	for {
		switch tokens.Next() {
		case nethtml.StartTagToken:
			tag := tokens.Token()
			if tag.Data == "a" {
				finishLink()
				for _, attr := range tag.Attr {
					if attr.Key == "href" {
						url, labelStart, labelOffset = attr.Val, visible.Len(), offset
						break
					}
				}
			}
		case nethtml.EndTagToken:
			name, _ := tokens.TagName()
			if string(name) == "a" {
				finishLink()
			}
		case nethtml.TextToken:
			value := string(tokens.Text())
			expanded.WriteString(value)
			visible.WriteString(value)
			offset += utf16Length(value)
		case nethtml.ErrorToken:
			finishLink()
			if limit == 0 || len(links) == 0 || utf8.RuneCountInString(expanded.String()) <= limit {
				return expanded.String(), nil
			}
			return visible.String(), links
		}
	}
}

func utf16Length(s string) int {
	var n int
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// SplitMessageHTML divides generated Telegram HTML at visible text boundaries.
// Each part can be sent independently, including when a link or code block spans parts.
func SplitMessageHTML(body string, limit int) []string {
	return splitMessageHTML(body, limit, false)
}

func splitMessageHTML(body string, limit int, truncate bool) []string {
	if limit < 1 || len(body) <= limit {
		return []string{body}
	}
	type tag struct{ name, opening string }
	var open []tag
	var parts []string
	var part strings.Builder
	remaining := limit
	z := nethtml.NewTokenizer(strings.NewReader(body))
	for {
		switch z.Next() {
		case nethtml.ErrorToken:
			if len(parts) == 0 {
				return []string{body}
			}
			return append(parts, part.String())
		case nethtml.StartTagToken:
			raw := string(z.Raw())
			name, _ := z.TagName()
			open = append(open, tag{string(name), raw})
			part.WriteString(raw)
		case nethtml.EndTagToken:
			part.Write(z.Raw())
			if len(open) > 0 {
				open = open[:len(open)-1]
			}
		case nethtml.TextToken:
			value := []rune(string(z.Text()))
			for len(value) > remaining {
				cut := remaining
				if !truncate {
					// Prefer a line boundary, keeping the newline in the message.
					for i := cut - 1; i >= limit/2; i-- {
						if value[i] == '\n' {
							cut = i + 1
							break
						}
					}
				}
				part.WriteString(HTMLEscape(string(value[:cut])))
				if truncate {
					part.WriteRune('…')
				}
				for i := len(open) - 1; i >= 0; i-- {
					part.WriteString("</" + open[i].name + ">")
				}
				parts = append(parts, part.String())
				if truncate {
					return parts
				}
				part.Reset()
				for _, t := range open {
					part.WriteString(t.opening)
				}
				remaining = limit
				value = value[cut:]
			}
			part.WriteString(HTMLEscape(string(value)))
			remaining -= len(value)
		}
	}
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	line := strings.SplitN(s, "\n", 2)[0]
	return text.TruncateByRune(line, 120)
}

func stringArg(args map[string]any, key string) (string, bool) {
	v, ok := args[key]
	if !ok {
		return "", false
	}
	switch t := v.(type) {
	case string:
		return t, true
	default:
		return fmt.Sprint(t), true
	}
}

package text

import "strings"

// AssistantTextDecoder removes CSI sequences matching ESC [ [0-9;:]* [a-zA-Z].
// A sequence can span model tokens. Other bytes, including malformed escapes,
// are part of the model's text and are preserved.
type AssistantTextDecoder struct {
	pending strings.Builder
}

func (d *AssistantTextDecoder) Decode(chunk string) string {
	if d.pending.Len() == 0 && !strings.ContainsRune(chunk, '\x1b') {
		return chunk
	}
	var out strings.Builder
	for i := 0; i < len(chunk); i++ {
		b := chunk[i]
		switch d.pending.Len() {
		case 0:
		case 1:
			if b == '[' {
				d.pending.WriteByte(b)
				continue
			}
		default:
			if b >= '0' && b <= '9' || b == ';' || b == ':' {
				d.pending.WriteByte(b)
				continue
			}
			if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' {
				d.pending.Reset()
				continue
			}
		}
		if d.pending.Len() > 0 {
			out.WriteString(d.Finish())
		}
		if b == '\x1b' {
			d.pending.WriteByte(b)
		} else {
			out.WriteByte(b)
		}
	}
	return out.String()
}

// Finish returns any incomplete sequence as literal text.
func (d *AssistantTextDecoder) Finish() string {
	tail := d.pending.String()
	d.pending.Reset()
	return tail
}

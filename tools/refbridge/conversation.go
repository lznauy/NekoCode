package refbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"nekocode/internal/secrets"
	textutil "nekocode/internal/text"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

const HistoryKind = "history"

// Project only public dialogue. Never search tool bodies, provider reasoning,
// attachments or host hints, even if they contain a matching substring.
func publicDialogue(m types.Message) string {
	if m.IsPublicUserInput() {
		return secrets.Redact(protocol.VisibleInputText(m.Content))
	}
	if m.Role != "assistant" || m.Actor.ID == "" || m.Actor.Revision == "" {
		return ""
	}
	var decoder textutil.AssistantTextDecoder
	return secrets.Redact(decoder.Decode(m.PublicAssistantText()) + decoder.Finish())
}

func (s Source) history(ctx context.Context, session string, q Query, base int, tail []types.Message) (Page, error) {
	out := Page{SessionID: session, Items: []Reference{}}
	if s.Conversation == nil || len(q.Search) > 128 || q.Offset < 0 || q.ID == "" && q.Offset != 0 {
		return out, fmt.Errorf("invalid conversation query")
	}
	end := historyEnd(base, len(tail), q.Before)
	exact := q.ID != ""
	if exact {
		seq, err := messageSequence(q.ID)
		if err != nil || q.Before != 0 || q.Search != "" {
			return out, fmt.Errorf("invalid conversation reference")
		}
		out.Status = "missing"
		if seq > end {
			return out, nil
		}
		end = seq
		q.Limit = 1
	}
	// Bound both raw records scanned and encoded output. Keep an exclusive
	// cursor even when the entire page consists of hidden or nonmatching rows.
	remaining := core.MaxOutputBytes - 1024
	for seq := end; seq > 0 && out.Scanned < q.Limit; seq-- {
		m, err := s.scanRecord(ctx, &out, seq, base, tail)
		if err != nil {
			return Page{}, err
		}
		if s.visible(m) {
			item, err := historyPreview(m, seq, q)
			if err != nil {
				return Page{}, err
			}
			if item.ID != "" {
				data, _ := json.Marshal(item)
				if len(data)+1 > remaining {
					break
				}
				remaining -= len(data) + 1
				out.Items = append(out.Items, item)
				if exact {
					out.Status = "available"
				}
			}
		}
		if !exact {
			out.Before = seq
			out.HasMore = seq > 1
		}
	}
	return out, nil
}

// Search returns a short excerpt around the match. Exact lookups instead
// page forward by UTF-8 byte offset in the same public, redacted text.
func historyPreview(m types.Message, seq int, q Query) (Reference, error) {
	text := publicDialogue(m)
	if text == "" {
		return Reference{}, nil
	}
	start, size := q.Offset, 2048
	if q.ID == "" {
		match := strings.Index(text, q.Search)
		if match < 0 {
			return Reference{}, nil
		}
		start, size = max(0, match-96), 384
		for start > 0 && !utf8.RuneStart(text[start]) {
			start--
		}
	}
	if start >= len(text) || !utf8.RuneStart(text[start]) {
		return Reference{}, fmt.Errorf("invalid conversation offset")
	}
	stop := min(len(text), start+size)
	for stop < len(text) && !utf8.RuneStart(text[stop]) {
		stop--
	}
	item := Reference{Kind: "message", Source: m.Role, Sequence: seq, ID: "message." + strconv.Itoa(seq), Preview: text[start:stop]}
	if stop < len(text) {
		item.NextOffset = stop
	}
	return item, nil
}

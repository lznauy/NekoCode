package refbridge

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"

	"nekocode/internal/secrets"
	textutil "nekocode/internal/text"
	"nekocode/protocol"
	"nekocode/provider/types"
	toolcore "nekocode/tools/core"
	"nekocode/tools/workspace"
)

// Read assumes its caller has bound this source, scope and tail to one actor.
// Source failures are redacted; inspection never grants read or write access.
func (s Source) Read(ctx context.Context, sessionID string, q Query, base int, tail []types.Message) (Page, error) {
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	if q.TaskID != "" || q.AttemptID != "" {
		return Page{}, fmt.Errorf("explicit attempt requires parent binding")
	}
	if sessionID == "" || base < 0 || base > math.MaxInt-len(tail) || q.Before < 0 || q.Limit < 1 || q.Limit > MaxPageRecords {
		return Page{}, fmt.Errorf("invalid reference page")
	}
	switch q.Kind {
	case HistoryKind:
		return s.history(ctx, sessionID, q, base, tail)
	case EvidenceKind:
		return s.readEvidence(ctx, sessionID, q, base, tail, 1)
	case "":
		if q.ID == "" {
			return s.list(ctx, sessionID, q, base, tail)
		}
		return s.inspect(ctx, sessionID, q.ID, base, tail)
	default:
		return Page{}, fmt.Errorf("invalid reference kind")
	}
}

func (s Source) list(ctx context.Context, sessionID string, q Query, base int, tail []types.Message) (Page, error) {
	out := Page{SessionID: sessionID, Items: []Reference{}}
	page, err := s.referencePage(ctx, base, tail, q.Before, q.Limit, 64*1024)
	if cancelErr := ctx.Err(); cancelErr != nil {
		return out, cancelErr
	}
	if err != nil {
		return out, fmt.Errorf("reference history unavailable")
	}
	out.Before, out.HasMore, out.Scanned = page.Before, page.HasMore, len(page.Records)
	for _, record := range page.Records {
		if !s.visible(record.Message) {
			continue
		}
		if ref, ok := reference(sessionID, record.Sequence, record.Message); ok {
			out.Items = append(out.Items, ref)
		}
	}
	return out, nil
}

func (s Source) inspect(ctx context.Context, sessionID, id string, base int, tail []types.Message) (Page, error) {
	out := Page{SessionID: sessionID, Items: []Reference{}, Status: "missing"}
	kind, _, _ := strings.Cut(id, ".")
	var seq int
	var err error
	switch kind {
	case "message":
		if s.Conversation == nil {
			return out, fmt.Errorf("invalid conversation reference")
		}
		seq, err = messageSequence(id)
	case "skill", "artifact":
		seq, err = Sequence(id)
	default:
		return out, fmt.Errorf("invalid reference ID")
	}
	if err != nil {
		return out, err
	}
	msg, found, err := s.record(ctx, seq, base, tail)
	if err != nil || !found {
		return out, err
	}
	visible := s.visible(msg)
	if kind == "message" {
		if visible {
			out.Excerpt = s.Conversation(msg, seq)
			if out.Excerpt != "" {
				out.Status, out.Before = "available", seq
			}
		}
		return out, nil
	}
	out.Scanned, out.Before, out.HasMore = 1, seq, seq > 1
	if !visible && kind != "skill" {
		return out, nil
	}
	ref, ok := reference(sessionID, seq, msg)
	if !ok || ref.ID != id {
		if visible {
			out.Status = "changed"
		}
		return out, nil
	}
	if kind == "skill" {
		out.Status = s.skillStatus(ctx, ref, visible)
		if !visible && out.Status == "missing" {
			return out, nil
		}
	} else {
		out.Status, out.Path = inspectArtifact(ctx, msg.ToolOutput)
	}
	out.Items = append(out.Items, ref)
	return out, nil
}

// A known skill alias may be compared with the caller's current definition.
// Use a single lookup for visibility and content, even during a registry refresh.
func (s Source) skillStatus(ctx context.Context, ref Reference, visible bool) string {
	bound := toolcore.OutputStoreFromContext(ctx) != nil
	var current string
	var exists bool
	if s.Skill != nil && (bound || !visible) {
		current, exists = s.Skill(ref.Name)
	}
	if !visible && !exists {
		return "missing"
	}
	if s.Skill == nil || !bound {
		return "unavailable"
	}
	if !exists {
		return "missing"
	}
	if ref.Source == "tool" {
		current = textutil.NormalizeTerminalOutput(secrets.Redact(current))
	}
	if types.SkillContentHash(current) != ref.ContentHash {
		return "changed"
	}
	return "available"
}

func inspectArtifact(ctx context.Context, artifact protocol.ToolOutputArtifact) (status, path string) {
	manager, ok := workspace.FromContext(ctx)
	store := toolcore.OutputStoreFromContext(ctx)
	if !ok || store == nil {
		return "unavailable", ""
	}
	_, _, allowed, err := manager.CheckRead(artifact.Path)
	if err != nil || !allowed {
		return "unavailable", ""
	}
	// Existence details are returned only inside the already authorized scope.
	if _, err := os.Lstat(artifact.Path); errors.Is(err, os.ErrNotExist) {
		return "missing", ""
	}
	if err := store.CheckArtifact(artifact); err != nil {
		return "unavailable", ""
	}
	return "available", artifact.Path
}

func (s Source) record(ctx context.Context, sequence, base int, tail []types.Message) (types.Message, bool, error) {
	if err := ctx.Err(); err != nil {
		return types.Message{}, false, err
	}
	if sequence > base {
		if sequence-base > len(tail) {
			return types.Message{}, false, nil
		}
		return tail[sequence-base-1], true, nil
	}
	if s.Record == nil {
		return types.Message{}, false, fmt.Errorf("reference history unavailable")
	}
	msg, found, err := s.Record(ctx, sequence, base)
	if canceled := ctx.Err(); canceled != nil {
		return types.Message{}, false, canceled
	}
	if err != nil {
		return types.Message{}, false, fmt.Errorf("reference history unavailable")
	}
	return msg, found, nil
}

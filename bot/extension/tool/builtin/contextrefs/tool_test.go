package contextrefs

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"

	"nekocode/bot/extension/tool/runtime/refbridge"
	"nekocode/bot/provider/types"
)

func TestToolValidatesQueryWithoutAcceptingCallerPathsOrScope(t *testing.T) {
	tool := New()
	calls := 0
	tool.Wire(func(_ context.Context, q refbridge.Query) (refbridge.Page, error) {
		calls++
		if q.Limit != 20 || q.Before != 7 || q.ID != "" {
			t.Fatalf("wrong query: %+v", q)
		}
		return refbridge.Page{SessionID: "host-session"}, nil
	})
	if _, err := tool.Execute(t.Context(), map[string]any{"action": "list", "before": float64(7), "path": "/private", "session_id": "other"}); err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{
		{"action": "list", "limit": float64(21)}, {"action": "list", "limit": float64(0)}, {"action": "list", "before": float64(-1)}, {"action": "list", "before": 1.5}, {"action": "list", "before": math.NaN()}, {"action": "list", "before": math.Inf(1)}, {"action": "list", "before": 1e100}, {"action": "inspect"}, {"action": "inspect", "id": string(make([]byte, 129))}, {"action": "unknown"}, {"action": "list", "id": "ref"}, {"action": "inspect", "id": "ref", "before": float64(0)}, {"action": "inspect", "id": "ref", "limit": float64(1)},
	} {
		if _, err := tool.Execute(t.Context(), args); err == nil {
			t.Fatalf("accepted malformed query: %+v", args)
		}
	}
	if calls != 1 {
		t.Fatal("invalid query reached reader")
	}
	if _, err := New().Execute(t.Context(), map[string]any{"action": "list"}); err == nil {
		t.Fatal("unwired reader succeeded")
	}
}

func TestConversationInspectionCanceledDuringHistoryRead(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	source := refbridge.Source{
		Record: func(ctx context.Context, _, _ int) (types.Message, bool, error) {
			cancel()
			return types.Message{}, false, ctx.Err()
		},
		Conversation: func(types.Message, int) string {
			t.Fatal("projected an excerpt after cancel")
			return ""
		},
	}
	tool := New()
	tool.Wire(func(ctx context.Context, q refbridge.Query) (refbridge.Page, error) {
		return source.Read(ctx, "session", q, 1, nil)
	})
	out, err := tool.Execute(ctx, map[string]any{"action": "inspect", "id": "message.1"})
	if !errors.Is(err, context.Canceled) || out.Text != "" {
		t.Fatalf("canceled lookup returned %q, %v", out.Text, err)
	}
}

func TestEvidenceToolUsesHostSelectedKindAndMasksParentBinding(t *testing.T) {
	tool := NewEvidence()
	if tool.Name() != "evidence" {
		t.Fatal("wrong tool name")
	}
	tool.Wire(func(_ context.Context, q refbridge.Query) (refbridge.Page, error) {
		if q.Kind != refbridge.EvidenceKind || q.Limit != 20 || q.ID != "" {
			t.Fatalf("wrong query: %+v", q)
		}
		return refbridge.Page{SessionID: "bound-parent"}, nil
	})
	if _, err := tool.Execute(t.Context(), map[string]any{"action": "list", "session_id": "foreign", "kind": "context_refs"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tool.Execute(refbridge.WithReader(t.Context(), nil), map[string]any{"action": "list"}); err == nil {
		t.Fatal("unbound child fell back to parent reader")
	}
}

func TestParentEvidenceSelectorsMustBePairedAndBounded(t *testing.T) {
	tool := NewEvidence()
	calls := 0
	tool.Wire(func(_ context.Context, q refbridge.Query) (refbridge.Page, error) {
		calls++
		if q.TaskID != "child" || q.AttemptID != "attempt" {
			t.Fatal("selectors lost")
		}
		return refbridge.Page{}, nil
	})
	if _, err := tool.Execute(t.Context(), map[string]any{"action": "list", "task_id": "child", "attempt_id": "attempt", "session_id": "other"}); err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{
		{"action": "list", "task_id": "child"}, {"action": "list", "attempt_id": "a"}, {"action": "list", "task_id": true, "attempt_id": "a"}, {"action": "list", "task_id": "child", "attempt_id": strings.Repeat("x", 129)},
	} {
		if _, err := tool.Execute(t.Context(), args); err == nil {
			t.Fatal("invalid selector accepted", args)
		}
	}
	if calls != 1 {
		t.Fatal("invalid selector reached host reader")
	}
}

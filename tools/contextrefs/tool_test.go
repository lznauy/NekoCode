package contextrefs

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"nekocode/provider/types"
	"nekocode/tools/refbridge"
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

func TestHistoryPagesAndDisclosure(t *testing.T) {
	actor := types.MessageActor{RoleIdentity: types.RoleIdentity{ID: "reader", Revision: "1"}}
	long := strings.Repeat("甲", 3400) + "needle" + strings.Repeat("末", 350)
	tail := []types.Message{
		{Role: "user", Source: "user", Content: long},
		{Role: "assistant", Actor: actor, Content: "public", ReasoningContent: "needle hidden"},
		{Role: "user", Source: types.MessageSourceHint, Content: "needle hint"},
		{Role: "tool", Content: "needle tool"},
		{Role: "user", Source: "user", Content: "needle other role"},
	}
	source := refbridge.Source{Conversation: func(types.Message, int) string { return "" }, Visible: func(m types.Message) bool { return m.Content != "needle other role" }}
	tool := New()
	tool.Wire(func(ctx context.Context, q refbridge.Query) (refbridge.Page, error) {
		return source.Read(ctx, "s", q, 0, tail)
	})
	query := func(args map[string]any) refbridge.Page {
		t.Helper()
		args["action"] = "history"
		out, err := tool.Execute(t.Context(), args)
		var page refbridge.Page
		if err != nil || json.Unmarshal([]byte(out.Text), &page) != nil {
			t.Fatalf("output=%s err=%v", out.Text, err)
		}
		return page
	}
	first := query(map[string]any{"limit": 4, "query": "needle"})
	if len(first.Items) != 0 || !first.HasMore || first.Before != 2 {
		t.Fatalf("private records leaked: %+v", first)
	}
	next := query(map[string]any{"before": first.Before, "query": "needle"})
	if len(next.Items) != 1 || next.Items[0].ID != "message.1" || !strings.Contains(next.Items[0].Preview, "needle") || next.HasMore {
		t.Fatalf("older results: %+v", next)
	}
	var rebuilt strings.Builder
	for offset := 0; ; {
		p := query(map[string]any{"id": "message.1", "offset": offset})
		if len(p.Items) != 1 || p.Status != "available" {
			t.Fatal(p)
		}
		item := p.Items[0]
		rebuilt.WriteString(item.Preview)
		if item.NextOffset == 0 {
			break
		}
		if item.NextOffset <= offset {
			t.Fatal("cursor failed to advance")
		}
		offset = item.NextOffset
	}
	if rebuilt.String() != long {
		t.Fatal("UTF-8 message lost or duplicated")
	}
	for _, args := range []map[string]any{{"offset": 1}, {"id": "message.1", "offset": 1}, {"query": strings.Repeat("a", 129)}, {"id": "message.2", "query": "x"}, {"id": "message.1", "offset": -1}, {"id": "message.1", "before": 2}} {
		args["action"] = "history"
		if _, err := tool.Execute(t.Context(), args); err == nil {
			t.Fatalf("accepted %+v", args)
		}
	}
}

func TestContinuationPreservesScopeAndSearch(t *testing.T) {
	for _, tc := range []struct {
		tool *Tool
		args map[string]any
		q    refbridge.Query
	}{
		{NewEvidence(), map[string]any{"action": "list", "task_id": "worker", "attempt_id": "a", "limit": 2}, refbridge.Query{Kind: refbridge.EvidenceKind, TaskID: "worker", AttemptID: "a", Before: 8, Limit: 2}},
		{New(), map[string]any{"action": "history", "query": "你好"}, refbridge.Query{Kind: refbridge.HistoryKind, Search: "你好", Before: 8, Limit: 20}},
		{New(), map[string]any{"action": "history", "id": "message.1"}, refbridge.Query{Kind: refbridge.HistoryKind, ID: "message.1", Offset: 42, Limit: 20}},
	} {
		var got refbridge.Query
		tc.tool.Wire(func(_ context.Context, q refbridge.Query) (refbridge.Page, error) {
			got = q
			if q.ID != "" {
				return refbridge.Page{Items: []refbridge.Reference{{ID: q.ID, NextOffset: 42}}}, nil
			}
			return refbridge.Page{HasMore: true, Before: 8}, nil
		})
		out, err := tc.tool.Execute(t.Context(), tc.args)
		var page struct {
			Next map[string]any `json:"next_call"`
		}
		if err != nil || json.Unmarshal([]byte(out.Text), &page) != nil || page.Next == nil {
			t.Fatalf("%s %v", out.Text, err)
		}
		if _, err = tc.tool.Execute(t.Context(), page.Next); err != nil || got != tc.q {
			t.Fatalf("%+v %v", got, err)
		}
	}
}

func TestEvidenceReceiptLookupAndContinuation(t *testing.T) {
	const id = "12345678-1234-1234-1234-123456789abc"
	tool := NewEvidence()
	tool.Wire(func(_ context.Context, q refbridge.Query) (refbridge.Page, error) {
		if q.Kind != refbridge.EvidenceKind || q.Limit != 20 {
			t.Fatalf("%+v", q)
		}
		if q.ID == id && q.Sequence == 0 && q.Before == 0 {
			return refbridge.Page{Status: "searching", HasMore: true, Before: 8}, nil
		}
		if q.ID == id && q.Sequence != 3 && q.Before != 8 {
			t.Fatalf("lost receipt scope %+v", q)
		}
		return refbridge.Page{Status: "recorded"}, nil
	})
	for _, args := range []map[string]any{
		{"action": "list", "limit": 50},
		{"action": "inspect", "sequence": 3, "id": id},
		{"action": "inspect", "id": id},
	} {
		out, err := tool.Execute(t.Context(), args)
		if err != nil {
			t.Fatal(err)
		}
		if args["id"] != nil && args["sequence"] == nil {
			var data struct {
				Next map[string]any `json:"next_call"`
			}
			if err := json.Unmarshal([]byte(out.Text), &data); err != nil || data.Next["id"] != id || data.Next["before"] != float64(8) {
				t.Fatal(out.Text, err)
			}
			if out, err = tool.Execute(t.Context(), data.Next); err != nil {
				t.Fatal(err)
			}
		}
		if !strings.Contains(out.Text, "recorded") {
			t.Fatal(out.Text)
		}
	}
}

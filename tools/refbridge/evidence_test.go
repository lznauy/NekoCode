package refbridge

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

func evidenceRecord(actor protocol.ExecutionIdentity, n int) types.Message {
	receipts := make([]protocol.ExecutionReceipt, n)
	for i := range receipts {
		receipts[i] = protocol.ExecutionReceipt{ID: uuid.NewString(), Execution: actor, Tool: "shell", Status: "success", Artifact: protocol.ToolOutputArtifact{Path: "/private/never-return"}}
	}
	return types.Message{Role: "tool", ToolEvidence: protocol.ToolEvidence{Schema: 1, Executions: receipts, ReturnedHash: "returned", VisibleHash: "visible"}}
}

func evidenceContext(t *testing.T, actor protocol.ExecutionIdentity) context.Context {
	return protocol.WithExecutionIdentity(core.WithOutputStore(t.Context(), core.NewOutputStore(t.TempDir())), actor)
}

func TestEvidencePagingCapsReceiptsAndNeverSkipsRetryPairs(t *testing.T) {
	ctx := evidenceContext(t, protocol.ExecutionIdentity{})
	var tail []types.Message
	for range 23 {
		tail = append(tail, evidenceRecord(protocol.ExecutionIdentity{}, 2))
	}
	seen := map[string]bool{}
	before := 0
	for {
		page, err := (Source{}).Read(ctx, "parent", Query{Kind: EvidenceKind, Limit: 20, Before: before}, 0, tail)
		if err != nil || page.Scanned > 20 || len(page.Evidence) > 20 {
			t.Fatalf("page=%+v err=%v", page, err)
		}
		for _, item := range page.Evidence {
			if seen[item.ReceiptID] {
				t.Fatal("cursor repeated receipt")
			}
			seen[item.ReceiptID] = true
		}
		if !page.HasMore {
			break
		}
		if page.Before == 0 || page.Before == before {
			t.Fatal("cursor failed to advance")
		}
		before = page.Before
	}
	if len(seen) != 46 {
		t.Fatalf("lost retry receipts: %d", len(seen))
	}
}

func TestEvidenceInspectionIsScopedAndStripsAllArtifactPaths(t *testing.T) {
	actor := protocol.ExecutionIdentity{TaskID: "child", AttemptID: "current"}
	ctx := evidenceContext(t, actor)
	own := evidenceRecord(protocol.ExecutionIdentity{TaskID: "child", AttemptID: "previous"}, 2)
	tail := []types.Message{own, evidenceRecord(protocol.ExecutionIdentity{}, 1), evidenceRecord(protocol.ExecutionIdentity{TaskID: "sibling", AttemptID: "a"}, 1)}
	page, err := (Source{}).Read(ctx, "parent/subagents/child", Query{Kind: EvidenceKind, Limit: 20}, 0, tail)
	if err != nil || len(page.Evidence) != 2 {
		t.Fatalf("foreign evidence exposed: %+v %v", page, err)
	}
	id := page.Evidence[0].ID
	for _, scope := range []string{"parent/subagents/child", "other/subagents/child"} {
		inspected, err := (Source{}).Read(ctx, scope, Query{Kind: EvidenceKind, Limit: 20, ID: id}, 0, tail)
		if err != nil {
			t.Fatal(err)
		}
		if scope == "parent/subagents/child" {
			if inspected.Status != "recorded" || inspected.Evidence[0].Detail == nil {
				t.Fatal("own prior-attempt record unavailable")
			}
			data, _ := json.Marshal(inspected)
			if strings.Contains(string(data), "/private/") {
				t.Fatal("receipt returned artifact path")
			}
			if own.ToolEvidence.Executions[0].Artifact.Path == "" {
				t.Fatal("redaction modified authoritative receipt")
			}
		} else if len(inspected.Evidence) != 0 || inspected.Status == "recorded" {
			t.Fatal("cross-parent alias resolved")
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := (Source{}).Read(canceled, "parent", Query{Kind: EvidenceKind, Limit: 20}, 0, tail); !errors.Is(err, context.Canceled) {
		t.Fatal("cancel ignored")
	}
	if _, err := (Source{}).Read(t.Context(), "parent", Query{Kind: EvidenceKind, Limit: 20}, 0, tail); err == nil {
		t.Fatal("unbound actor queried evidence")
	}
}

func TestEvidenceSparsePagesWatermarkAndSourceErrors(t *testing.T) {
	ctx := evidenceContext(t, protocol.ExecutionIdentity{})
	history := []types.Message{evidenceRecord(protocol.ExecutionIdentity{}, 1)}
	for range 25 {
		history = append(history, types.Message{Role: "user", Content: "ordinary"})
	}
	for split := 0; split <= len(history); split++ {
		source := Source{Record: func(_ context.Context, sequence, through int) (types.Message, bool, error) {
			if through != split || sequence > through {
				t.Fatal("durable query escaped acknowledged watermark")
			}
			return history[sequence-1], true, nil
		}}
		first, err := source.Read(ctx, "parent", Query{Kind: EvidenceKind, Limit: 20}, split, history[split:])
		if err != nil || len(first.Evidence) != 0 || !first.HasMore {
			t.Fatalf("sparse first page=%+v %v", first, err)
		}
		second, err := source.Read(ctx, "parent", Query{Kind: EvidenceKind, Limit: 20, Before: first.Before}, split, history[split:])
		if err != nil || len(second.Evidence) != 1 || second.HasMore {
			t.Fatalf("sparse older page=%+v %v", second, err)
		}
	}
	source := Source{Record: func(context.Context, int, int) (types.Message, bool, error) {
		return types.Message{}, false, errors.New("private-path-secret")
	}}
	if _, err := source.Read(ctx, "parent", Query{Kind: EvidenceKind, Limit: 20}, 1, nil); err == nil || strings.Contains(err.Error(), "private-path-secret") {
		t.Fatal("source error not redacted", err)
	}
}

func TestEvidenceSoftByteBudgetKeepsDeferredSourceReachable(t *testing.T) {
	ctx := evidenceContext(t, protocol.ExecutionIdentity{})
	older := evidenceRecord(protocol.ExecutionIdentity{}, 1)
	older.Content = strings.Repeat("x", 70*1024)
	newer := evidenceRecord(protocol.ExecutionIdentity{}, 1)
	tail := []types.Message{older, newer}
	first, err := (Source{}).Read(ctx, "parent", Query{Kind: EvidenceKind, Limit: 20}, 0, tail)
	if err != nil || len(first.Evidence) != 1 || first.Scanned != 2 || first.Before != 2 || !first.HasMore {
		t.Fatalf("wrong byte boundary: %+v %v", first, err)
	}
	next, err := (Source{}).Read(ctx, "parent", Query{Kind: EvidenceKind, Limit: 20, Before: first.Before}, 0, tail)
	if err != nil || len(next.Evidence) != 1 || next.Evidence[0].ReceiptID != older.ToolEvidence.Executions[0].ID || next.HasMore {
		t.Fatalf("lost oversized first record: %+v %v", next, err)
	}
	// New records cannot move an already returned exclusive cursor.
	tail = append(tail, evidenceRecord(protocol.ExecutionIdentity{}, 1))
	stable, err := (Source{}).Read(ctx, "parent", Query{Kind: EvidenceKind, Limit: 20, Before: first.Before}, 0, tail)
	if err != nil || stable.Evidence[0].ID != next.Evidence[0].ID {
		t.Fatal("append shifted existing cursor")
	}
}

func TestBoundEvidenceInspectionReadsOnlyRequestedSequence(t *testing.T) {
	ctx := evidenceContext(t, protocol.ExecutionIdentity{})
	owner := protocol.ExecutionIdentity{TaskID: "task", AttemptID: "second"}
	earlier := evidenceRecord(protocol.ExecutionIdentity{TaskID: "task", AttemptID: "first"}, 1)
	const scope = "parent/subagents/task"
	q := Query{Kind: EvidenceKind, TaskID: owner.TaskID, AttemptID: owner.AttemptID, Limit: MaxPageRecords, ID: evidenceItem(scope, 2, earlier.ToolEvidence, earlier.ToolEvidence.Executions[0]).ID}
	reads := 0
	s := Source{Record: func(_ context.Context, seq, base int) (types.Message, bool, error) {
		reads++
		if seq != 2 || base != 3 {
			t.Fatalf("unexpected sequence %d/%d", seq, base)
		}
		return earlier, true, nil
	}}
	for _, tc := range []struct {
		visible bool
		status  string
	}{{true, "wrong_scope"}, {false, "missing"}} {
		s.Visible = func(types.Message) bool { return tc.visible }
		reads = 0
		page, err := s.ReadAttemptEvidence(ctx, scope, q, 1, 3, owner)
		if err != nil || reads != 1 || page.Scanned != 1 || page.Status != tc.status || len(page.Evidence) != 0 {
			t.Fatalf("visible=%t reads=%d page=%+v err=%v", tc.visible, reads, page, err)
		}
	}
	q.AttemptID = "first"
	reads = 0
	if _, err := s.ReadAttemptEvidence(ctx, scope, q, 1, 3, owner); err == nil || reads != 0 {
		t.Fatal("unbound attempt reached the source")
	}
}

func TestReferenceReadChecksScopeBeforeProjection(t *testing.T) {
	hidden := types.Message{Role: "user", Source: "user", Content: "private to another role"}
	for _, base := range []int{0, 1} {
		source := Source{
			Visible:      func(types.Message) bool { return false },
			Record:       func(context.Context, int, int) (types.Message, bool, error) { return hidden, true, nil },
			Conversation: func(m types.Message, _ int) string { return m.Content },
		}
		for _, kind := range []string{"", HistoryKind} {
			p, err := source.Read(t.Context(), "owner", Query{Kind: kind, Limit: 1, ID: "message.1"}, base, []types.Message{hidden}[base:])
			if err != nil || p.Status != "missing" || p.Excerpt != "" || len(p.Items) != 0 {
				t.Errorf("base=%d kind=%q disclosed hidden message: %+v %v", base, kind, p, err)
			}
		}
	}
}

func TestInspectKnownSkillResolvesCurrentDefinitionOnce(t *testing.T) {
	msg := types.Message{Role: "tool", SkillDelivery: types.SkillDelivery{
		Schema: 1, State: types.SkillReady, Name: "review", Source: "tool", OriginSequence: 1, ContentHash: types.SkillContentHash("current"),
	}}
	ref, ok := SkillReference("owner", 1, msg)
	if !ok {
		t.Fatal("skill fixture was not admitted")
	}
	calls := 0
	source := Source{
		Visible: func(types.Message) bool { return false },
		Skill: func(name string) (string, bool) {
			calls++
			return "current", calls == 1 && name == "review"
		},
	}
	ctx := evidenceContext(t, protocol.ExecutionIdentity{})
	p, err := source.Read(ctx, "owner", Query{Limit: 1, ID: ref.ID}, 0, []types.Message{msg})
	if err != nil || calls != 1 || p.Status != "available" || p.Path != "" || p.Excerpt != "" {
		t.Fatalf("calls=%d result=%+v err=%v", calls, p, err)
	}
}

func TestNoStorageReadForEmptyCursorOrForeignReferenceKind(t *testing.T) {
	s := Source{Record: func(context.Context, int, int) (types.Message, bool, error) {
		t.Error("read a record for the wrong tool")
		return types.Message{}, false, nil
	}}
	page, err := s.Read(t.Context(), "owner", Query{Limit: 1, Before: 1}, 10, nil)
	if err != nil || page.HasMore || page.Scanned != 0 {
		t.Errorf("exhausted cursor: %+v, %v", page, err)
	}
	if _, err := s.Read(t.Context(), "owner", Query{Limit: 1, ID: "evidence.1." + strings.Repeat("0", 64)}, 10, nil); err == nil {
		t.Error("accepted an evidence ID as an artifact")
	}
}

func TestHistoricalReceiptUUIDBoundedByRoleTaskAndSequence(t *testing.T) {
	ctx := evidenceContext(t, protocol.ExecutionIdentity{})
	msg := evidenceRecord(protocol.ExecutionIdentity{}, 1)
	msg.Content = "approval context changed; command was not executed"
	r := &msg.ToolEvidence.Executions[0]
	r.Tool, r.Status, r.ErrorHash = "shell", "error", core.EvidenceHash([]byte(msg.Content))
	tail := append([]types.Message{msg}, make([]types.Message, 23)...)
	q := Query{Kind: EvidenceKind, ID: r.ID, Limit: 20}
	source := Source{}
	page, err := source.Read(ctx, "local", q, 0, tail)
	if err != nil || page.Scanned != 20 || page.Status != "searching" || !page.HasMore {
		t.Fatal(page, err)
	}
	q.Before = page.Before
	page, err = source.Read(ctx, "local", q, 0, tail)
	if err != nil || page.Status != "recorded" || page.HasMore || len(page.Evidence) != 1 || page.Evidence[0].Failure != "approval context changed" {
		t.Fatal(page, err)
	}
	q.Before, q.Sequence = 0, 1
	page, err = source.Read(ctx, "local", q, 0, tail)
	if err != nil || page.Status != "recorded" || page.Scanned != 1 {
		t.Fatal(page, err)
	}
	q.Sequence = 2
	page, err = source.Read(ctx, "local", q, 0, tail)
	if err != nil || page.Status != "missing" || page.Scanned != 1 {
		t.Fatal(page, err)
	}
	q.Sequence = 1
	source.Visible = func(types.Message) bool { return false }
	page, err = source.Read(ctx, "local", q, 0, tail)
	if err != nil || len(page.Evidence) != 0 {
		t.Fatal("hidden receipt", page, err)
	}
	source.EvidenceSummary = func(types.Message) bool { return true }
	r.Execution.TaskID = "sibling"
	page, err = source.Read(ctx, "local", q, 0, tail)
	if err != nil || len(page.Evidence) != 0 {
		t.Fatal("sibling receipt", page, err)
	}
	r.Execution.TaskID = ""
	r.ErrorHash = "mismatch"
	page, err = source.Read(ctx, "local", q, 0, tail)
	if err != nil || len(page.Evidence) != 1 || page.Evidence[0].Failure != "" || page.Evidence[0].Detail != nil {
		t.Fatal(page, err)
	}
}

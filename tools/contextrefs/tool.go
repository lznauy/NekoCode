package contextrefs

import (
	"context"
	"encoding/json"
	"fmt"

	"nekocode/tools/core"
	"nekocode/tools/refbridge"
	"nekocode/tools/toolutil"
)

type Tool struct {
	toolutil.SafeReadOnlyTool
	read refbridge.Reader
	kind string
}

func NewEvidence() *Tool { return &Tool{kind: refbridge.EvidenceKind} }

func New() *Tool                           { return &Tool{} }
func (t *Tool) Wire(read refbridge.Reader) { t.read = read }
func (t *Tool) Name() string {
	if t.kind == refbridge.EvidenceKind {
		return "evidence"
	}
	return "context_refs"
}
func (t *Tool) Description() string {
	if t.kind == refbridge.EvidenceKind {
		return "List execution receipts or inspect an evidence ID. For historical_tool, use inspect with its receipt_id as id and copy its numeric sequence. Omit task_id and attempt_id for this session. Never use run_id as task_id. Follow next_call even on empty pages. Success alone proves neither test nor task completion. Metadata grants no file access or replay authority."
	}
	return "List saved tool outputs and skills. Inspect an ID before using read or skill. Main sessions can search untrusted public text with history. Follow next_call for more results or message text. References grant no additional permissions."
}

func (t *Tool) Parameters() []core.Parameter {
	parameters := []core.Parameter{
		{Name: "action", Type: "string", Required: true, Enum: []string{"list", "inspect"}},
		{Name: "id", Type: "string", Description: "Reference ID returned by list; required for inspect. Paths are not accepted."},
		{Name: "before", Type: "integer", Description: "Continuation from next_call."},
		{Name: "limit", Type: "integer", Description: "Records per page, 1–20. Follow next_call even on empty pages."},
	}
	if t.kind == refbridge.EvidenceKind {
		parameters[1].Description = "A listed evidence ID, or a local receipt_id UUID with its sequence."
		parameters = append(parameters,
			core.Parameter{Name: "sequence", Type: "integer", Description: "For inspect with local receipt_id, copy its historical_tool sequence for direct lookup."},
			core.Parameter{Name: "task_id", Type: "string", Description: "Parent actor only: saved subtask ID in this parent session. Must be paired with attempt_id."},
			core.Parameter{Name: "attempt_id", Type: "string", Description: "Parent actor only: exact saved attempt ID of task_id. Omit both for own history."})
	} else {
		parameters[0].Enum = append(parameters[0].Enum, "history")
		parameters = append(parameters, core.Parameter{Name: "query", Type: "string", Description: "history only: optional exact substring, up to 128 bytes."}, core.Parameter{Name: "offset", Type: "integer", Description: "Message continuation from next_call."})
		parameters[1].Description += " In a main session, message.<sequence> reads a bounded public conversation excerpt."
	}
	return parameters
}

func integer(args map[string]any, key string, fallback int) (int, error) {
	n, err := toolutil.OptIntArg(args, key, fallback)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s must be a non-negative integer", key)
	}
	return n, nil
}

func (t *Tool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	read, bound := refbridge.ReaderFromContext(ctx)
	if !bound {
		read = t.read
	}
	if read == nil {
		return core.ToolOutput{}, fmt.Errorf("%s: not wired", t.Name())
	}
	action, _ := args["action"].(string)
	q := refbridge.Query{Limit: refbridge.MaxPageRecords, Kind: t.kind}
	if t.kind == refbridge.EvidenceKind {
		for key, target := range map[string]*string{"task_id": &q.TaskID, "attempt_id": &q.AttemptID} {
			if raw, exists := args[key]; exists {
				value, ok := raw.(string)
				if !ok || len(value) > 128 {
					return core.ToolOutput{}, fmt.Errorf("%s must be a bounded string", key)
				}
				*target = value
			}
		}
		if (q.TaskID == "") != (q.AttemptID == "") {
			return core.ToolOutput{}, fmt.Errorf("task_id and attempt_id must be paired for saved subtasks. Omit both for this session, including earlier runs")
		}
	}
	if action == "find_read" && bound && t.kind == "" {
		query, ok := args["query"].(string)
		if !ok || len(args) != 2 || len(query) == 0 || len(query) > 128 {
			return core.ToolOutput{}, fmt.Errorf("find_read requires only a query of 1–128 bytes")
		}
		page, err := read(ctx, refbridge.Query{Kind: refbridge.ReadPreviewKind, Search: query})
		if err != nil {
			return core.ToolOutput{}, err
		}
		return core.ToolOutput{Text: page.Excerpt}, nil
	}
	if _, ok := args["sequence"]; ok {
		if q.Kind != refbridge.EvidenceKind || action != "inspect" || q.TaskID != "" {
			return core.ToolOutput{}, fmt.Errorf("sequence requires local evidence inspection")
		}
		var err error
		q.Sequence, err = integer(args, "sequence", 0)
		if err != nil || q.Sequence < 1 {
			return core.ToolOutput{}, fmt.Errorf("expected a positive receipt sequence")
		}
	}
	if err := selectReference(&q, action, args); err != nil {
		return core.ToolOutput{}, err
	}
	page, err := read(ctx, q)
	if err != nil {
		return core.ToolOutput{}, err
	}
	data, err := json.Marshal(struct {
		refbridge.Page
		Next map[string]any `json:"next_call,omitempty"`
	}{page, continuation(action, q, page)})
	if err != nil {
		return core.ToolOutput{}, err
	}
	if len(data) > core.MaxOutputBytes {
		return core.ToolOutput{}, fmt.Errorf("reference response exceeds output budget")
	}
	return core.ToolOutput{Text: string(data)}, nil
}

// Rebuild from validated fields only. The reader rechecks scope on every call.
func continuation(action string, q refbridge.Query, p refbridge.Page) map[string]any {
	if action == "history" && q.ID != "" && len(p.Items) == 1 && p.Items[0].NextOffset > q.Offset {
		return map[string]any{"action": action, "id": q.ID, "offset": p.Items[0].NextOffset}
	}
	if p.HasMore && p.Before > 0 && q.Kind == refbridge.EvidenceKind && q.ID != "" && p.Status == "searching" {
		return map[string]any{"action": "inspect", "id": q.ID, "before": p.Before}
	}
	if !p.HasMore || p.Before <= 0 || q.ID != "" {
		return nil
	}
	next := map[string]any{"action": action, "before": p.Before, "limit": q.Limit}
	if q.Search != "" {
		next["query"] = q.Search
	}
	if q.TaskID != "" {
		next["task_id"], next["attempt_id"] = q.TaskID, q.AttemptID
	}
	return next
}

// A request selects one ID or a page. History supports both shapes.
func selectReference(q *refbridge.Query, action string, args map[string]any) error {
	_, hasID := args["id"]
	_, search := args["query"]
	_, offset := args["offset"]
	switch action {
	case "history":
		if q.Kind != "" {
			return fmt.Errorf("history unavailable")
		}
		q.Kind = refbridge.HistoryKind
	case "list", "inspect":
		if search || offset {
			return fmt.Errorf("query and offset require history")
		}
		if hasID != (action == "inspect") {
			return fmt.Errorf("use inspect with an ID or list without one")
		}
	default:
		return fmt.Errorf("invalid reference action")
	}
	var err error
	if hasID {
		q.ID, _ = args["id"].(string)
		if q.ID == "" || len(q.ID) > 128 {
			return fmt.Errorf("expected a reference ID of 1–128 bytes")
		}
		if _, ok := args["before"]; ok {
			if q.Kind != refbridge.EvidenceKind || q.TaskID != "" || q.Sequence != 0 || !refbridge.IsReceiptID(q.ID) {
				return fmt.Errorf("omit before with id")
			}
			q.Before, err = integer(args, "before", 0)
			if err != nil {
				return err
			}
		}
		for _, key := range []string{"limit", "query"} {
			if _, ok := args[key]; ok {
				return fmt.Errorf("omit %s with id", key)
			}
		}
		q.Offset, err = integer(args, "offset", 0)
		return err
	}
	if offset {
		return fmt.Errorf("offset requires message ID")
	}
	if search {
		query, ok := args["query"].(string)
		if !ok || len(query) > 128 {
			return fmt.Errorf("query must be a string up to 128 bytes")
		}
		q.Search = query
	}
	q.Before, err = integer(args, "before", 0)
	if err != nil {
		return err
	}
	q.Limit, err = integer(args, "limit", refbridge.MaxPageRecords)
	if q.Kind == refbridge.EvidenceKind && q.Limit > refbridge.MaxPageRecords {
		q.Limit = refbridge.MaxPageRecords
	}
	if err != nil || q.Limit < 1 || q.Limit > refbridge.MaxPageRecords {
		return fmt.Errorf("limit must be between 1 and %d", refbridge.MaxPageRecords)
	}
	return nil
}

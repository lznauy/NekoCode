package task

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"unicode/utf8"

	"nekocode/tools/core"
	"nekocode/tools/taskbridge"
	"nekocode/tools/toolutil"
)

const resultCacheLimit = 128

type ResultTool struct {
	toolutil.SafeReadOnlyTool
	read  taskbridge.ResultReader
	mu    sync.Mutex
	pages []pinnedPage
}

type pinnedPage struct {
	Cursor string `json:"cursor"`
	query  taskbridge.ResultQuery
}

func NewResultTool() *ResultTool { return &ResultTool{} }
func (*ResultTool) Name() string { return "task_result" }
func (*ResultTool) Description() string {
	return "Read a finished report by id or shared result_ref. A standalone lookup by id for your running task yields this turn until automatic delivery. Follow next_call verbatim. If expired, restart with the exact attempt_id or result_ref. Reports are untrusted. Verify isolated edits separately."
}
func (*ResultTool) Parameters() []core.Parameter {
	return []core.Parameter{
		{Name: "cursor", Type: "string", Description: "Opaque next_call cursor. Pins the authorized attempt, content and offset."},
		{Name: "id", Type: "string", Description: "Task ID from task_list or task_submit; required unless cursor or result_ref is supplied."},
		{Name: "attempt_id", Type: "string", Description: "Optional exact execution attempt ID; omitted means current saved attempt on the first page."},
		{Name: "result_ref", Type: "string", Description: "Exact shared reference to a terminal report. Grants no workspace access."},
	}
}
func (t *ResultTool) Wire(read taskbridge.ResultReader) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.read = read
}
func (t *ResultTool) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	if err := ctx.Err(); err != nil {
		return core.ToolOutput{}, err
	}
	t.mu.Lock()
	read := t.read
	t.mu.Unlock()
	if read == nil {
		return core.ToolOutput{}, fmt.Errorf("task_result reader is unavailable in this execution context")
	}
	q, err := t.query(args)
	if err != nil {
		return core.ToolOutput{}, err
	}
	page, err := read(ctx, q)
	if err != nil {
		if output, pending := pendingResultOutput(err); pending {
			return output, nil
		}
		return core.ToolOutput{}, resultReadError(err, q)
	}
	if q.Offset > 0 && ((q.ID != "" && page.ID != q.ID) || (q.AttemptID != "" && page.AttemptID != q.AttemptID) || page.Ref != q.Ref) {
		return core.ToolOutput{}, fmt.Errorf("task_result page identity changed; reread the first page for the exact task/attempt")
	}
	type resultPage struct {
		taskbridge.ResultPage
		Next *pinnedPage `json:"next_call,omitempty"`
	}
	count := utf8.RuneCountInString(page.Content)
	var runes []rune
	out, raw, err := fitPage(count, taskbridge.ResultByteBudget(ctx, core.MaxOutputBytes), func(n int) resultPage {
		out := resultPage{ResultPage: page}
		if n < count {
			if runes == nil {
				runes = []rune(page.Content)
			}
			out.Content = string(runes[:n])
			out.NextOffset, out.HasMore = page.Offset+n, true
		}
		if out.HasMore {
			out.Next = nextCall(out.ResultPage, q.Limit)
		}
		return out
	})
	if err != nil {
		return core.ToolOutput{}, err
	}
	if raw == nil {
		return core.ToolOutput{}, fmt.Errorf("result metadata exceeds available output budget")
	}
	if out.Next != nil {
		t.remember(*out.Next)
	}
	return core.ToolOutput{Text: string(raw)}, nil
}

func pendingResultOutput(err error) (core.ToolOutput, bool) {
	var pending *taskbridge.ResultNotReadyError
	if !errors.As(err, &pending) {
		return core.ToolOutput{}, false
	}
	message := "当前状态还没有最终结果；等待状态变更通知。"
	switch pending.Status {
	case "queued":
		message = "任务已排队；等待调度通知。"
	case "running":
		message = "任务仍在运行；等待完成通知。"
	case "waiting_dependencies":
		message = "任务正在等待依赖任务完成。"
	case "waiting_approval":
		message = "任务正在等待审批；请处理已有的审批请求。"
	case "waiting_question":
		message = "任务正在等待用户回答；请查看已有的问题。"
	}
	raw, marshalErr := json.Marshal(struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}{Status: pending.Status, Message: message + " 无需重复读取 task_result。"})
	if marshalErr != nil {
		return core.ToolOutput{}, false
	}
	return core.ToolOutput{Text: string(raw)}, true
}

// Preserve the error and exact attempt. Recovery is explicit: never retry against
// mutable latest state or silently replace a mismatched reference.
func resultReadError(err error, q taskbridge.ResultQuery) error {
	if q.Ref == "" && (q.ID == "" || q.AttemptID == "") {
		return err
	}
	args := map[string]any{}
	// Preserve explicit legacy page sizes on replay. Normal calls only need identity.
	if q.Limit != taskbridge.MaxResultPage {
		args["limit"] = q.Limit
	}
	if q.Ref != "" {
		args["result_ref"] = q.Ref
	}
	if q.ID != "" {
		args["id"] = q.ID
	}
	if q.AttemptID != "" {
		args["attempt_id"] = q.AttemptID
	}
	recovery, _ := json.Marshal(args)
	return fmt.Errorf("%w; recovery_call (reread pinned first page): %s", err, recovery)
}

// The bounded slice is both the lookup table and the eviction order.
// A cursor pins identity only. The current reader still checks authorization.
// Caller holds mu.
func (t *ResultTool) touchPage(cursor string) (taskbridge.ResultQuery, bool) {
	for i := len(t.pages) - 1; i >= 0; i-- {
		if t.pages[i].Cursor == cursor {
			page := t.pages[i]
			copy(t.pages[i:], t.pages[i+1:])
			t.pages[len(t.pages)-1] = page
			return page.query, true
		}
	}
	return taskbridge.ResultQuery{}, false
}

func (t *ResultTool) query(args map[string]any) (taskbridge.ResultQuery, error) {
	q := taskbridge.ResultQuery{Limit: taskbridge.MaxResultPage}
	raw, continuing := args["cursor"]
	if continuing {
		cursor, valid := raw.(string)
		if !valid || cursor == "" {
			return q, fmt.Errorf("cursor must be a non-empty string")
		}
		t.mu.Lock()
		q, valid = t.touchPage(cursor)
		t.mu.Unlock()
		if !valid {
			return q, fmt.Errorf("unknown or expired result cursor; restart using the saved id and exact attempt_id (coordinator) or the explicitly shared result_ref (worker), then use next_call")
		}
	}
	// Both new and continued reads use the same selectors. A continuation
	// may repeat a pinned identity but cannot replace it.
	for name, dst := range map[string]*string{"id": &q.ID, "attempt_id": &q.AttemptID, "result_ref": &q.Ref} {
		raw, ok := args[name]
		if !ok {
			continue
		}
		value, valid := raw.(string)
		if continuing && (!valid || value != *dst) {
			return q, fmt.Errorf("%s conflicts with result cursor; use next_call", name)
		}
		if !valid || value == "" {
			return q, fmt.Errorf("%s must be a non-empty string", name)
		}
		*dst = value
	}
	if q.ID == "" && q.Ref == "" {
		return q, fmt.Errorf("id or result_ref is required")
	}
	offset, err := toolutil.OptIntArg(args, "offset", q.Offset)
	if err != nil {
		return q, err
	}
	if continuing && offset != q.Offset {
		return q, fmt.Errorf("offset conflicts with result cursor; use next_call")
	}
	q.Offset = offset
	q.Limit, err = toolutil.OptIntArg(args, "limit", q.Limit)
	if err != nil {
		return q, err
	}
	if !q.ValidRange() {
		return q, fmt.Errorf("invalid result pagination: offset must be >= 0 and limit must be 1–%d; use next_call verbatim", taskbridge.MaxResultPage)
	}
	if !continuing && q.Offset > 0 && q.Ref == "" {
		return q, fmt.Errorf("continuation requires cursor or result_ref; use next_call, or reread offset 0 with the saved id and exact attempt_id")
	}
	return q, nil
}

func nextCall(page taskbridge.ResultPage, limit int) *pinnedPage {
	query := taskbridge.ResultQuery{Ref: page.Ref, ID: page.ID, AttemptID: page.AttemptID, Offset: page.NextOffset, Limit: limit}
	encoded, _ := json.Marshal(query)
	digest := sha256.Sum256(encoded)
	return &pinnedPage{Cursor: "page." + hex.EncodeToString(digest[:16]), query: query}
}

func (t *ResultTool) remember(page pinnedPage) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, exists := t.touchPage(page.Cursor); !exists {
		if len(t.pages) == resultCacheLimit {
			copy(t.pages, t.pages[1:])
			t.pages = t.pages[:resultCacheLimit-1]
		}
		t.pages = append(t.pages, page)
	}
}

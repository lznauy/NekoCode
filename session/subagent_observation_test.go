package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/types"
)

func seedObservedSubagent(t *testing.T, messages []types.Message) *SubagentSession {
	t.Helper()
	child, err := OpenSubagent("parent", "child", "/workspace", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { testutil.Cleanup(t, child.Close) })
	if err := child.Begin("explore", "inspect", nil); err != nil {
		t.Fatal(err)
	}
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{Messages: messages, Transcript: messages}, "running", ""); err != nil {
		t.Fatal(err)
	}
	return child
}

func TestSubagentUsageIncludesAttemptsOutsideDisplayPage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child := seedObservedSubagent(t, nil)
	path := filepath.Join(child.root, "child", "session.json")
	header, err := readSubagentHeader(path, "parent", "child")
	testutil.Check(t, err)
	const count = 1001
	meta := header.Subagent
	meta.Attempts = make([]SubagentAttempt, count)
	for i := range meta.Attempts {
		meta.Attempts[i] = SubagentAttempt{ID: fmt.Sprint(i + 1), Seq: i + 1, Status: "completed",
			SubagentAttemptUsage: SubagentAttemptUsage{TotalTokens: 10, CacheHitTokens: 4, CacheMissTokens: 2, ToolUseCount: 1, DurationMs: 5}}
	}
	meta.RunCount, meta.CurrentAttemptID = count, meta.Attempts[count-1].ID
	data, err := json.Marshal(header)
	testutil.Check(t, err)
	testutil.Check(t, os.WriteFile(path, data, 0600))

	got, err := SubagentUsage("parent", "child")
	testutil.Check(t, err)
	want := protocol.BackgroundUsage{TotalTokens: 10 * count, CacheHitTokens: 4 * count, CacheMissTokens: 2 * count, ToolUseCount: count, DurationMs: 5 * count}
	if got != want {
		t.Fatalf("usage = %+v, want %+v", got, want)
	}
	for _, tc := range []struct{ before, first, last int }{{0, 2, count}, {count + 10, 2, count}, {2, 1, 1}, {1, 0, 0}} {
		page, err := SubagentAttempts("parent", "child", tc.before, 1000)
		testutil.Check(t, err)
		if page.Total != count || page.Before != tc.first || page.End != tc.last || page.HasMore != (tc.first > 1) {
			t.Fatalf("before %d: got %d..%d total=%d more=%v", tc.before, page.Before, page.End, page.Total, page.HasMore)
		}
		wantLen := tc.last - tc.first + 1
		if tc.last == 0 {
			wantLen = 0
		}
		if len(page.Attempts) != wantLen {
			t.Fatalf("before %d: got %d attempts, want %d", tc.before, len(page.Attempts), wantLen)
		}
		for i, attempt := range page.Attempts {
			if attempt.Seq != tc.first+i {
				t.Fatalf("before %d: unexpected sequence %d at index %d", tc.before, attempt.Seq, i)
			}
		}
	}
}

func TestSubagentAttemptsRejectsDamagedPageIdentities(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child := seedObservedSubagent(t, nil)
	path := filepath.Join(child.root, "child", "session.json")
	header, err := readSubagentHeader(path, "parent", "child")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name          string
		id, current   string
		firstSeq, seq int
	}{
		{"zero cursor", "next", "next", 1, 0},
		{"duplicate cursor", "next", "next", 1, 1},
		{"backwards cursor", "next", "next", 2, 1},
		{"skipped cursor", "next", "next", 1, 3},
		{"empty identity", "", "first", 1, 2},
		{"duplicate identity", "first", "first", 1, 2},
		{"current points to previous attempt", "next", "first", 1, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			header.Subagent.Attempts = []SubagentAttempt{{ID: "first", Seq: tc.firstSeq}, {ID: tc.id, Seq: tc.seq}}
			header.Subagent.RunCount = 2
			header.Subagent.CurrentAttemptID = tc.current
			data, err := json.Marshal(header)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := SubagentUsage("parent", "child"); err == nil {
				t.Fatal("counted usage from damaged attempts")
			}
			if page, err := SubagentAttempts("parent", "child", 0, 1); err == nil {
				t.Fatalf("accepted damaged attempt page %+v", page)
			}
		})
	}
}

func TestMissingSubagentLockInterruptsLatestAttempt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child := seedObservedSubagent(t, []types.Message{{Role: "user", Content: "inspect"}})
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(child.root, "child", ".active.lock")); err != nil {
		t.Fatal(err)
	}
	info, err := ReadSubagentMetadata("parent", "child")
	if err != nil {
		t.Fatal(err)
	}
	if info.Status != "interrupted" || info.LatestAttempt == nil || info.LatestAttempt.Status != "interrupted" {
		t.Fatalf("task and latest attempt must both be interrupted: %+v", info)
	}
}

func TestSubagentHistoryReadsDuringCheckpoint(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	messages := []types.Message{{Role: "user", Content: "inspect"}}
	child := seedObservedSubagent(t, messages)
	done := make(chan error, 1)
	go func() {
		for i := range 20 {
			messages = append(messages, types.Message{Role: "assistant", Content: fmt.Sprintf("progress-%d", i)})
			if err := child.Checkpoint(ctxmgr.ManagerSnapshot{Messages: messages, Transcript: messages}, "running", ""); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	var observationErr error
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			if observationErr != nil {
				t.Fatal(observationErr)
			}
			return
		default:
			page, err := SubagentHistory("parent", "child", 0, 5)
			if err != nil {
				observationErr = err
				continue
			}
			if page.End != page.Total || len(page.Messages) > 5 {
				observationErr = fmt.Errorf("invalid live page: %+v", page)
			}
		}
	}
}

func TestSubagentObserverIgnoresUncommittedTornTail(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child := seedObservedSubagent(t, []types.Message{{Role: "user", Content: "inspect"}, {Role: "assistant", Content: "progress"}})
	path := filepath.Join(child.root, "child", transcriptFileName)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"seq":3,"message":`); err != nil {
		t.Fatal(err)
	}
	testutil.Cleanup(t, f.Close)
	before, _ := os.ReadFile(path)
	page, err := SubagentHistory("parent", "child", 0, 10)
	if err != nil || page.Total != 2 || len(page.Messages) != 2 {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("observer modified active transcript")
	}
	infos, err := ListSubagents("parent")
	if err != nil || len(infos) != 1 || infos[0].Status != "running" {
		t.Fatalf("infos=%+v err=%v", infos, err)
	}
	testutil.Cleanup(t, child.Close)
	infos, err = ListSubagents("parent")
	if err != nil || infos[0].Status != "interrupted" {
		t.Fatalf("stale running task not detected: %+v %v", infos, err)
	}
}

func TestSubagentHistoryPaginationPreservesToolOwnerAndCursor(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	messages := []types.Message{
		{Role: "user", Content: "inspect"},
		{Role: "assistant", Content: "reading", ReasoningContent: "thinking", ToolCalls: []types.ToolCall{{ID: "read", Function: types.FunctionCall{Name: "read", Arguments: `{"path":"a.go"}`}}}},
		{Role: "user", Source: types.MessageSourceRuntimeEvent, Content: "notice"},
		{Role: "tool", ToolCallID: "read", Content: "source"},
		{Role: "assistant", Content: "done"},
	}
	child := seedObservedSubagent(t, messages)
	store := newHistoryStore(filepath.Join(child.root, "child"))
	if _, err := store.Count(len(messages), false); err != nil {
		t.Fatal(err)
	}
	for _, indexState := range []string{"valid", "damaged owner", "missing"} {
		if indexState == "damaged owner" {
			data, err := os.ReadFile(filepath.Join(store.dir, "transcript.idx"))
			if err != nil {
				t.Fatal(err)
			}
			// Keep the result entry intact and invalidate just its owner's checksum.
			data[historyHeaderSize+2*historyEntrySize-1] ^= 1
			if err := os.WriteFile(filepath.Join(store.dir, "transcript.idx"), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if indexState == "missing" {
			if err := os.Remove(filepath.Join(store.dir, "transcript.idx")); err != nil {
				t.Fatal(err)
			}
		}
		last, err := SubagentHistory("parent", "child", 0, 1)
		if err != nil || last.Before != 5 || len(last.Messages) != 1 {
			t.Fatalf("index=%s last=%+v err=%v", indexState, last, err)
		}
		previous, err := SubagentHistory("parent", "child", last.Before, 1)
		if err != nil || previous.Before != 4 || len(previous.Messages) != 2 || len(previous.Messages[0].ToolCalls) != 1 || previous.Messages[0].ToolCalls[0].ID != "read" || previous.Messages[1].ToolCallID != "read" || previous.Messages[0].ReasoningContent != "" {
			t.Fatalf("index=%s previous=%+v err=%v", indexState, previous, err)
		}
		first, err := SubagentHistory("parent", "child", previous.Before, 3)
		if err != nil || first.Before != 1 || first.HasMore || len(first.Messages) != 3 || first.Messages[1].ReasoningContent != "thinking" {
			t.Fatalf("index=%s first=%+v err=%v", indexState, first, err)
		}
	}
}

func TestSubagentProjectionCacheCanBeDiscardedOrStale(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child := seedObservedSubagent(t, []types.Message{{Role: "user", Content: "inspect"}})
	projection := filepath.Join(child.root, "child", "observation.json")
	if err := os.WriteFile(projection, []byte(`{"source_size":0}`), 0600); err != nil {
		t.Fatal(err)
	}
	infos, err := ListSubagents("parent")
	if err != nil || len(infos) != 1 || infos[0].Profile != "explore" {
		t.Fatalf("stale cache: %+v %v", infos, err)
	}
	if err := os.Remove(projection); err != nil {
		t.Fatal(err)
	}
	infos, err = ListSubagents("parent")
	if err != nil || len(infos) != 1 || infos[0].TranscriptSeq != 1 {
		t.Fatalf("missing cache: %+v %v", infos, err)
	}
	bad := filepath.Join(child.root, "broken")
	testutil.Check(t, os.MkdirAll(bad, 0700))
	testutil.Check(t, os.WriteFile(filepath.Join(bad, "session.json"), []byte(`invalid`), 0600))
	infos, err = ListSubagents("parent")
	if err != nil || len(infos) != 2 {
		t.Fatalf("one bad task hid all tasks: %+v %v", infos, err)
	}
}

// The list cache can be damaged independently of the committed journal.
func TestTaskReadersUseCommittedMetadata(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child := seedObservedSubagent(t, []types.Message{{Role: "user", Content: "inspect"}, {Role: "tool", Content: "saved output"}})
	path := filepath.Join(child.root, "child", "observation.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var projection subagentProjection
	if err := json.Unmarshal(data, &projection); err != nil {
		t.Fatal(err)
	}
	projection.Info.TranscriptSeq = 0
	projection.Info.Status = "interrupted"
	data, err = json.Marshal(projection)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	attempts, err := SubagentAttempts("parent", "child", 0, 5)
	if err != nil || len(attempts.Attempts) != 1 || attempts.Attempts[0].Status != "running" {
		t.Errorf("attempts %+v, %v", attempts, err)
	}
	page, err := SubagentHistory("parent", "child", 0, 5)
	if err != nil || page.Total != 2 || len(page.Messages) != 2 {
		t.Errorf("history %+v, %v", page, err)
	}
	hits, err := SearchSubagentOutputs(t.Context(), "parent", "child", "saved", 0, 5)
	if err != nil || len(hits.Hits) != 1 {
		t.Errorf("search %+v, %v", hits, err)
	}
	var out strings.Builder
	if err := ExportSubagentOutputs(t.Context(), "parent", "child", &out); err != nil || !strings.Contains(out.String(), "saved output") {
		t.Errorf("export %q, %v", out.String(), err)
	}
}

func TestSubagentHistoryByteBudgetAndIndexFallback(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var messages []types.Message
	for range 30 {
		messages = append(messages, types.Message{Role: "assistant", Content: strings.Repeat("x", 64<<10)})
	}
	child := seedObservedSubagent(t, messages)
	// The index is optional; an unreadable index must not change the result.
	testutil.Check(t, os.WriteFile(filepath.Join(child.root, "child", "transcript.idx"), []byte("broken"), 0600))
	page, err := SubagentHistory("parent", "child", 0, 100)
	if err != nil || !page.HasMore || page.Before <= 1 || page.End != 30 {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	bytes := 0
	for _, message := range page.Messages {
		data, _ := json.Marshal(message)
		bytes += len(data)
	}
	if bytes > HistoryPageBytes {
		t.Fatalf("page exceeded budget: %d", bytes)
	}
}

func TestSubagentMetadataUsesSnapshotNanosecondTime(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child := seedObservedSubagent(t, []types.Message{{Role: "user", Content: "inspect"}})
	stat, err := os.Stat(filepath.Join(child.root, "child", "session.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Both the projection cache and fallback snapshot reader carry precise time.
	for _, cached := range []bool{true, false} {
		if !cached {
			if err := os.Remove(filepath.Join(child.root, "child", "observation.json")); err != nil {
				t.Fatal(err)
			}
		}
		info, err := ReadSubagentMetadata("parent", "child")
		if err != nil {
			t.Fatal(err)
		}
		if info.UpdatedAtNano != stat.ModTime().UnixNano() {
			t.Fatalf("cached=%v timestamp=%d, want %d", cached, info.UpdatedAtNano, stat.ModTime().UnixNano())
		}
	}
}

func TestObservationWorkspaceKindUsesSnakeCase(t *testing.T) {
	raw, err := json.Marshal(SubagentInfo{WorkspaceKind: "snapshot"})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["workspace_kind"]) != `"snapshot"` || fields["WorkspaceKind"] != nil {
		t.Fatalf("inconsistent observation JSON: %s", raw)
	}
}

func TestListsIncludeCommittedDotPrefixedTask(t *testing.T) {
	isolateSaveTestHome(t)
	child, err := OpenSubagent("parent", ".notes", "/workspace", false)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, child.Close)
	if err := child.Begin("explore", "inspect", nil); err != nil {
		t.Fatal(err)
	}
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", "done"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(child.root, ".deleted"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, list := range []func(string) ([]SubagentInfo, error){ListSubagents, ListSubagentsForAuthorization} {
		rows, err := list("parent")
		if err != nil || len(rows) != 1 || rows[0].ID != ".notes" {
			t.Fatalf("listed tasks: %+v, %v", rows, err)
		}
	}
}

func TestTaskListIgnoresOlderProjectionWithMatchingFileStats(t *testing.T) {
	isolateSaveTestHome(t)
	child := seedObservedSubagent(t, nil)
	saveResult := func(result string) {
		t.Helper()
		if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", result); err != nil {
			t.Fatal(err)
		}
	}
	saveResult("first")
	folder := filepath.Join(child.root, "child")
	manifest := filepath.Join(folder, "session.json")
	original, err := os.Stat(manifest)
	if err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(folder, "observation.json")
	oldProjection, err := os.ReadFile(cache)
	if err != nil {
		t.Fatal(err)
	}
	saveResult("later")
	// A crash can leave the previous observation file after the manifest commits.
	if err := os.WriteFile(cache, oldProjection, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(manifest, original.ModTime(), original.ModTime()); err != nil {
		t.Fatal(err)
	}
	items, err := ListSubagents("parent")
	if err != nil || len(items) != 1 || items[0].Result != "later" {
		t.Fatalf("task list after checkpoint = %+v, %v", items, err)
	}
}

func TestTaskListAfterRestoringManifest(t *testing.T) {
	isolateSaveTestHome(t)
	child := seedObservedSubagent(t, nil)
	path := filepath.Join(child.root, "child", "session.json")
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", "first"); err != nil {
		t.Fatal(err)
	}
	backup, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", "later"); err != nil {
		t.Fatal(err)
	}
	current, err := os.Stat(path)
	if err != nil || int64(len(backup)) != current.Size() {
		t.Fatalf("expected equal-sized manifests: %v", err)
	}
	if err := writeAtomic(path, backup, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, current.ModTime(), current.ModTime()); err != nil {
		t.Fatal(err)
	}
	items, err := ListSubagents("parent")
	if err != nil || len(items) != 1 || items[0].Result != "first" {
		t.Fatalf("list after restore: %+v, %v", items, err)
	}
}

func TestAssignmentProjectionLeavesEvidenceUntouched(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const raw = "model context\n[Current delegated task]\ninspect\nprivate guidance"
	child := seedObservedSubagent(t, []types.Message{{Role: "user", Source: "user", Content: raw}})
	page, err := SubagentHistory("parent", "child", 0, 1)
	testutil.Check(t, err)
	if len(page.Messages) != 1 || page.Messages[0].Content != "inspect" {
		t.Fatalf("assignment was not projected: %+v", page)
	}
	id, _ := child.CurrentAttemptIdentity()
	source, first, last, err := SubagentEvidenceSource(t.Context(), "parent", "child", id)
	testutil.Check(t, err)
	message, ok, err := source.Record(t.Context(), first, last)
	if err != nil || !ok || message.Content != raw {
		t.Fatalf("evidence changed after display read: %+v %v %v", message, ok, err)
	}
}

func TestSubagentHistoryTrimKeepsToolOwnerWithLaggingIndex(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child := seedObservedSubagent(t, []types.Message{{Role: "assistant", ReasoningContent: "internal", ToolCalls: []types.ToolCall{{ID: "a"}, {ID: "b"}}}})
	store := newHistoryStore(filepath.Join(child.root, "child"))
	_, err := store.Count(1, false)
	testutil.Check(t, err)
	// The index ends at the owner. The notice must stay within the batch
	// even if it is removed by either the byte limit or the record limit.
	tail := []types.Message{
		{Role: "user", Source: types.MessageSourceRuntimeEvent, Content: strings.Repeat("n", HistoryPageBytes)},
		{Role: "tool", ToolCallID: "a", Content: "first"},
		{Role: "tool", ToolCallID: "b", Content: "second"},
	}
	testutil.Check(t, child.Checkpoint(ctxmgr.ManagerSnapshot{TranscriptLazy: true, TranscriptBase: 1, Transcript: tail}, "completed", "done"))
	for _, index := range []string{"lagging", "complete", "missing"} {
		switch index {
		case "complete":
			_, err = store.Count(4, false)
			testutil.Check(t, err)
		case "missing":
			testutil.Check(t, os.Remove(filepath.Join(store.dir, "transcript.idx")))
		}
		for _, limit := range []int{2, 4} {
			page, err := SubagentHistory("parent", "child", 0, limit)
			if err != nil || page.Before != 3 || page.End != 4 || !page.HasMore || len(page.Messages) != 3 {
				t.Fatalf("index=%s limit=%d cursor=%d..%d rows=%d err=%v", index, limit, page.Before, page.End, len(page.Messages), err)
			}
			owner := page.Messages[0]
			if len(owner.ToolCalls) != 2 || owner.ReasoningContent != "" || page.Messages[1].ToolCallID != "a" || page.Messages[2].ToolCallID != "b" {
				t.Errorf("index=%s limit=%d owner or tool result changed", index, limit)
			}
		}
	}
}

func TestSubagentHistoryToolsBeforeAcrossParallelAndSplitPages(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	messages := []types.Message{
		{Role: "user", Content: "start"},
		{Role: "assistant", ToolCalls: []types.ToolCall{
			{ID: "c1", Function: types.FunctionCall{Name: "read"}},
			{ID: "c2", Function: types.FunctionCall{Name: "grep"}},
		}},
		{Role: "tool", ToolCallID: "c1", Content: "r1"},
		{Role: "tool", ToolCallID: "c2", Content: "r2"},
		{Role: "assistant", ToolCalls: []types.ToolCall{
			{ID: "c3", Function: types.FunctionCall{Name: "shell"}},
			{ID: "submit", Function: types.FunctionCall{Name: protocol.SubmitResultTool}},
		}},
		{Role: "tool", ToolCallID: "c3", Content: "r3"},
		{Role: "tool", ToolCallID: "submit", Content: "ok"},
	}
	child := seedObservedSubagent(t, messages)
	store := newHistoryStore(filepath.Join(child.root, "child"))
	_, err := store.Count(len(messages), false)
	testutil.Check(t, err)

	for _, mode := range []string{"indexed", "missing", "damaged"} {
		switch mode {
		case "missing":
			testutil.Check(t, os.Remove(filepath.Join(store.dir, "transcript.idx")))
		case "damaged":
			_, err = store.Count(len(messages), false)
			testutil.Check(t, err)
			data, err := os.ReadFile(filepath.Join(store.dir, "transcript.idx"))
			testutil.Check(t, err)
			data[historyHeaderSize+historyEntrySize-1] ^= 1
			testutil.Check(t, os.WriteFile(filepath.Join(store.dir, "transcript.idx"), data, 0600))
		}
		// Starts at seq 6 (tool c3), prepending owner seq 5 (c3 + excluded submit).
		// Preceding calls before owner seq 5 are c1 and c2 => ToolsBefore must be 2.
		split, err := SubagentHistory("parent", "child", 0, 2)
		testutil.Check(t, err)
		if split.Before != 6 || split.ToolsBefore == nil || *split.ToolsBefore != 2 {
			t.Fatalf("mode=%s split=%+v want Before=6 ToolsBefore=2", mode, split)
		}
		// Starts at seq 5 (assistant c3 + excluded submit), preceded by c1 and c2 => ToolsBefore=2.
		exact, err := SubagentHistory("parent", "child", 6, 1)
		testutil.Check(t, err)
		if exact.Before != 5 || exact.ToolsBefore == nil || *exact.ToolsBefore != 2 {
			t.Fatalf("mode=%s exact=%+v want Before=5 ToolsBefore=2", mode, exact)
		}
		// Starts at seq 3 (tool c1), prepending owner seq 2 (c1, c2) => ToolsBefore=0.
		ownerHead, err := SubagentHistory("parent", "child", 5, 2)
		testutil.Check(t, err)
		if ownerHead.Before != 3 || ownerHead.ToolsBefore == nil || *ownerHead.ToolsBefore != 0 {
			t.Fatalf("mode=%s ownerHead=%+v want Before=3 ToolsBefore=0", mode, ownerHead)
		}
	}
}

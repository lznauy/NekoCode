package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/internal/filelock"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/taskbridge"
)

func TestRejectedResumeDoesNotRepairHistory(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := OpenSubagent("parent", "child", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	testutil.Check(t, child.Begin("explore", "inspect", nil))
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", "done"); err != nil {
		t.Fatal(err)
	}
	testutil.Cleanup(t, child.Close)
	root, _ := subagentRoot("parent")
	path := filepath.Join(root, "child", "transcript.jsonl")
	before := []byte(`{"incomplete":`)
	if err := os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	if resumed, err := OpenSubagent("parent", "child", "/other", true); err == nil {
		testutil.Cleanup(t, resumed.Close)
		t.Fatal("workspace mismatch accepted")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("rejected resume repaired the transcript before validating ownership")
	}
}

func TestResumeToleratesShortObservationLock(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := OpenSubagent("parent", "child", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	testutil.Check(t, child.Begin("explore", "inspect", nil))
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "running", ""); err != nil {
		t.Fatal(err)
	}
	testutil.Cleanup(t, child.Close)
	root, _ := subagentRoot("parent")
	probe, err := os.OpenFile(filepath.Join(root, "child", ".active.lock"), os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := filelock.TryLock(probe); err != nil || !ok {
		testutil.Cleanup(t, probe.Close)
		t.Fatal("could not simulate observation lock", err)
	}
	done := make(chan struct{})
	go func() { defer close(done); time.Sleep(15 * time.Millisecond); testutil.Cleanup(t, probe.Close) }()
	resumed, err := OpenSubagent("parent", "child", "/project", true)
	<-done
	if err != nil {
		t.Fatalf("short observation lock rejected legal resume: %v", err)
	}
	testutil.Cleanup(t, resumed.Close)
}

func TestSubagentExclusiveOwnershipAndInterruptedRecovery(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := OpenSubagent("parent", "child", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, child.Close)
	if _, err := OpenSubagent("parent", "child", "/project", true); err == nil {
		t.Fatal("second writer acquired task")
	}
	if err := child.Begin("explore", "inspect", nil); err != nil {
		t.Fatal(err)
	}
	snap := ctxmgr.ManagerSnapshot{Messages: []types.Message{{Role: "user", Content: "inspect"}}, Transcript: []types.Message{{Role: "user", Content: "inspect"}}}
	if err := child.Checkpoint(snap, "running", ""); err != nil {
		t.Fatal(err)
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	resumed, err := OpenSubagent("parent", "child", "/project", true)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, resumed.Close)
	if resumed.Snapshot().Subagent.Status != "interrupted" {
		t.Fatal("stale running status not recovered as interrupted")
	}
	if err := resumed.Begin("coder", "change authority", nil); err == nil {
		t.Fatal("profile changed on resume")
	}
}

func TestSubagentRejectsTraversalAndWorkspaceMismatch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, ids := range [][2]string{{"../escape", "child"}, {"parent", "../escape"}} {
		if child, err := OpenSubagent(ids[0], ids[1], "/project", false); err == nil {
			testutil.Cleanup(t, child.Close)
			t.Fatal("accepted path traversal")
		}
	}
	child, err := OpenSubagent("parent", "child", "/project", false)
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
	testutil.Cleanup(t, child.Close)
	if other, err := OpenSubagent("parent", "child", "/other", true); err == nil {
		testutil.Cleanup(t, other.Close)
		t.Fatal("accepted another workspace")
	}
}

func TestSubagentTitleIsStableAcrossResume(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := OpenSubagent("parent", "child", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Begin("explore", "a long instruction used as the prompt", nil, "修复认证"); err != nil {
		t.Fatal(err)
	}
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", "done"); err != nil {
		t.Fatal(err)
	}
	testutil.Cleanup(t, child.Close)
	resumed, err := OpenSubagent("parent", "child", "/project", true)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, resumed.Close)
	if err := resumed.Begin("explore", "continue", nil, "不应覆盖原标题"); err != nil {
		t.Fatal(err)
	}
	if got := resumed.Snapshot().Subagent.Title; got != "修复认证" {
		t.Fatalf("title changed on resume: %q", got)
	}
	info, err := ReadSubagentMetadata("parent", "child")
	if err != nil || info.Title != "修复认证" {
		t.Fatalf("title missing from observation: %+v, %v", info, err)
	}
}

func TestSubagentAttemptsPreserveResultsUsageAndRanges(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := OpenSubagent("parent", "child", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Begin("explore", "first", nil); err != nil {
		t.Fatal(err)
	}
	first := ctxmgr.ManagerSnapshot{Messages: []types.Message{{Role: "user", Content: "first"}}, Transcript: []types.Message{{Role: "user", Content: "first"}}, TranscriptLazy: true}
	if err := child.Checkpoint(first, "completed", "first result", SubagentAttemptUsage{TotalTokens: 11}); err != nil {
		t.Fatal(err)
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}

	resumed, err := OpenSubagent("parent", "child", "/project", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := resumed.Begin("explore", "second", nil); err != nil {
		t.Fatal(err)
	}
	second := ctxmgr.ManagerSnapshot{Messages: []types.Message{{Role: "user", Content: "first"}, {Role: "user", Content: "second"}}, Transcript: []types.Message{{Role: "user", Content: "second"}}, TranscriptBase: 1, TranscriptLazy: true}
	if err := resumed.Checkpoint(second, "completed", "second result", SubagentAttemptUsage{TotalTokens: 22}); err != nil {
		t.Fatal(err)
	}
	if err := resumed.Close(); err != nil {
		t.Fatal(err)
	}

	page, err := SubagentAttempts("parent", "child", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Attempts) != 2 {
		t.Fatalf("attempts = %d, want 2", len(page.Attempts))
	}
	firstAttempt, secondAttempt := page.Attempts[0], page.Attempts[1]
	if firstAttempt.ID == "" || secondAttempt.ID == "" || firstAttempt.ID == secondAttempt.ID || firstAttempt.Seq != 1 || secondAttempt.Seq != 2 {
		t.Fatalf("invalid attempt identities: %+v %+v", firstAttempt, secondAttempt)
	}
	if firstAttempt.Result != "first result" || secondAttempt.Result != "second result" || firstAttempt.TotalTokens != 11 || secondAttempt.TotalTokens != 22 {
		t.Fatalf("attempt result or usage overwritten: %+v %+v", firstAttempt, secondAttempt)
	}
	if firstAttempt.TranscriptStart != 1 || firstAttempt.TranscriptEnd != 1 || secondAttempt.TranscriptStart != 2 || secondAttempt.TranscriptEnd != 2 {
		t.Fatalf("invalid transcript ranges: %+v %+v", firstAttempt, secondAttempt)
	}
}

func TestFirstCheckpointCrashRecoversTailAsInterruptedAttempt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := OpenSubagent("parent", "child", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Begin("explore", "first", nil); err != nil {
		t.Fatal(err)
	}
	first := ctxmgr.ManagerSnapshot{Messages: []types.Message{{Role: "user", Content: "first"}}, Transcript: []types.Message{{Role: "user", Content: "first"}}, TranscriptLazy: true}
	if err := child.Checkpoint(first, "completed", "done"); err != nil {
		t.Fatal(err)
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}

	resumed, err := OpenSubagent("parent", "child", "/project", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := resumed.Begin("explore", "crashed next attempt", nil); err != nil {
		t.Fatal(err)
	}
	root, _ := subagentRoot("parent")
	tail := []types.Message{{Role: "user", Source: "user", Content: "crashed next attempt"}}
	if _, err := appendTranscriptFrom(filepath.Join(root, "child"), 1, 1, tail); err != nil {
		t.Fatal(err)
	}
	// Closing without a new session.json commit leaves the previous completed
	// metadata next to the valid first-checkpoint tail.
	if err := resumed.Close(); err != nil {
		t.Fatal(err)
	}

	recovered, err := OpenSubagent("parent", "child", "/project", true)
	if err != nil {
		t.Fatal(err)
	}
	meta := recovered.Snapshot().Subagent
	if len(meta.Attempts) != 2 || meta.CurrentAttempt().Seq != 2 || meta.CurrentAttempt().Status != "interrupted" || meta.CurrentAttempt().TranscriptStart != 2 || meta.CurrentAttempt().TranscriptEnd != 2 {
		t.Fatalf("orphan tail was not recovered as an attempt: %+v", meta.Attempts)
	}
	if err := recovered.Begin("explore", "third", nil); err != nil {
		t.Fatal(err)
	}
	if got := recovered.Snapshot().Subagent.CurrentAttempt(); got.Seq != 3 || got.TranscriptStart != 3 {
		t.Fatalf("next attempt overlaps recovered tail: %+v", got)
	}
	defer testutil.Cleanup(t, recovered.Close)
	// No attempt prompt was committed for the recovered tail. The display
	// must retain the original message rather than replacing it with a blank.
	third := ctxmgr.ManagerSnapshot{TranscriptBase: 2, TranscriptLazy: true, Transcript: []types.Message{{Role: "user", Source: "user", Content: "model context: third"}}}
	testutil.Check(t, recovered.Checkpoint(third, "completed", "done"))
	page, err := SubagentHistory("parent", "child", 3, 1)
	testutil.Check(t, err)
	if len(page.Messages) != 1 || page.Messages[0].Content != tail[0].Content {
		t.Fatalf("recovered message hidden: %+v", page)
	}
}

func TestLegacySubagentDoesNotBackfillAttempts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := OpenSubagent("parent", "child", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Begin("explore", "legacy", nil); err != nil {
		t.Fatal(err)
	}
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", "legacy result"); err != nil {
		t.Fatal(err)
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	root, _ := subagentRoot("parent")
	path := filepath.Join(root, "child", "session.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	metadata := saved["subagent"].(map[string]any)
	delete(metadata, "attempts")
	delete(metadata, "current_attempt_id")
	data, _ = json.Marshal(saved)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	if resumed, err := OpenSubagent("parent", "child", "/project", true); err == nil {
		testutil.Cleanup(t, resumed.Close)
		t.Fatal("resumed task with no attempt history")
	}
}

func TestSubagentRecoveryKeepsValidTailInInterruptedAttempt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := OpenSubagent("parent", "child", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Begin("explore", "first", nil); err != nil {
		t.Fatal(err)
	}
	initial := ctxmgr.ManagerSnapshot{Messages: []types.Message{{Role: "user", Content: "first"}}, Transcript: []types.Message{{Role: "user", Content: "first"}}, TranscriptLazy: true}
	if err := child.Checkpoint(initial, "running", ""); err != nil {
		t.Fatal(err)
	}
	root, _ := subagentRoot("parent")
	tail := []types.Message{{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "unfinished", Function: types.FunctionCall{Name: "shell", Arguments: "{}"}}}}}
	if _, err := appendTranscriptFrom(filepath.Join(root, "child"), 1, 1, tail); err != nil {
		t.Fatal(err)
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	count, err := newHistoryStore(filepath.Join(root, "child")).Count(1, true)
	if err != nil || count != 2 {
		t.Fatalf("valid tail count = %d, err = %v", count, err)
	}

	resumed, err := OpenSubagent("parent", "child", "/project", true)
	if err != nil {
		t.Fatal(err)
	}
	previous := resumed.Snapshot().Subagent.CurrentAttempt()
	if previous == nil || previous.Status != "interrupted" || previous.TranscriptEnd != 2 {
		t.Fatalf("valid tail not retained in interrupted attempt: %+v", previous)
	}
	if err := resumed.Begin("explore", "second", nil); err != nil {
		t.Fatal(err)
	}
	next := ctxmgr.ManagerSnapshot{Messages: []types.Message{{Role: "user", Content: "second"}}, Transcript: []types.Message{{Role: "user", Content: "second"}}, TranscriptBase: 2, TranscriptLazy: true}
	if err := resumed.Checkpoint(next, "running", ""); err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, resumed.Close)
	meta := resumed.Snapshot().Subagent
	if len(meta.Attempts) != 2 || meta.Attempts[0].TranscriptEnd != 2 || meta.Attempts[1].TranscriptStart != 3 || meta.Attempts[1].TranscriptEnd != 3 {
		t.Fatalf("recovery mixed attempt ranges: %+v", meta.Attempts)
	}
}

func TestSavedExecutorCeilingCannotExpand(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := OpenSubagent("parent", "executor", "/workspace", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.SetToolCeiling([]string{"read", "mcp__demo__lookup"}); err != nil {
		t.Fatal(err)
	}
	if err := child.Begin("executor", "inspect", nil); err != nil {
		t.Fatal(err)
	}
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", "done"); err != nil {
		t.Fatal(err)
	}
	snapshot := child.Snapshot()
	snapshot.Subagent.ToolCeiling[0] = "shell"
	if child.Snapshot().Subagent.ToolCeiling[0] != "read" {
		t.Fatal("snapshot mutated task capabilities")
	}
	testutil.Cleanup(t, child.Close)
	metadata, err := ReadSubagentMetadata("parent", "executor")
	if err != nil || metadata.ToolCeiling == nil {
		t.Fatalf("capability ceiling lost through metadata observation cache: %+v %v", metadata, err)
	}
	restored, err := OpenSubagent("parent", "executor", "/workspace", true)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, restored.Close)
	if err := restored.SetToolCeiling([]string{"read", "shell"}); err == nil {
		t.Fatal("resumed task expanded capabilities")
	}
	if err := restored.SetToolCeiling([]string{"read"}); err != nil {
		t.Fatal(err)
	}
}

func TestEmptyExecutorCeilingRemainsCaptured(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := OpenSubagent("parent", "empty-executor", "/workspace", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.SetToolCeiling([]string{}); err != nil {
		t.Fatal(err)
	}
	testutil.Check(t, child.Begin("executor", "report missing capabilities", nil))
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", "no tools"); err != nil {
		t.Fatal(err)
	}
	testutil.Cleanup(t, child.Close)
	info, err := ReadSubagentMetadata("parent", "empty-executor")
	if err != nil {
		t.Fatal(err)
	}
	if info.ToolCeiling == nil || len(info.ToolCeiling) != 0 {
		t.Fatalf("empty captured capability set became legacy nil: %+v", info)
	}
	restored, err := OpenSubagent("parent", "empty-executor", "/workspace", true)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, restored.Close)
	if err := restored.SetToolCeiling([]string{"read"}); err == nil {
		t.Fatal("empty saved ceiling acquired a capability")
	}
}

func TestTaskUpdateReceiptRecoversFromUncommittedTranscriptTail(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := OpenSubagent("parent", "child", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Begin("explore", "inspect", nil); err != nil {
		t.Fatal(err)
	}
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "running", ""); err != nil {
		t.Fatal(err)
	}
	root, err := subagentRoot("parent")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "child", "session.json")
	oldManifest, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	manager := ctxmgr.New(ctxmgr.Config{})
	manager.AddTaskUpdate(7, "exactly one user update")
	if err := child.Checkpoint(manager.Snapshot(), "running", ""); err != nil {
		t.Fatal(err)
	}
	metadata, err := ReadSubagentMetadata("parent", "child")
	if err != nil || metadata.TaskUpdateSequence != 7 {
		t.Fatalf("canonical update floor lost: %+v %v", metadata, err)
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	// Transcript append committed, but the receipt in session.json did not.
	if err := os.WriteFile(path, oldManifest, 0600); err != nil {
		t.Fatal(err)
	}
	recovered, err := OpenSubagent("parent", "child", "/project", true)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, recovered.Close)
	snapshot := recovered.Snapshot().ContextSnapshot()
	restored := ctxmgr.New(ctxmgr.Config{})
	restored.Restore(snapshot)
	restored.AddTaskUpdate(7, "exactly one user update")
	got := restored.Snapshot()
	if got.TaskUpdateSequence != 7 {
		t.Fatalf("receipt was lost: %d", got.TaskUpdateSequence)
	}
	count := 0
	for _, message := range got.Messages {
		if message.Content == "exactly one user update" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("uncommitted tail replayed %d times", count)
	}
}

func TestToolCeilingPersistsBeforeBeginAndRejectsClosedSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := OpenSubagent("parent", "early-ceiling", "/workspace", false)
	if err != nil {
		t.Fatal(err)
	}
	if err = child.SetToolCeiling([]string{"read"}); err != nil {
		t.Fatal(err)
	}
	metadata, err := ReadSubagentMetadata("parent", "early-ceiling")
	if err != nil || len(metadata.ToolCeiling) != 1 || metadata.ToolCeiling[0] != "read" {
		t.Fatalf("ceiling not saved: %+v %v", metadata, err)
	}
	testutil.Cleanup(t, child.Close)
	if err = child.SetToolCeiling([]string{}); err == nil {
		t.Fatal("closed session accepted mutation")
	}
	var empty SubagentSession
	if err = empty.SetToolCeiling(nil); err == nil {
		t.Fatal("unopened session accepted mutation")
	}
}

func TestToolCeilingSaveFailureRestoresPreviousScope(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := OpenSubagent("parent", "ceiling-rollback", "/workspace", false)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, child.Close)
	if err = child.SetToolCeiling([]string{"read", "list"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(child.root, child.snapshot.ID, "session.json")
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err = child.SetToolCeiling([]string{"read"}); err == nil {
		t.Fatal("expected persistence failure")
	}
	if got := child.snapshot.Subagent.ToolCeiling; len(got) != 2 || got[1] != "list" {
		t.Fatalf("failed save changed scope: %v", got)
	}
}

func TestSubagentDemandOwnershipPersistsBeforeFirstAttempt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := OpenSubagent("parent", "owned", "/workspace", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.SetGroupID("original-plan"); err != nil {
		t.Fatal(err)
	}
	testutil.Cleanup(t, child.Close)
	meta, err := ReadSubagentMetadata("parent", "owned")
	if err != nil || meta.GroupID != "original-plan" {
		t.Fatalf("lost ownership before checkpoint: %+v %v", meta, err)
	}
	restored, err := OpenSubagent("parent", "owned", "/workspace", true)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, restored.Close)
	if err := restored.SetGroupID("original-plan"); err != nil {
		t.Fatal(err)
	}
	if err := restored.SetGroupID("another-plan"); err == nil {
		t.Fatal("resumed task changed demand")
	}
	if restored.Snapshot().Subagent.GroupID != "original-plan" {
		t.Fatal("failed change mutated ownership")
	}
}

func TestBackgroundBeginCanRetryFailedManifest(t *testing.T) {
	isolateSaveTestHome(t)
	child, err := OpenSubagent("parent", "worker", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, child.Close)

	manifest := filepath.Join(child.root, "worker", "session.json")
	if err := os.Mkdir(manifest, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := child.BeginBackground("run-1", "executor", "review", nil); err == nil {
		t.Fatal("expected a manifest error")
	}
	meta := child.Snapshot().Subagent
	if meta.Status != "created" || meta.CurrentAttemptID != "" || meta.RunCount != 0 {
		t.Errorf("failed begin published an attempt: status=%q id=%q count=%d", meta.Status, meta.CurrentAttemptID, meta.RunCount)
	}
	if err := os.Remove(manifest); err != nil {
		t.Fatal(err)
	}
	if err := child.BeginBackground("run-1", "executor", "review", nil); err != nil {
		t.Fatalf("retry: %v", err)
	}
	info, err := ReadSubagentMetadata("parent", "worker")
	if err != nil || info.CurrentAttemptID != "run-1" || info.RunCount != 1 {
		t.Fatalf("retry produced %+v, %v", info, err)
	}
}

func TestBackgroundBeginPersistsAdmittedIdentityAndResultOwnership(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := OpenSubagent("parent", "worker", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.BeginBackground("admitted-first", "executor", "first", nil); err != nil {
		t.Fatal(err)
	}
	info, err := ReadSubagentMetadata("parent", "worker")
	if err != nil || info.CurrentAttemptID != "admitted-first" || info.LatestAttempt == nil || !info.LatestAttempt.RuntimeResult {
		t.Fatalf("background identity not durable before execution: %+v %v", info, err)
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	resumed, err := OpenSubagent("parent", "worker", "/project", true)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, resumed.Close)
	if err := resumed.BeginBackground("admitted-first", "executor", "duplicate", nil); err == nil {
		t.Fatal("attempt identity was reused")
	}
	if err := resumed.BeginBackground("admitted-second", "executor", "second", nil); err != nil {
		t.Fatal(err)
	}
	info, err = ReadSubagentMetadata("parent", "worker")
	if err != nil || info.CurrentAttemptID != "admitted-second" || info.RunCount != 2 || !info.LatestAttempt.RuntimeResult {
		t.Fatalf("resumed attempt lost host identity: %+v %v", info, err)
	}
}

func TestSubagentPrivateHistoryKeepsItsOriginalResultInputScope(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := OpenSubagent("parent", "child", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	scope := protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "owner", Revision: "1"}, Mixed: true}
	refs := []string{"report-a", "report-b"}
	if err := child.BindExecution("worker-scope", scope, refs); err != nil {
		t.Fatal(err)
	}
	if err := child.SetResultInputs(refs); err != nil {
		t.Fatal(err)
	}
	child.SetDelegator(types.MessageActor{RoleIdentity: scope.Role})
	if err := child.Begin("executor", "read the supplied reports", nil); err != nil {
		t.Fatal(err)
	}
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{Archive: "summary of both private reports"}, "completed", "published finding"); err != nil {
		t.Fatal(err)
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	child, err = OpenSubagent("parent", "child", "/project", true)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, child.Close)
	if err := child.BindExecution("worker-scope", scope, []string{"report-b", "report-a"}); err != nil {
		t.Fatal(err)
	}
	for _, refs := range [][]string{nil, {"report-a"}, {"report-a", "report-c"}} {
		if err := child.BindExecution("worker-scope", scope, refs); err == nil {
			t.Fatalf("accepted changed report scope %v", refs)
		}
	}
	if err := child.BindExecution("different-worker", scope, refs); err == nil {
		t.Fatal("accepted changed worker")
	}
	other := protocol.TaskRoleScope{Role: protocol.RoleIdentity{ID: "other", Revision: "1"}, Mixed: true}
	if err := child.BindExecution("worker-scope", other, refs); err == nil {
		t.Fatal("accepted changed delegator under task lock")
	}
}

func TestUnsupportedTaskFormatIsUnavailableAtAllReaders(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child := seedObservedSubagent(t, []types.Message{{Role: "user", Content: "check"}})
	attempt := child.Snapshot().Subagent.CurrentAttemptID
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	root, _ := subagentRoot("parent")
	path := filepath.Join(root, "child", "session.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]json.RawMessage
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest["format_version"] = json.RawMessage("3")
	raw, err = json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}

	for _, check := range []func() error{
		func() error { _, err := ReadSubagentMetadata("parent", "child"); return err },
		func() error { _, err := SubagentHistory("parent", "child", 0, 1); return err },
		func() error { _, err := SubagentAttempts("parent", "child", 0, 1); return err },
		func() error {
			_, err := ReadSynchronousSubagentResult(t.Context(), "parent", taskbridge.ResultQuery{ID: "child", Limit: 1})
			return err
		},
		func() error {
			_, _, _, err := SubagentEvidenceSource(t.Context(), "parent", "child", attempt)
			return err
		},
		func() error {
			c, err := OpenSubagent("parent", "child", "/workspace", true)
			if c != nil {
				testutil.Cleanup(t, c.Close)
			}
			return err
		},
	} {
		if err := check(); err == nil || !strings.Contains(err.Error(), "unsupported session format v3") {
			t.Fatalf("obsolete task snapshot: %v", err)
		}
	}
	if saved, err := os.ReadFile(path); err != nil || !bytes.Equal(raw, saved) {
		t.Fatal("readers changed obsolete task", err)
	}
}

func TestSubagentMetadataRejectsTrailingManifestData(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child := seedObservedSubagent(t, []types.Message{{Role: "user", Content: "check"}})
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	root, err := subagentRoot("parent")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "child", "session.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{" \r\n", "{}", "broken"} {
		if err := os.WriteFile(path, append(raw, suffix...), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := ReadSubagentMetadata("parent", "child")
		if (err == nil) != (strings.TrimSpace(suffix) == "") {
			t.Errorf("suffix %q: err=%v", suffix, err)
		}
	}
}

func TestFailedCheckpointKeepsLastSavedTaskState(t *testing.T) {
	isolateSaveTestHome(t)
	child, err := OpenSubagent("parent", "worker", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, child.Close)
	if err := child.BeginBackground("first", "reader", "review", nil); err != nil {
		t.Fatal(err)
	}
	initial := ctxmgr.ManagerSnapshot{Messages: []types.Message{{Role: "user", Content: "initial"}}}
	if err := child.Checkpoint(initial, "running", ""); err != nil {
		t.Fatal(err)
	}

	folder := filepath.Join(child.root, "worker")
	before := child.Snapshot()
	data, err := os.ReadFile(filepath.Join(folder, "session.json"))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := decodeManifest(data, "worker")
	if err != nil {
		t.Fatal(err)
	}
	slot := messagesPath(folder, stored.Messages.Slot)
	if err := os.Rename(slot, slot+".saved"); err != nil {
		t.Fatal(err)
	}
	next := ctxmgr.ManagerSnapshot{
		Messages:   []types.Message{{Role: "assistant", Content: "final"}},
		Transcript: []types.Message{{Role: "assistant", Content: "final"}},
	}
	if err := child.Checkpoint(next, "completed", "final"); err == nil {
		t.Fatal("checkpoint succeeded with missing active slot")
	}
	if got := child.Snapshot(); !reflect.DeepEqual(got, before) {
		t.Errorf("failed checkpoint changed in-memory task: status %q, result %q", got.Subagent.Status, got.Subagent.Result)
	}
	if err := os.Rename(slot+".saved", slot); err != nil {
		t.Fatal(err)
	}
	if err := child.SetGroupID("review"); err != nil {
		t.Fatal(err)
	}
	info, err := ReadSubagentMetadata("parent", "worker")
	if err != nil || info.Status != "running" || info.TranscriptSeq != 0 {
		t.Fatalf("metadata update published failed checkpoint: %+v, %v", info, err)
	}
	if err := child.Checkpoint(next, "completed", "final"); err != nil {
		t.Fatal(err)
	}
	info, err = ReadSubagentMetadata("parent", "worker")
	if err != nil || info.Status != "completed" || info.TranscriptSeq != 1 || info.Result != "final" {
		t.Fatalf("retry did not publish the completed task: %+v, %v", info, err)
	}
}

func TestMetadataMatchesPublishedManifestAfterSyncError(t *testing.T) {
	isolateSaveTestHome(t)
	child, err := OpenSubagent("parent", "worker", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, child.Close)
	if err := child.SetIsolation("worktree"); err != nil {
		t.Fatal(err)
	}
	original := replaceSessionManifest
	t.Cleanup(func() { replaceSessionManifest = original })
	syncErr := errors.New("directory sync failed after rename")
	replaceSessionManifest = func(root *os.Root, name string, data []byte, perm os.FileMode) (bool, error) {
		committed, err := original(root, name, data, perm)
		if err == nil {
			return committed, syncErr
		}
		return committed, err
	}
	for _, change := range []struct {
		name string
		set  func() error
	}{
		{"group", func() error { return child.SetGroupID("plan") }},
		{"workspace", func() error { return child.SetWorkspaceKind("snapshot") }},
		{"baseline", func() error { return child.SetWorkspaceBaseline(strings.Repeat("a", 40), strings.Repeat("b", 40)) }},
		{"tools", func() error { return child.SetToolCeiling([]string{"read"}) }},
		{"inputs", func() error { return child.SetResultInputs([]string{"report"}) }},
	} {
		if err := change.set(); !errors.Is(err, syncErr) {
			t.Fatalf("%s: %v", change.name, err)
		}
		stored, err := readSubagentHeader(filepath.Join(child.root, "worker", "session.json"), "parent", "worker")
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(child.Snapshot().Subagent, stored.Subagent) {
			t.Errorf("%s: writer state differs from the published manifest", change.name)
		}
	}
}

func TestInactiveSubagentRejectsConfigurationChanges(t *testing.T) {
	isolateSaveTestHome(t)
	child, err := OpenSubagent("parent", "worker", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	for name, worker := range map[string]*SubagentSession{"closed": child, "unopened": {}} {
		t.Run(name+"/isolation", func(t *testing.T) {
			if err := worker.SetIsolation("worktree"); err == nil {
				t.Fatal("changed isolation without an open task")
			}
		})
		t.Run(name+"/binding", func(t *testing.T) {
			if err := worker.ExpandExecutionBinding("updated"); err == nil {
				t.Fatal("changed binding without an open task")
			}
		})
	}
}

func TestTaskGroupSurvivesCachedAndLegacyObservation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := OpenSubagent("parent", "child", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, child.Close)
	testutil.Check(t, child.Begin("explore", "inspect", nil))
	if err := child.SetGroupID("plan-A"); err != nil {
		t.Fatal(err)
	}
	if err := child.Checkpoint(ctxmgr.ManagerSnapshot{}, "completed", "done"); err != nil {
		t.Fatal(err)
	}
	testutil.Cleanup(t, child.Close)
	root, _ := subagentRoot("parent")
	path := filepath.Join(root, "child", "observation.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cached subagentProjection
	if err := json.Unmarshal(data, &cached); err != nil || cached.GroupID == nil || *cached.GroupID != "plan-A" {
		t.Fatalf("missing cached group: %v", err)
	}
	for _, legacy := range []bool{false, true} {
		if legacy {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			delete(fields, "group_id")
			old, _ := json.Marshal(fields)
			if err := os.WriteFile(path, old, 0600); err != nil {
				t.Fatal(err)
			}
		}
		for _, read := range []func(string) ([]SubagentInfo, error){ListSubagents, ListSubagentsForAuthorization} {
			rows, err := read("parent")
			if err != nil || len(rows) != 1 || rows[0].GroupID != "plan-A" {
				t.Fatalf("legacy=%v rows=%v err=%v", legacy, rows, err)
			}
		}
	}
}

func TestInspectionRestrictionPersistsAcrossResume(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	child, err := OpenSubagent("parent", "inspect", "/workspace", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := child.SetExecutorScope([]string{"shell", "read"}, true); err != nil {
		t.Fatal(err)
	}
	testutil.Cleanup(t, child.Close)
	info, err := ReadSubagentMetadata("parent", "inspect")
	if err != nil || !info.Inspect {
		t.Fatalf("missing inspection ceiling: %+v %v", info, err)
	}
	resumed, err := OpenSubagent("parent", "inspect", "/workspace", true)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, resumed.Close)
	if err := resumed.SetToolCeiling([]string{"shell"}); err == nil {
		t.Fatal("resumed with unrestricted shell")
	}
	if err := resumed.SetExecutorScope([]string{"shell"}, true); err != nil {
		t.Fatal(err)
	}
}

func TestBackgroundSetupCommitsOnceWithAttempt(t *testing.T) {
	isolateSaveTestHome(t)
	child, err := OpenSubagent("parent", "worker", "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, child.Close)
	original := replaceSessionManifest
	t.Cleanup(func() { replaceSessionManifest = original })
	writes := 0
	replaceSessionManifest = func(root *os.Root, name string, data []byte, perm os.FileMode) (bool, error) {
		writes++
		return original(root, name, data, perm)
	}
	setup := BackgroundSetup{
		GroupID: "plan", Isolation: "worktree", WorkspaceKind: "snapshot",
		WorkspaceBase: strings.Repeat("a", 40), SourceHead: strings.Repeat("b", 40),
		ToolCeiling: []string{"read", "list"}, Inspect: true, ResultInputs: []string{"ref"},
	}
	begin := func(id string, s BackgroundSetup) error {
		return child.BeginBackgroundWithSetup(s, id, "executor", "review", nil, "title")
	}
	if err := begin("first", setup); err != nil {
		t.Fatal(err)
	}
	before := child.Snapshot().Subagent
	if writes != 1 || before.GroupID != "plan" || before.WorkspaceKind != "snapshot" || before.SourceHead != setup.SourceHead || !before.Inspect || before.CurrentAttemptID != "first" {
		t.Fatalf("writes=%d metadata=%+v", writes, before)
	}
	for _, change := range []func(*BackgroundSetup){
		func(s *BackgroundSetup) { s.GroupID = "other" },
		func(s *BackgroundSetup) { s.WorkspaceBase = strings.Repeat("c", 40) },
		func(s *BackgroundSetup) { s.ToolCeiling = []string{"write"} },
		func(s *BackgroundSetup) { s.Inspect = false },
		func(s *BackgroundSetup) { s.ToolCeiling = nil; s.ResultInputs = []string{"new"} },
	} {
		bad := setup
		change(&bad)
		if err := begin("second", bad); err == nil || writes != 1 || !reflect.DeepEqual(before, child.Snapshot().Subagent) {
			t.Fatalf("invalid setup %+v: err=%v writes=%d", bad, err, writes)
		}
	}
	setup.ToolCeiling = nil
	if err := begin("second", setup); err != nil {
		t.Fatal(err)
	}
	stored, err := readSubagentHeader(filepath.Join(child.root, "worker", "session.json"), "parent", "worker")
	if err != nil {
		t.Fatal(err)
	}
	m := stored.Subagent
	if writes != 2 || m.CurrentAttemptID != "second" || m.ToolCeiling == nil || len(m.ToolCeiling) != 0 || !reflect.DeepEqual(m, child.Snapshot().Subagent) {
		t.Fatalf("writes=%d metadata=%+v", writes, m)
	}
}

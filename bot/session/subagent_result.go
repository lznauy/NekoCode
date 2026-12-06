package session

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"nekocode/bot/extension/tool/runtime/taskbridge"
	"nekocode/protocol"
)

const resultRefPrefix = "task-result.v1."

// The three file-component IDs can each expand to six JSON bytes per
// character before base64 encoding. Keep accepting references already issued.
const maxTaskResultRefBytes = 8 << 10

type taskResultIdentity struct {
	Parent  string `json:"parent"`
	Task    string `json:"task"`
	Attempt string `json:"attempt"`
	Status  string `json:"status"`
	Digest  string `json:"sha256"`
}

// ReadSynchronousSubagentResult reads the canonical result of a foreground
// attempt. Only the scheduler can return a committed background report.
func ReadSynchronousSubagentResult(ctx context.Context, parentID string, q taskbridge.ResultQuery) (taskbridge.ResultPage, error) {
	fail := func(err error) (taskbridge.ResultPage, error) { return taskbridge.ResultPage{}, err }
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	if !q.ValidRange() {
		return fail(fmt.Errorf("invalid result offset or limit"))
	}
	if q.Offset > 0 && q.Ref == "" {
		return fail(fmt.Errorf("use result_ref from the first page to continue"))
	}
	var pinned *taskResultIdentity
	if q.Ref != "" {
		if len(q.Ref) > maxTaskResultRefBytes || !strings.HasPrefix(q.Ref, resultRefPrefix) {
			return fail(fmt.Errorf("invalid result reference"))
		}
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(q.Ref, resultRefPrefix))
		if err != nil {
			return fail(fmt.Errorf("invalid result reference"))
		}
		var ref taskResultIdentity
		if json.Unmarshal(raw, &ref) != nil || ref.Parent != parentID || (q.ID != "" && q.ID != ref.Task) || (q.AttemptID != "" && q.AttemptID != ref.Attempt) {
			return fail(fmt.Errorf("result reference does not match this parent/task/attempt"))
		}
		q.ID, q.AttemptID = ref.Task, ref.Attempt
		pinned = &ref
	}
	root, err := subagentRoot(parentID)
	if err != nil {
		return fail(err)
	}
	if err := validateSubagentID(q.ID); err != nil {
		return fail(err)
	}
	if len(q.ID) > 255 || len(q.AttemptID) > 255 {
		return fail(fmt.Errorf("invalid result identity"))
	}
	meta, selected, err := readSynchronousAttempt(ctx, root, parentID, q)
	if err != nil {
		return fail(err)
	}
	if selected.Status == "running" {
		stopped, err := subagentOwnerAbsent(filepath.Join(root, q.ID))
		if err != nil {
			return fail(err)
		}
		if stopped {
			// The writer can publish its final checkpoint just before releasing
			// the lock. Recheck that exact attempt, including its owner.
			q.AttemptID = selected.ID
			meta, selected, err = readSynchronousAttempt(ctx, root, parentID, q)
			if err != nil {
				return fail(err)
			}
		}
		if selected.Status == "running" && (stopped || selected.ID != meta.CurrentAttemptID) {
			return fail(fmt.Errorf("attempt was interrupted before a final result was saved"))
		}
	}
	switch selected.Status {
	case "completed", "partial", "failed", "interrupted":
	default:
		return fail(&taskbridge.ResultNotReadyError{Status: selected.Status})
	}
	if selected.Result == "" {
		return fail(fmt.Errorf("attempt has no saved result"))
	}
	digest := sha256.Sum256([]byte(selected.Result))
	identity := taskResultIdentity{Parent: parentID, Task: q.ID, Attempt: selected.ID, Status: selected.Status, Digest: hex.EncodeToString(digest[:])}
	if pinned != nil && *pinned != identity {
		return fail(fmt.Errorf("result changed since this reference was issued; inspect a fresh first page"))
	}
	raw, err := json.Marshal(identity)
	if err != nil {
		return fail(err)
	}
	isolation := meta.Isolation
	if isolation == "" {
		isolation = "shared"
	}
	page, err := q.Paginate(selected.Result, taskbridge.ResultPage{
		WorkspaceBase: meta.WorkspaceBase, SourceHead: meta.SourceHead, WorkspaceKind: meta.WorkspaceKind, Isolation: isolation,
		ID: q.ID, AttemptID: selected.ID, Ref: resultRefPrefix + base64.RawURLEncoding.EncodeToString(raw), Status: selected.Status,
	})
	if err != nil {
		return fail(err)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	return page, nil
}

func readSynchronousAttempt(ctx context.Context, root, parentID string, q taskbridge.ResultQuery) (*SubagentMetadata, *SubagentAttempt, error) {
	header, err := readSubagentHeader(filepath.Join(root, q.ID, "session.json"), parentID, q.ID)
	if err != nil {
		return nil, nil, err
	}
	meta := header.Subagent
	if q.AttemptID == "" {
		q.AttemptID = meta.CurrentAttemptID
	}
	for i := range meta.Attempts {
		attempt := &meta.Attempts[i]
		if attempt.ID != q.AttemptID {
			continue
		}
		if !protocol.TaskRoleFromContext(ctx).Allows(attempt.Delegator.RoleIdentity) {
			break
		}
		if attempt.RuntimeResult {
			return nil, nil, fmt.Errorf("attempt result is owned by runtime; its committed report is unavailable, child transcript is not a substitute")
		}
		return meta, attempt, nil
	}
	return nil, nil, fmt.Errorf("attempt not found; use task_list latest_attempt.id or a previous result_ref")
}

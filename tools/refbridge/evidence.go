package refbridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

// readEvidence scans a bounded raw page, independently of artifact/skill links.
// No extra index or full-history search is required to inspect a returned ID.
func (s Source) readEvidence(ctx context.Context, scope string, q Query, base int, tail []types.Message, first int) (Page, error) {
	out := Page{SessionID: scope, Items: []Reference{}, Evidence: []EvidenceItem{}}
	if core.OutputStoreFromContext(ctx) == nil {
		return out, fmt.Errorf("reference actor unavailable")
	}
	// Explicit requests have already been checked against the child metadata.
	// Local history spans attempts but never crosses a task boundary.
	task := q.TaskID
	if task == "" {
		task = protocol.ExecutionFromContext(ctx).TaskID
	}
	end := historyEnd(base, len(tail), q.Before)
	// Historical summaries carry a receipt UUID and sequence. A UUID alone
	// searches one bounded page. Scoped IDs still verify the full digest.
	byReceipt := false
	exact := q.Sequence
	if q.ID != "" {
		out.Status = "missing"
		if IsReceiptID(q.ID) && task == "" {
			byReceipt = true
		} else {
			if !strings.HasPrefix(q.ID, "evidence.") || exact != 0 {
				return out, fmt.Errorf("use an evidence ID from list or a local receipt_id with its sequence")
			}
			seq, err := Sequence(q.ID)
			if err != nil {
				return out, err
			}
			exact = seq
		}
	}
	if q.Sequence != 0 && (!byReceipt || q.Before != 0 || q.Sequence < 1) {
		return out, fmt.Errorf("sequence requires a local receipt_id without a page cursor")
	}
	if exact != 0 {
		if exact > end || exact < first {
			if q.AttemptID != "" {
				out.Status = "wrong_scope"
			}
			return out, nil
		}
		end, q.Limit = exact, 1
	}
	bytes := 0
	// Reserve room for both physical invocations before consuming a source record.
	for sequence := end; sequence >= first && out.Scanned < q.Limit && len(out.Evidence) <= MaxPageRecords-2; sequence-- {
		msg, err := s.scanRecord(ctx, &out, sequence, base, tail)
		if err != nil {
			return Page{}, err
		}
		// Exact inspection reads at most one record and never needs a page budget.
		if exact == 0 {
			data, _ := json.Marshal(msg)
			if out.Scanned > 1 && bytes+len(data) > 64*1024 {
				break
			}
			bytes += len(data)
		}
		out.Before = sequence
		out.HasMore = exact == 0 && sequence > first
		summary := !s.visible(msg)
		if summary && (s.EvidenceSummary == nil || !s.EvidenceSummary(msg)) {
			continue
		}
		if msg.Role != "tool" || msg.ToolEvidence.Schema != 1 || len(msg.ToolEvidence.Executions) > 2 {
			continue
		}
		for _, receipt := range msg.ToolEvidence.Executions {
			item := evidenceItem(scope, sequence, msg.ToolEvidence, receipt)
			if q.ID != "" && q.ID != item.ID && !(byReceipt && q.ID == receipt.ID) {
				continue
			}
			if !ownedReceipt(receipt, task, q.AttemptID) {
				if q.AttemptID != "" && q.ID != "" {
					out.Status = "wrong_scope"
				}
				continue
			}
			item.Failure = receiptFailure(msg, receipt)
			if q.ID != "" && !summary {
				detail := msg.ToolEvidence
				receipt.Artifact = protocol.ToolOutputArtifact{Incomplete: receipt.Artifact.Incomplete}
				detail.Executions = []protocol.ExecutionReceipt{receipt}
				item.Detail = &detail
			}
			out.Evidence = append(out.Evidence, item)
			if q.ID != "" {
				out.Status = "recorded"
				out.HasMore = false
				return out, nil
			}
		}
	}
	if byReceipt && out.HasMore {
		out.Status = "searching"
	}
	return out, nil
}

// Error text can contain private arguments, outputs or credentials. Report
// only fixed diagnostics from an exact error receipt, including legacy logs.
func receiptFailure(msg types.Message, r protocol.ExecutionReceipt) string {
	if r.Status != "error" {
		return ""
	}
	if r.Process.FailedExit() {
		return fmt.Sprintf("process exited with code %d", r.Process.ExitCode)
	}
	if r.ErrorHash == "" || r.ErrorHash != core.EvidenceHash([]byte(msg.Content)) {
		return ""
	}
	if strings.HasPrefix(msg.Content, "approval context changed;") {
		return "approval context changed"
	}
	return ""
}

func IsReceiptID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.String() == value
}

func ownedReceipt(receipt protocol.ExecutionReceipt, task, attempt string) bool {
	if !IsReceiptID(receipt.ID) || receipt.Tool == "" {
		return false
	}
	execution := receipt.Execution
	if task == "" {
		return execution.TaskID == "" && execution.AttemptID == ""
	}
	return execution.TaskID == task && execution.AttemptID != "" &&
		(attempt == "" || execution.AttemptID == attempt)
}

func evidenceItem(scope string, sequence int, evidence protocol.ToolEvidence, receipt protocol.ExecutionReceipt) EvidenceItem {
	// Bind the alias to both scope and the actual stored receipt/delivery values.
	evidence.Executions = []protocol.ExecutionReceipt{receipt}
	data, _ := json.Marshal(struct {
		Scope    string
		Sequence int
		Evidence protocol.ToolEvidence
	}{scope, sequence, evidence})
	digest := sha256.Sum256(data)
	return EvidenceItem{ID: fmt.Sprintf("evidence.%d.%s", sequence, hex.EncodeToString(digest[:])), Sequence: sequence, ReceiptID: receipt.ID, Tool: receipt.Tool, Status: receipt.Status, HasArtifact: receipt.Artifact.Path != ""}
}

// ReadAttemptEvidence is for a parent-bound source whose owner and committed
// sequence interval were established from the authoritative child metadata.
// It does not impersonate the child actor in ctx or grant file permissions.
func (s Source) ReadAttemptEvidence(ctx context.Context, scope string, q Query, first, last int, owner protocol.ExecutionIdentity) (Page, error) {
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	if scope == "" || q.Kind != EvidenceKind || q.TaskID != owner.TaskID || q.AttemptID != owner.AttemptID || owner.TaskID == "" || owner.AttemptID == "" || first < 1 || last < first-1 || q.Before < 0 || q.Limit < 1 || q.Limit > MaxPageRecords {
		return Page{}, fmt.Errorf("invalid attempt evidence query")
	}
	return s.readEvidence(ctx, scope, q, last, nil, first)
}

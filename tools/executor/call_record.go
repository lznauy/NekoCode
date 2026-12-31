package executor

import (
	"context"
	"errors"

	textutil "nekocode/internal/text"
	"nekocode/protocol"
	"nekocode/tools/core"
)

// One call may execute twice after approval. Keep both receipts and finalize
// the visible hash only after checkpoints and output preservation have run.
type callRecord struct {
	call        core.ToolCallItem
	requestHash string
	denied      bool
	stage       string
	cause       error
	evidence    protocol.ToolEvidence
}

func (r *callRecord) invoke(e *Executor, callCtx context.Context, run func() (core.ToolOutput, error)) (core.ToolOutput, error) {
	output, receipt, err := observeExecution(callCtx, r.call, run)
	if r.requestHash != receipt.ArgumentsHash {
		receipt.RequestHash = r.requestHash
	}
	r.evidence.Executions = append(r.evidence.Executions, receipt)
	r.evidence.FileChanged = r.evidence.FileChanged || output.WorkspaceChanged || output.ChangedPath != ""
	if output.ChangedPath != "" && e.state.OnFileChanged != nil {
		e.state.OnFileChanged(callCtx, receipt.Tool, output.ChangedPath)
	}
	r.cause = errors.Join(r.cause, err)
	return output, err
}

func (r *callRecord) finish(e *Executor, ctx context.Context, result *core.ToolCallResult) {
	evidence := &r.evidence
	e.preserveOutput(result, evidence)
	result.Cause, result.PermissionDenied = r.cause, r.denied
	if len(evidence.Executions) > 0 {
		evidence.ReturnedHash = core.OutputHash(result.TextOutput())
		result.Evidence = *evidence
	} else {
		result.NonExecution = core.NotExecuted(ctx, r.call, r.stage, result.Error).NonExecution
	}
}

func (e *Executor) preserveOutput(result *core.ToolCallResult, evidence *protocol.ToolEvidence) {
	store := e.state.OutputStore
	bounded, err := store.BoundOutput(result.TextOutput(), core.ToolOutputBudget(result.Name))
	if err == nil {
		err = store.AuthorizeDelivery(result.Artifact, bounded.Artifact, e.AllowOutputFile)
	}
	if err != nil {
		evidence.PreservationFailed = true
		result.Error = "cannot preserve tool result: " + err.Error()
		result.Output = ""
		result.Artifact = protocol.ToolOutputArtifact{}
		result.Process.OutputComplete = false
		return
	}
	evidence.Bounded = bounded.Text != result.TextOutput().Text || bounded.Artifact != result.Artifact
	normalized := textutil.NormalizeTerminalOutput(bounded.Text)
	evidence.Normalized = normalized != bounded.Text
	bounded.Text = normalized
	result.Artifact = bounded.Artifact
	result.Process = bounded.Process
	if result.Error != "" {
		result.Error, result.Output = bounded.Text, ""
	} else {
		result.Output = bounded.Text
	}
}

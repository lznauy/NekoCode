package protocol

import "slices"

// ProcessObservation is a sampled process fact, independent of tool errors.
// Empty State means no observation. ExitCodeKnown is true only for a normal
// exit. OutputComplete concerns captured bytes before text normalization.
type ProcessObservation struct {
	// TestReportState is pending while exited Go test output is draining, or unreadable on a pipe error.
	TestReportState string `json:"test_report_state,omitempty"`
	// NoTestsRun records an explicit empty test report from a recognized runner.
	NoTestsRun  bool   `json:"no_tests_run,omitempty"`
	TestName    string `json:"test_name,omitempty"`
	TestOutcome string `json:"test_outcome,omitempty"`
	// SampleHash identifies the output preview before process handles and status labels are added.
	SampleHash     string `json:"sample_hash,omitempty"`
	Task           string `json:"task,omitempty"`
	Reason         string `json:"reason,omitempty"`
	NewOutputBytes uint64 `json:"new_output_bytes,omitempty"`
	UnchangedWaits int    `json:"unchanged_waits,omitempty"`
	State          string `json:"state,omitempty"`
	ExitCode       int    `json:"exit_code,omitempty"`
	ExitCodeKnown  bool   `json:"exit_code_known,omitempty"`
	OutputComplete bool   `json:"output_complete,omitempty"`
}

// FailedExit reports an observed process failure independently of the tool API error.
func (p ProcessObservation) FailedExit() bool {
	return p.ExitCodeKnown && p.ExitCode != 0
}

// SuccessfulCheck requires a clean exit and a conclusive report when test
// metadata is present. Callers still verify the tool receipt and any required
// test name. A plain command can succeed without producing a test report.
func (p ProcessObservation) SuccessfulCheck() bool {
	if p.State != "exited" || !p.ExitCodeKnown || p.ExitCode != 0 || p.NoTestsRun || p.TestReportState != "" {
		return false
	}
	return p.TestOutcome == "pass" || (p.TestName == "" && p.TestOutcome == "")
}

// ExecutionReceipt records one physical tool-function invocation. Success for
// a tool without process facts means a nil tool error, never business success.
// Hashes identify boundary values; they are not permissions or signatures.
type ExecutionReceipt struct {
	ID        string            `json:"id"`
	Execution ExecutionIdentity `json:"execution"`
	CallID    string            `json:"call_id,omitempty"`
	Tool      string            `json:"tool"`
	// RequestHash preserves the pre-normalization input when it differs.
	RequestHash   string             `json:"request_hash,omitempty"`
	ArgumentsHash string             `json:"arguments_hash,omitempty"`
	StartedAt     int64              `json:"started_at"`
	EndedAt       int64              `json:"ended_at"`
	Status        string             `json:"status"`
	ErrorKind     string             `json:"error_kind,omitempty"`
	OutputHash    string             `json:"output_hash"`
	ErrorHash     string             `json:"error_hash,omitempty"`
	RawComplete   bool               `json:"raw_complete"`
	Process       ProcessObservation `json:"process,omitzero"`
	Artifact      ToolOutputArtifact `json:"artifact,omitzero"`
}

// ComparableSuccess requires a complete artifact and stable input and output
// identities. Callers apply their own tool and process constraints.
func (r *ExecutionReceipt) ComparableSuccess() bool {
	return r.Status == "success" && r.Tool != "" && r.ArgumentsHash != "" && r.OutputHash != "" && !r.Artifact.Incomplete
}

// ChildToolEvidence links a nested tool outcome to its enclosing transcript record.
type ChildToolEvidence struct {
	CallID       string             `json:"call_id"`
	Tool         string             `json:"tool"`
	Executions   []ExecutionReceipt `json:"executions,omitempty"`
	NonExecution ToolNonExecution   `json:"non_execution,omitzero"`
	ReturnedHash string             `json:"returned_hash,omitempty"`
}

// TaskObservation identifies the delegated child, independent of the caller's
// execution identity and of any error delivering the result.
type TaskObservation struct {
	ID         string `json:"id,omitempty"`
	AttemptID  string `json:"attempt_id,omitempty"`
	AttemptSeq int    `json:"attempt_seq,omitempty"`
	Status     string `json:"status,omitempty"`
	Isolation  string `json:"isolation,omitempty"`
}

// ToolEvidence is authoritative on the tool transcript record. Completion
// events may carry an earlier executor-delivery snapshot without admission.
// ReturnedHash identifies the executor delivery; VisibleHash identifies the
// initial context admission, not provider receipt or subsequent re-projection.
type ToolEvidence struct {
	Task               TaskObservation     `json:"task,omitzero"`
	Children           []ChildToolEvidence `json:"children,omitempty"`
	Schema             int                 `json:"schema"`
	Executions         []ExecutionReceipt  `json:"executions"`
	ReturnedHash       string              `json:"returned_hash"`
	VisibleHash        string              `json:"visible_hash,omitempty"`
	Normalized         bool                `json:"normalized,omitempty"`
	Bounded            bool                `json:"bounded,omitempty"`
	PreservationFailed bool                `json:"preservation_failed,omitempty"`
	FileChanged        bool                `json:"file_changed,omitempty"`
	Admission          string              `json:"admission,omitempty"`
}

// Clone detaches the receipt slice before passing evidence to an observer.
func (e ToolEvidence) Clone() ToolEvidence {
	e.Children = slices.Clone(e.Children)
	for i := range e.Children {
		e.Children[i].Executions = slices.Clone(e.Children[i].Executions)
	}
	e.Executions = slices.Clone(e.Executions)
	return e
}

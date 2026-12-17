package state

import "nekocode/protocol"

// A complete report owns its counts. Only a clipped preview needs the
// separately recorded totals, which include checks omitted from the preview.
func (t *Task) EvidenceCounts() protocol.ReportedEvidence {
	if t.Review == nil || !protocol.TaskReportVisible(t.Status, t.AttemptID == "") {
		return protocol.ReportedEvidence{}
	}
	if t.ReviewComplete {
		return t.Review.EvidenceCounts()
	}
	if t.Evidence != (protocol.ReportedEvidence{}) {
		return t.Evidence
	}
	// The preview retains the file list only when it fits in full.
	return protocol.ReportedEvidence{Files: len(t.Review.Files)}
}

// ReportPreview snapshots only settled scheduler facts under the caller's lock.
func (t *Task) ReportPreview() protocol.AttemptReport {
	if !protocol.TaskReportVisible(t.Status, t.AttemptID == "") {
		return protocol.AttemptReport{}
	}
	r := protocol.AttemptReport{ResultRef: t.ResultRef}
	if t.Review == nil {
		return r
	}
	r.HandoffOutcome, r.NextAction = t.Review.Outcome, t.Review.NextAction
	r.SameIssuesAttempts = t.SameIssuesAttempts()
	r.Evidence = t.EvidenceCounts()
	r.ReportedFileCount = r.Evidence.Files
	files := t.Review.Files
	for _, file := range files[:min(8, len(files))] {
		if len(file) > 0 && len(file) <= 256 {
			r.ReportedFiles = append(r.ReportedFiles, file)
		}
	}
	return r
}

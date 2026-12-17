package headless

import (
	"context"
	"errors"
	"slices"
	"strings"

	"nekocode/internal/secrets"
	"nekocode/protocol"
	rt "nekocode/runtime"
)

type taskScope interface {
	TaskControlScope() protocol.TaskRoleScope
}

// Bind only configured operations. The worker role is read at invocation,
// and a shell capability never grants access to worker reports.
type taskMethods struct {
	workers func(rt.SubagentFilter) (rt.SubagentPage, error)
	shell   func(string, string, int, int) (protocol.ShellProcessPage, error)
	cancel  func(context.Context, string, string) error
	stop    func(string, string) error
}

func (s *server) taskMethods(c rt.CapabilityManifest) taskMethods {
	var t taskMethods
	if b, ok := s.backend.(interface {
		taskScope
		Subagents(rt.SubagentFilter) (rt.SubagentPage, error)
	}); ok && c.SubagentList {
		t.workers = func(f rt.SubagentFilter) (rt.SubagentPage, error) {
			f.RoleScope = b.TaskControlScope()
			return b.Subagents(f)
		}
		if ctl, ok := s.backend.(interface {
			CancelBackgroundTask(context.Context, string, string) error
		}); ok {
			t.cancel = func(ctx context.Context, session, id string) error {
				return ctl.CancelBackgroundTask(protocol.WithTaskRole(ctx, b.TaskControlScope()), session, id)
			}
		}
	}
	if b, ok := s.backend.(interface {
		ShellProcessPage(string, string, int, int) (protocol.ShellProcessPage, error)
	}); ok && c.ShellProcessList {
		t.shell = b.ShellProcessPage
	}
	if b, ok := s.backend.(interface{ StopShellProcess(string, string) error }); ok && c.ShellProcessStop {
		t.stop = b.StopShellProcess
	}
	return t
}

// Keep IDs namespaced. Never expose commands, reasoning, log paths or raw tool arguments.
type taskRow struct {
	SameIssuesAttempts int                       `json:"same_issues_attempts,omitempty"`
	Evidence           protocol.ReportedEvidence `json:"reported_evidence,omitzero"`
	Attention          string                    `json:"attention,omitempty"`
	HandoffOutcome     string                    `json:"handoff_outcome,omitempty"`
	NextAction         string                    `json:"next_action,omitempty"`
	GroupID            string                    `json:"group_id,omitempty"`
	Isolation          string                    `json:"isolation,omitempty"`
	Delivery           string                    `json:"delivery,omitempty"`
	ReportedFiles      []string                  `json:"reported_files,omitempty"`
	ReportedFileCount  int                       `json:"reported_file_count,omitempty"`
	ID                 string                    `json:"id"`
	Title              string                    `json:"title,omitempty"`
	Status             string                    `json:"status"`
	Profile            string                    `json:"profile,omitempty"`
	Background         bool                      `json:"background,omitempty"`
	Owner              string                    `json:"owner,omitempty"`
	Attempt            string                    `json:"attempt_id,omitempty"`
	Result             string                    `json:"result,omitempty"`
	EvidenceEnd        int                       `json:"transcript_seq,omitempty"`
	Next               string                    `json:"next"`
	Requests           []string                  `json:"request_ids,omitempty"`
}

func (s *server) taskPage(t taskMethods, kind, groupID string, attentionOnly bool, offset, limit int) (any, error) {
	if offset < 0 || limit < 0 || limit > 100 {
		return nil, errors.New("invalid task page")
	}
	if limit == 0 {
		limit = 25
	}

	items := make([]taskRow, 0, limit)
	var group *protocol.GroupReview
	var total int
	switch kind {
	case "worker":
		if t.workers == nil {
			return nil, errors.New("worker list unavailable")
		}
		page, err := t.workers(rt.SubagentFilter{AttentionOnly: attentionOnly, GroupID: groupID, SessionID: s.sessionID, PrioritizeActive: true, Offset: offset, Limit: limit})
		if err != nil {
			return nil, err
		}
		group = page.GroupReview
		total = page.Total
		type attempt struct{ task, id string }
		requests := make(map[attempt][]string)
		for id, p := range s.pending {
			if p.taskID != "" && p.attemptID != "" {
				key := attempt{p.taskID, p.attemptID}
				requests[key] = append(requests[key], id)
			}
		}
		for _, v := range page.Items {
			if v.SessionID != "" && v.SessionID != s.sessionID {
				return nil, errors.New("unexpected task session")
			}
			row := taskRow{Attention: v.Attention, GroupID: v.GroupID, Isolation: v.Isolation, Delivery: v.Delivery, ID: "worker:" + v.ID, Title: protocol.SubagentTextPreview(secrets.Redact(v.Title), 160), Owner: v.Owner.ID, Profile: v.Profile, Background: v.Background, Status: v.Status, Next: "monitor"}
			if current := v.CurrentAttempt(); current != nil {
				report := v.CurrentReport()
				row.HandoffOutcome, row.NextAction = report.HandoffOutcome, secrets.Redact(report.NextAction)
				row.SameIssuesAttempts, row.Evidence = report.SameIssuesAttempts, report.Evidence
				row.ReportedFileCount = report.ReportedFileCount
				for _, file := range report.ReportedFiles {
					row.ReportedFiles = append(row.ReportedFiles, secrets.Redact(file))
				}
				row.Attempt = current.ID
				row.EvidenceEnd = current.TranscriptEnd
				row.Result = protocol.SubagentTextPreview(secrets.Redact(current.Result), 512)
				if row.Result == "" && current.Status == v.Status {
					row.Result = protocol.SubagentTextPreview(secrets.Redact(v.Result), 512)
				}
			}
			if v.Reviewable() {
				row.Next = "review"
			}
			row.Requests = requests[attempt{v.ID, row.Attempt}]
			if len(row.Requests) > 0 {
				slices.Sort(row.Requests)
				row.Next = "respond"
			}
			items = append(items, row)
		}
	case "shell":
		if t.shell == nil {
			return nil, errors.New("shell list unavailable")
		}
		page, err := t.shell(s.sessionID, "", offset, limit)
		if err != nil {
			return nil, err
		}
		total = page.Total
		offset = page.Offset
		for _, v := range page.Rows {
			row := taskRow{ID: "shell:" + v.ID, Owner: v.Actor, Attempt: v.AttemptID, Status: v.Status, Next: "monitor"}
			if !v.EndedAt.IsZero() {
				row.Next = "review"
			}
			items = append(items, row)
		}
	default:
		return nil, errors.New("kind must be worker or shell")
	}
	out := map[string]any{"session_id": s.sessionID, "items": items, "total": total, "next_offset": offset + len(items), "has_more": offset+len(items) < total}
	if group != nil {
		out["group_review"] = group
	}
	return out, nil
}

func (t taskMethods) cancelTask(ctx context.Context, session, id string) error {
	kind, key, ok := strings.Cut(id, ":")
	if !ok || strings.TrimSpace(key) == "" {
		return errors.New("expected a namespaced task_id")
	}

	switch kind {
	case "worker":
		if t.cancel == nil {
			return errors.New("worker cancellation unavailable")
		}
		return t.cancel(ctx, session, key)
	case "shell":
		if t.stop == nil {
			return errors.New("shell cancellation unavailable")
		}
		return t.stop(session, key)
	default:
		return errors.New("unknown task kind")
	}
}

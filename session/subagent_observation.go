package session

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"nekocode/internal/cleanup"
	"nekocode/internal/filelock"
	utilfs "nekocode/internal/fs"
	"nekocode/protocol"
	"nekocode/provider/types"
)

// SubagentInfo is a bounded read model. It never carries active model context.
type SubagentInfo struct {
	executionBinding   string
	historyOwners      map[protocol.RoleIdentity]bool
	GroupID            string           `json:"-"`
	WorkspaceKind      string           `json:"workspace_kind,omitempty"`
	ResultInputs       []string         `json:"-"`
	TaskUpdateSequence uint64           `json:"-"`
	Inspect            bool             `json:"-"`
	ToolCeiling        []string         `json:"-"`
	Isolation          string           `json:"isolation,omitempty"`
	ID                 string           `json:"id"`
	ParentSessionID    string           `json:"parent_session_id"`
	Title              string           `json:"title,omitempty"`
	Profile            string           `json:"profile"`
	Skills             []string         `json:"skills,omitempty"`
	Prompt             string           `json:"prompt"`
	Status             string           `json:"status"`
	RunCount           int              `json:"run_count"`
	Result             string           `json:"result,omitempty"`
	CreatedAt          int64            `json:"created_at"`
	UpdatedAt          int64            `json:"updated_at"`
	UpdatedAtNano      int64            `json:"-"` // actual committed snapshot mtime, not second-resolution UI time
	TranscriptSeq      int              `json:"transcript_seq"`
	Error              string           `json:"error,omitempty"`
	CurrentAttemptID   string           `json:"current_attempt_id,omitempty"`
	LatestAttempt      *SubagentAttempt `json:"latest_attempt,omitempty"`
}

type SubagentAttemptPage struct {
	Attempts []SubagentAttempt
	Before   int
	End      int
	Total    int
	HasMore  bool
}

type subagentProjection struct {
	// A nil group identifies legacy caches that omitted ownership.
	GroupID       *string      `json:"group_id"`
	Revision      string       `json:"revision"`
	Name          string       `json:"name,omitempty"`
	FormatVersion int          `json:"format_version"`
	SourceSize    int64        `json:"source_size"`
	SourceTime    int64        `json:"source_time"`
	Info          SubagentInfo `json:"info"`
}

func infoFromSnapshot(s *Snapshot) SubagentInfo {
	m := s.Subagent
	var latest *SubagentAttempt
	if attempt := m.CurrentAttempt(); attempt != nil {
		copy := *attempt
		copy.Prompt = protocol.SubagentTextPreview(copy.Prompt, 1024)
		copy.Result = protocol.SubagentTextPreview(copy.Result, 4096)
		latest = &copy
	}
	owners := make(map[protocol.RoleIdentity]bool)
	for _, attempt := range m.Attempts {
		owners[attempt.Delegator.RoleIdentity] = true
	}
	info := SubagentInfo{executionBinding: m.ExecutionBinding, historyOwners: owners, GroupID: m.GroupID, ResultInputs: slices.Clone(m.ResultInputs), TaskUpdateSequence: s.TaskUpdateSequence, Inspect: m.Inspect, ToolCeiling: slices.Clone(m.ToolCeiling), WorkspaceKind: m.WorkspaceKind, Isolation: m.Isolation, ID: s.ID, ParentSessionID: m.ParentSessionID, Title: m.Title, Profile: m.Profile, Skills: append([]string(nil), m.Skills...), Prompt: protocol.SubagentTextPreview(m.Prompt, 1024), Status: m.Status, RunCount: m.RunCount, Result: protocol.SubagentTextPreview(m.Result, 4096), CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt, TranscriptSeq: s.TranscriptSeq, CurrentAttemptID: m.CurrentAttemptID, LatestAttempt: latest}
	return info
}

// Projection failure does not invalidate a committed context. Readers detect
// a missing/stale projection using the source file identity and rebuild it.
func (s *SubagentSession) writeProjection() {
	d := filepath.Join(s.root, s.snapshot.ID)
	stat, err := os.Stat(filepath.Join(d, "session.json"))
	if err != nil {
		return
	}
	data, err := json.Marshal(subagentProjection{GroupID: &s.snapshot.Subagent.GroupID, Revision: s.snapshot.revision, Name: s.snapshot.Name, FormatVersion: currentSnapshotVersion, SourceSize: stat.Size(), SourceTime: stat.ModTime().UnixNano(), Info: infoFromSnapshot(s.snapshot)})
	if err == nil {
		_ = writeAtomic(filepath.Join(d, "observation.json"), data, 0600)
	}
}

func readSubagentInfoSource(root, parentID, id string, useProjection bool) (SubagentInfo, error) {
	d := filepath.Join(root, id)
	path := filepath.Join(d, "session.json")
	if err := checkSubagentVisible(root, id); err != nil {
		return SubagentInfo{}, err
	}
	file, err := utilfs.OpenRegularFile(path)
	if err != nil {
		return SubagentInfo{}, err
	}
	defer cleanup.Close(file)
	stat, err := file.Stat()
	if err != nil {
		return SubagentInfo{}, err
	}
	if useProjection {
		var projection subagentProjection
		data, err := readSessionFile(nil, filepath.Join(d, "observation.json"))
		if err == nil && json.Unmarshal(data, &projection) == nil && projection.GroupID != nil && projection.FormatVersion == currentSnapshotVersion && projection.SourceSize == stat.Size() && projection.SourceTime == stat.ModTime().UnixNano() && projection.Info.ID == id && projection.Info.ParentSessionID == parentID && projectionMatchesManifest(file, projection.Revision, projection.Name) {
			projection.Info.GroupID = *projection.GroupID
			projection.Info.UpdatedAtNano = stat.ModTime().UnixNano()
			return observeOwnership(d, projection.Info)
		}
	}
	// Decode only required fields on cache miss; active context is discarded.
	header, err := decodeSubagentHeader(file, parentID, id)
	if err != nil {
		return SubagentInfo{}, err
	}
	info := infoFromSnapshot(&Snapshot{TaskUpdateSequence: header.TaskUpdateSequence, ID: id, CreatedAt: header.CreatedAt, UpdatedAt: header.UpdatedAt, TranscriptSeq: header.TranscriptSeq, Subagent: header.Subagent})
	info.UpdatedAtNano = stat.ModTime().UnixNano()
	return observeOwnership(d, info)
}

func observeOwnership(d string, info SubagentInfo) (SubagentInfo, error) {
	if info.Status != "running" {
		return info, nil
	}
	stopped, err := subagentOwnerAbsent(d)
	if err != nil {
		return info, err
	}
	if stopped {
		info.Status = "interrupted"
		if info.LatestAttempt != nil && info.LatestAttempt.Status == "running" {
			info.LatestAttempt.Status = "interrupted"
		}
	}
	return info, nil
}

func subagentOwnerAbsent(d string) (bool, error) {
	f, err := utilfs.OpenRegularFileWithFlags(filepath.Join(d, ".active.lock"), os.O_RDWR, 0600)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer cleanup.Close(f)
	return filelock.TryLock(f)
}

// AllowsRole checks every contributing attempt before resuming a child's unprojected private history. Single-report reads check only their pinned attempt.
func (s SubagentInfo) AllowsRole(scope protocol.TaskRoleScope) bool {
	return s.allHistoryOwners(scope.Allows)
}

func (s SubagentInfo) AllowsBackgroundResume(scope protocol.TaskRoleScope) bool {
	return s.allHistoryOwners(scope.AllowsApprovalUpgrade)
}

func (s SubagentInfo) allHistoryOwners(allowed func(protocol.RoleIdentity) bool) bool {
	if len(s.historyOwners) == 0 {
		return allowed(protocol.RoleIdentity{})
	}
	for owner := range s.historyOwners {
		if !allowed(owner) {
			return false
		}
	}
	return true
}

// CheckExecutionBinding is used only with canonical metadata. Reports remain
// separately readable even if this worker cannot reopen the private transcript.
func (s SubagentInfo) CheckExecutionBinding(binding string, refs []string, lowerBindings ...string) error {
	if s.executionBinding == "" {
		return fmt.Errorf("task has no saved worker binding; start a new task to continue from its published result")
	}
	if binding == "" {
		return fmt.Errorf("cannot verify current worker permissions; resume when the permission store is readable")
	}
	if (s.executionBinding != binding && !slices.Contains(lowerBindings, s.executionBinding)) || len(s.ResultInputs) != len(refs) {
		return fmt.Errorf("worker execution scope changed; start a new task to continue from its published result")
	}
	for _, ref := range s.ResultInputs {
		if !slices.Contains(refs, ref) {
			return fmt.Errorf("worker result inputs changed; start a new task to continue from its published result")
		}
	}
	return nil
}

// ListSubagents returns stable creation order. Corrupt tasks remain visible
// as unavailable rows instead of hiding every other task in the conversation.
func ListSubagents(parentID string) ([]SubagentInfo, error) {
	return listSubagents(parentID, true)
}

// ListSubagentsForAuthorization reads canonical attempt owners and reports
// together. The disposable observation cache cannot authorize model access.
func ListSubagentsForAuthorization(parentID string) ([]SubagentInfo, error) {
	return listSubagents(parentID, false)
}

func listSubagents(parentID string, useProjection bool) ([]SubagentInfo, error) {
	root, err := subagentRoot(parentID)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return []SubagentInfo{}, nil
	}
	if err != nil {
		return nil, err
	}
	infos := make([]SubagentInfo, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || validateSubagentID(entry.Name()) != nil {
			continue
		}
		info, err := readSubagentInfoSource(root, parentID, entry.Name(), useProjection)
		if errors.Is(err, os.ErrNotExist) {
			continue
		} // reserved but not yet committed
		if err != nil {
			info = SubagentInfo{ID: entry.Name(), ParentSessionID: parentID, Status: "unavailable", Error: err.Error()}
		}
		infos = append(infos, info)
	}
	sort.Slice(infos, func(i, j int) bool {
		if infos[i].CreatedAt != infos[j].CreatedAt {
			return infos[i].CreatedAt < infos[j].CreatedAt
		}
		return infos[i].ID < infos[j].ID
	})
	return infos, nil
}

// Read and validate one committed manifest for either a page or a usage total.
func observedAttempts(parentID, id string) ([]SubagentAttempt, error) {
	root, err := subagentRoot(parentID)
	if err != nil {
		return nil, err
	}
	if err := validateSubagentID(id); err != nil {
		return nil, err
	}
	meta, err := readTaskAttempts(root, parentID, id)
	if err != nil {
		return nil, err
	}
	current, err := observeOwnership(filepath.Join(root, id), SubagentInfo{Status: meta.Status})
	if err != nil {
		return nil, err
	}
	if last := meta.CurrentAttempt(); current.Status == "interrupted" && last != nil && last.Status == "running" {
		last.Status = "interrupted"
	}
	return meta.Attempts, nil
}

// SubagentUsage sums all executions without paging through display previews.
func SubagentUsage(parentID, id string) (protocol.BackgroundUsage, error) {
	attempts, err := observedAttempts(parentID, id)
	if err != nil {
		return protocol.BackgroundUsage{}, err
	}
	var total protocol.BackgroundUsage
	for i := range attempts {
		u := &attempts[i]
		total.TotalTokens += u.TotalTokens
		total.CacheHitTokens += u.CacheHitTokens
		total.CacheMissTokens += u.CacheMissTokens
		total.ToolUseCount += u.ToolUseCount
		total.DurationMs += u.DurationMs
	}
	return total, nil
}

// SubagentAttempts returns known attempts newest-page-last without loading
// the task's model context or transcript. Legacy runs are not reconstructed.
func SubagentAttempts(parentID, id string, before, limit int) (SubagentAttemptPage, error) {
	if before < 0 || limit < 1 || limit > 1000 {
		return SubagentAttemptPage{}, fmt.Errorf("invalid subagent attempt cursor or limit")
	}
	attempts, err := observedAttempts(parentID, id)
	if err != nil {
		return SubagentAttemptPage{}, err
	}
	// decodeSubagentHeader validates contiguous, one-based sequence numbers.
	end := len(attempts)
	if before > 0 {
		end = min(end, before-1)
	}
	first := max(0, end-limit)
	page := SubagentAttemptPage{Attempts: make([]SubagentAttempt, 0, end-first), Total: len(attempts), HasMore: first > 0}
	for _, attempt := range attempts[first:end] {
		attempt.Prompt = protocol.SubagentTextPreview(attempt.Prompt, 1024)
		attempt.Result = protocol.SubagentTextPreview(attempt.Result, 4096)
		page.Attempts = append(page.Attempts, attempt)
	}
	if len(page.Attempts) > 0 {
		page.Before, page.End = first+1, end
	}
	return page, nil
}

// SubagentHistory shows original assignments in place of model instructions.
// It reads only the committed prefix and never repairs history
// or writes an index while an executor may be appending to the transcript.
func SubagentHistory(parentID, id string, before, limit int) (HistoryPage, error) {
	return subagentHistory(context.Background(), parentID, id, before, limit, true)
}

func subagentHistory(ctx context.Context, parentID, id string, before, limit int, display bool) (HistoryPage, error) {
	if err := ctx.Err(); err != nil {
		return HistoryPage{}, err
	}
	if before < 0 || limit < 1 || limit > 1000 {
		return HistoryPage{}, fmt.Errorf("invalid history cursor or limit")
	}
	root, err := subagentRoot(parentID)
	if err != nil {
		return HistoryPage{}, err
	}
	if err := validateSubagentID(id); err != nil {
		return HistoryPage{}, err
	}
	d := filepath.Join(root, id)
	header, err := readSubagentHeader(filepath.Join(d, "session.json"), parentID, id)
	if err != nil {
		return HistoryPage{}, err
	}
	end := header.TranscriptSeq
	if before > 0 {
		end = min(end, before-1)
	}
	if end == 0 {
		zero := 0
		return HistoryPage{Total: header.TranscriptSeq, ToolsBefore: &zero}, nil
	}
	return header.historyPage(ctx, d, max(1, end-limit+1), end, display)
}

func (h *subagentHeader) historyPage(ctx context.Context, d string, first, end int, display bool) (HistoryPage, error) {
	f, err := utilfs.OpenRegularFile(filepath.Join(d, transcriptFileName))
	if err != nil {
		return HistoryPage{}, err
	}
	defer cleanup.Close(f)
	// An indexed anchor is already decoded. Only open a scanner for the
	// unindexed tail or for the records following that anchor.
	record, size, owner, anchorTools, indexed := seekSubagentHistory(f, d, first)
	toolsBefore := 0
	if indexed {
		if record.Seq < first {
			toolsBefore = anchorTools
		} else {
			toolsBefore = max(0, anchorTools-countDisplayToolCalls(&record.Message))
		}
	}
	var scanner *bufio.Scanner
	page := HistoryPage{Before: first, End: end, Total: h.TranscriptSeq}
	bytes := 0
	var sizes []int
	for sequence := max(1, record.Seq); sequence <= end; sequence++ {
		if err := ctx.Err(); err != nil {
			return HistoryPage{}, err
		}
		if record.Seq != sequence {
			if scanner == nil {
				scanner = transcriptScanner(f)
			}
			if !scanner.Scan() {
				if err := scanner.Err(); err != nil {
					return HistoryPage{}, err
				}
				return HistoryPage{}, fmt.Errorf("transcript watermark exceeds records")
			}
			record = transcriptRecord{}
			if err := json.Unmarshal(scanner.Bytes(), &record); err != nil || record.Seq != sequence {
				return HistoryPage{}, fmt.Errorf("invalid confirmed subagent record %d", sequence)
			}
			size = len(scanner.Bytes())
		}
		if sequence < first {
			owner = precedingToolOwner(owner, &record.Message)
			toolsBefore += countDisplayToolCalls(&record.Message)
			continue
		}
		if display && record.Message.IsPublicUserInput() {
			h.projectAssignment(sequence, &record.Message)
		}
		page.Messages = append(page.Messages, record.Message)
		bytes += size
		sizes = append(sizes, size)
		for bytes > HistoryPageBytes && len(page.Messages) > 1 {
			bytes -= sizes[0]
			sizes = sizes[1:]
			owner = precedingToolOwner(owner, &page.Messages[0])
			toolsBefore += countDisplayToolCalls(&page.Messages[0])
			page.Messages[0] = types.Message{}
			page.Messages = page.Messages[1:]
			page.Before++
		}
	}
	if len(page.Messages) > 0 && page.Messages[0].ContinuesToolBatch() && owner != nil {
		page.Messages = append([]types.Message{*owner}, page.Messages...)
		toolsBefore = max(0, toolsBefore-countDisplayToolCalls(owner))
	}
	page.ToolsBefore = &toolsBefore
	page.HasMore = page.Before > 1
	return page, nil
}

// Both records before the window and records removed by its byte limit
// can own a tool result at the beginning of the page.
func precedingToolOwner(owner, message *types.Message) *types.Message {
	if message.Role == "assistant" && len(message.ToolCalls) > 0 {
		header := message.ToolCallHeader()
		return &header
	}
	if message.ContinuesToolBatch() {
		return owner
	}
	return nil
}

// Interrupted tool replies can precede the public assignment. Recovery
// can reconstruct a range without a prompt after a metadata write failed.
func (h *subagentHeader) projectAssignment(sequence int, message *types.Message) {
	attempts := h.Subagent.Attempts
	i := sort.Search(len(attempts), func(i int) bool { return attempts[i].TranscriptStart > sequence })
	if i > 0 && sequence <= attempts[i-1].TranscriptEnd && attempts[i-1].Prompt != "" {
		message.Content = attempts[i-1].Prompt
	}
}

// A damaged optional index must produce the same page as a missing index.
// A stale one can still supply the nearest indexed predecessor. On success
// source is positioned immediately after that record.
func seekSubagentHistory(source *os.File, dir string, first int) (transcriptRecord, int, *types.Message, int, bool) {
	idx, err := utilfs.OpenRegularFile(filepath.Join(dir, "transcript.idx"))
	if err != nil {
		return transcriptRecord{}, 0, nil, 0, false
	}
	defer cleanup.Close(idx)
	meta, err := readHistoryMeta(idx)
	if err != nil || meta.count < 1 {
		return transcriptRecord{}, 0, nil, 0, false
	}
	identity, revision := historyFileTokens(source)
	if identity == 0 || meta.identity != identity {
		return transcriptRecord{}, 0, nil, 0, false
	}
	if meta.revision != revision {
		info, err := source.Stat()
		if err != nil || info.Size() <= meta.size {
			return transcriptRecord{}, 0, nil, 0, false
		}
	}
	anchor := min(int64(first), meta.count)
	entry, err := readHistoryEntry(idx, anchor)
	if err != nil {
		return transcriptRecord{}, 0, nil, 0, false
	}
	msg, err := readHistoryRecord(source, entry, anchor)
	if err != nil {
		return transcriptRecord{}, 0, nil, 0, false
	}
	var owner *types.Message
	if entry.owner > 0 && entry.owner < anchor {
		oe, err := readHistoryEntry(idx, entry.owner)
		if err != nil {
			return transcriptRecord{}, 0, nil, 0, false
		}
		msg, err := readHistoryRecord(source, oe, entry.owner)
		if err != nil || msg.Role != "assistant" || len(msg.ToolCalls) == 0 {
			return transcriptRecord{}, 0, nil, 0, false
		}
		header := msg.ToolCallHeader()
		owner = &header
	}
	if _, err := source.Seek(entry.offset+entry.length, 0); err != nil {
		return transcriptRecord{}, 0, nil, 0, false
	}
	// The on-disk length includes the newline, unlike scanner.Bytes().
	return transcriptRecord{Seq: int(anchor), Message: msg}, int(entry.length) - 1, owner, int(entry.tools), true
}

func readTaskAttempts(root, parentID, id string) (*SubagentMetadata, error) {
	h, err := readSubagentHeader(filepath.Join(root, id, "session.json"), parentID, id)
	return h.Subagent, err
}

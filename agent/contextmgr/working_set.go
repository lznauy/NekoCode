package contextmgr

import (
	"strings"

	"nekocode/agent/contextmgr/token"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

const (
	workingSetRecentBatches         = 4
	workingSetRecentHistoricalTools = 16
	workingSetPreviewBytes          = 1024
	workingSetMaxHysteresisTokens   = 32768
)

func isHistoricalToolStub(msg types.Message) bool {
	return msg.Role == "user" && msg.Source == types.MessageSourceRoleHistory &&
		strings.Contains(msg.Content, `"kind":"historical_tool"`)
}

// settledWorkingSetResults pairs results with calls in the same assistant
// exchange. Only complete, unambiguous batches contribute to the recent window.
func settledWorkingSetResults(history []types.Message) (names []string, batches []int) {
	names = make([]string, len(history))
	pending := make(map[string]string)
	for start := 0; start < len(history); start++ {
		message := &history[start]
		if message.Role != "assistant" || len(message.ToolCalls) == 0 {
			continue
		}
		clear(pending)
		for _, call := range message.ToolCalls {
			if call.ID != "" {
				pending[call.ID] = call.Function.Name
			}
		}
		valid := len(pending) == len(message.ToolCalls)
		end := start + 1
		for ; end < len(history) && history[end].ContinuesToolBatch(); end++ {
			result := &history[end]
			if result.Role != "tool" {
				continue
			}
			name, ok := pending[result.ToolCallID]
			if !ok {
				valid = false
				continue
			}
			names[end] = name
			delete(pending, result.ToolCallID)
		}
		if valid && len(pending) == 0 {
			batches = append(batches, start)
		} else {
			clear(names[start+1 : end])
		}
		start = end - 1
	}
	return names, batches
}

// checkpointWorkingSet shrinks already archived retrieval output only at a
// pressure checkpoint. Between checkpoints, history remains append-only for
// prefix caching. Transcript, call/result pairing, errors and recent batches
// are never discarded. This is not a semantic summary or a success verdict.
func (m *Manager) checkpointWorkingSet(deficit int) bool {
	return m.checkpointWorkingSetPlan(deficit, false)
}

// checkpointWorkingSetIfSufficient applies working-set shrinking only when the
// recoverable token savings are enough to cover deficit and avoid a summary
// model call. Otherwise history stays untouched so a cache-preserving summary
// keeps its warm KV prefix intact.
func (m *Manager) checkpointWorkingSetIfSufficient(deficit int) bool {
	return m.checkpointWorkingSetPlan(deficit, true)
}

func (m *Manager) checkpointWorkingSetPlan(deficit int, requireFull bool) bool {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	if deficit <= 0 {
		return false
	}
	history := m.state.ctx.Messages
	names, batches := settledWorkingSetResults(history)
	cutoff := 0
	if m.state.outputStore != nil && len(batches) > workingSetRecentBatches {
		cutoff = batches[len(batches)-workingSetRecentBatches]
	}
	var historicalToolIndices []int
	for i := range history {
		if isHistoricalToolStub(history[i]) {
			historicalToolIndices = append(historicalToolIndices, i)
		}
	}
	var pruneHistorical []int
	if len(historicalToolIndices) > workingSetRecentHistoricalTools {
		pruneHistorical = historicalToolIndices[:len(historicalToolIndices)-workingSetRecentHistoricalTools]
	}
	if cutoff == 0 && len(pruneHistorical) == 0 {
		return false
	}
	type plannedEdit struct {
		index   int
		next    string
		archive bool // true when an unarchived shell result should be persisted at commit time
	}
	var edits []plannedEdit
	saved := 0
	for _, idx := range pruneHistorical {
		saved += token.EstimateString(history[idx].Role) + token.EstimateString(history[idx].Content)
	}
	// Once a working-set checkpoint mutates history[:cutoff], the provider KV
	// prefix cache is already invalidated from the earliest mutated message
	// onward. Shrink all eligible old retrieval previews in a single batch so
	// subsequent turns stay append-only instead of busting the cache every turn.
	for i := range history[:cutoff] {
		switch names[i] {
		case "read", "grep", "glob", "tree", "list", "shell":
		default:
			continue
		}
		msg := &history[i]
		if msg.Role != "tool" || msg.IsError || msg.Source != "" || msg.DeferredContent != "" || len(msg.Images) > 0 || msg.SkillName != "" {
			continue
		}
		if msg.ToolOutput.Incomplete || len(msg.Content) <= 2*workingSetPreviewBytes {
			continue
		}
		if msg.ToolOutput.Path == "" {
			if names[i] != "shell" {
				continue
			}
			// Estimate savings in memory; persist to OutputStore only on commit
			// so an aborted requireFull plan never leaves orphan files on disk.
			preview := core.LimitOutput(msg.Content, workingSetPreviewBytes)
			delta := token.EstimateString(msg.Content) - token.EstimateString(preview)
			if delta <= 0 {
				continue
			}
			saved += delta
			edits = append(edits, plannedEdit{index: i, archive: true})
			continue
		}
		header := core.ArtifactHeader(msg.ToolOutput)
		body := strings.TrimPrefix(msg.Content, header)
		output, err := m.state.outputStore.BoundOutput(core.ToolOutput{Text: body, Artifact: msg.ToolOutput}, workingSetPreviewBytes)
		if err != nil {
			continue
		}
		next := output.Render()
		if len(next) >= len(msg.Content) {
			continue
		}
		saved += token.EstimateString(msg.Content) - token.EstimateString(next)
		edits = append(edits, plannedEdit{index: i, next: next})
	}
	minTarget := deficit
	if requireFull {
		if window := token.EffectiveWindow(m.state.contextWindow); window > 0 {
			minTarget = max(deficit, min(window/20, workingSetMaxHysteresisTokens))
		}
	}
	if (len(edits) == 0 && len(pruneHistorical) == 0) || (requireFull && saved < minTarget) {
		return false
	}
	applied := 0
	actualSaved := 0
	for _, edit := range edits {
		msg := &history[edit.index]
		if edit.archive {
			output, err := m.state.outputStore.BoundOutput(core.ToolOutput{Text: msg.Content}, workingSetPreviewBytes)
			if err != nil {
				continue
			}
			next := output.Render()
			if len(next) >= len(msg.Content) {
				continue
			}
			actualSaved += token.EstimateString(msg.Content) - token.EstimateString(next)
			msg.ToolOutput = output.Artifact
			msg.Content = next
			msg.ReadID = ""
			applied++
			continue
		}
		actualSaved += token.EstimateString(msg.Content) - token.EstimateString(edit.next)
		msg.Content = edit.next
		// A shortened preview cannot authorize edits to the original source file.
		msg.ReadID = ""
		applied++
	}
	if len(pruneHistorical) > 0 {
		drop := make(map[int]struct{}, len(pruneHistorical))
		for _, idx := range pruneHistorical {
			drop[idx] = struct{}{}
			actualSaved += token.EstimateString(history[idx].Role) + token.EstimateString(history[idx].Content)
			applied++
		}
		kept := history[:0]
		for i, msg := range history {
			if _, ok := drop[i]; !ok {
				kept = append(kept, msg)
			}
		}
		clear(history[len(kept):])
		m.state.ctx.Messages = kept
	}
	if applied == 0 {
		return false
	}
	m.state.revision++
	// Only tool content changed. Subtract the same token savings from the
	// provider estimate and keep the new local estimate as a floor.
	m.state.tracker.RecordPrompt(max(m.totalTokenEstimate(), m.state.tracker.PromptEstimate()-actualSaved))
	return true
}

// UnansweredToolRequest returns the public request immediately preceding a
// tail of settled tool batches. Never cross role, run or controller boundaries.
// Results may arrive out of order within their own batch.
func UnansweredToolRequest(history []types.Message) (string, bool) {
	start, ok := UnansweredToolRequestIndex(history)
	if !ok {
		return "", false
	}
	return history[start].Content, true
}

// UnansweredToolRequestIndex identifies the start of one validated turn,
// allowing callers to examine earlier turns without scanning the same tail.
func UnansweredToolRequestIndex(history []types.Message) (int, bool) {
	if len(history) == 0 || history[len(history)-1].Role != "tool" {
		return 0, false
	}
	start := len(history) - 2
	for start >= 0 && !history[start].IsPublicUserInput() {
		start--
	}
	if start < 0 {
		return 0, false
	}
	request := &history[start]
	tail := history[start+1:]
	if strings.TrimSpace(request.Content) == "" {
		return 0, false
	}
	names, batches := settledWorkingSetResults(tail)
	for i := range tail {
		m := &tail[i]
		if m.Actor != request.Actor {
			return 0, false
		}
		// Every message must be a settled batch opener or its named result.
		if len(batches) > 0 && i == batches[0] {
			batches = batches[1:]
			continue
		}
		if names[i] == "" || m.Source == core.DeferredOutputSource || m.DeferredContent != "" {
			return 0, false
		}
	}
	return start, true
}

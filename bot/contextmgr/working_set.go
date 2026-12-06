package contextmgr

import (
	"strings"

	"nekocode/bot/extension/tool/runtime/core"
	"nekocode/bot/provider/types"
)

const (
	workingSetRecentBatches = 4
	workingSetHighBytes     = 4 * core.MaxOutputBytes
	workingSetLowBytes      = 2 * core.MaxOutputBytes
	workingSetPreviewBytes  = 1024
)

// settledWorkingSetResults pairs results with calls in the same assistant
// exchange. Only complete, unambiguous batches contribute to the recent window.
func settledWorkingSetResults(history []types.Message) (names map[int]string, batches []int) {
	names = make(map[int]string)
	pending := make(map[string]string)
	for start := 0; start < len(history); start++ {
		message := history[start]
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
			result := history[end]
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
			for index := start + 1; index < end; index++ {
				delete(names, index)
			}
		}
		start = end - 1
	}
	return names, batches
}

// checkpointWorkingSet shrinks already archived retrieval output only at a
// pressure checkpoint. Between checkpoints, history remains append-only for
// prefix caching. Transcript, call/result pairing, errors and recent batches
// are never discarded. This is not a semantic summary or a success verdict.
func (m *Manager) checkpointWorkingSet() (changed bool) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	if m.state.outputStore == nil {
		return
	}
	history := m.state.ctx.Messages
	names, batches := settledWorkingSetResults(history)
	if len(batches) <= workingSetRecentBatches {
		return
	}
	cutoff := batches[len(batches)-workingSetRecentBatches]
	candidates := make([]int, 0)
	size := 0
	for i, msg := range history {
		if i >= cutoff {
			break
		}
		switch names[i] {
		case "read", "grep", "glob", "tree", "list":
		default:
			continue
		}
		if msg.Role != "tool" || msg.IsError || msg.Source != "" || msg.DeferredContent != "" || len(msg.Images) > 0 || msg.SkillName != "" {
			continue
		}
		if msg.ToolOutput.Path == "" || msg.ToolOutput.Incomplete || len(msg.Content) <= 2*workingSetPreviewBytes {
			continue
		}
		if m.state.outputStore.CheckArtifact(msg.ToolOutput) != nil {
			continue
		}
		candidates = append(candidates, i)
		size += len(msg.Content)
	}
	if size <= workingSetHighBytes {
		return
	}
	// Preserve known provider framing/tokenization overhead while removing only
	// the locally estimated cost of content actually narrowed below.
	calibration := max(0, m.state.tracker.PromptEstimate()-m.totalTokenEstimate())
	for _, i := range candidates {
		if size <= workingSetLowBytes {
			break
		}
		msg := &m.state.ctx.Messages[i]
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
		size -= len(msg.Content) - len(next)
		msg.Content = next
		// A shortened preview cannot authorize edits to the original source file.
		msg.ReadID = ""
		changed = true
	}
	if changed {
		m.state.revision++
		m.state.tracker.RecordPrompt(m.totalTokenEstimate() + calibration)
	}
	return changed
}

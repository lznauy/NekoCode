package contextmgr

import (
	"slices"
	"strings"
	"unicode/utf8"

	"nekocode/agent/contextmgr/token"
	logger "nekocode/internal/logging"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools/core"
)

type ToolResultMsg struct {
	Message         types.Message
	ToolName        string
	AllowOutputFile func(string) error
}

func (m *Manager) Add(role, content string, source ...string) {
	s := ""
	if role == "user" {
		s = "user"
	}
	if len(source) > 0 {
		s = source[0]
	}
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.addMessageLocked(types.Message{Role: role, Content: content, Source: s})
}

// AddReview records the host's plan identity independently of the model-facing notice.
func (m *Manager) AddReview(planID, content string) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.addMessageLocked(types.Message{Role: "user", Content: content, Source: types.MessageSourceRuntimeEvent, ReviewPlanID: planID})
}

// AddSteering records accepted input and the tool-readable attachments selected by its user.
func (m *Manager) AddSteering(content string, toolImagePaths []string) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.addMessageLocked(types.Message{Role: "user", Content: content, Source: "user", ToolImagePaths: slices.Clone(toolImagePaths)})
}

// AddTaskUpdate atomically records user text and its task-local receipt.
// Receipts survive compaction and restore; duplicate deliveries add no message.
func (m *Manager) AddTaskUpdate(sequence uint64, text string) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	if sequence == 0 || sequence <= m.state.taskUpdateSequence {
		return
	}
	m.addMessageLocked(types.Message{Role: "user", Content: text, TaskUpdateSequence: sequence})
	m.state.taskUpdateSequence = sequence
}

func (m *Manager) addMessageLocked(message types.Message) {
	message.Actor = m.state.actor
	m.state.ctx.Messages = append(m.state.ctx.Messages, message)
	m.state.transcript = append(m.state.transcript, message)
	if message.Role == "assistant" {
		m.state.lastAssistantSequence = m.state.transcriptBase + len(m.state.transcript)
	}
	m.state.tracker.AddNew(len(message.Role) + len(message.Content))
	m.state.revision++
}

// AddUser appends a user message carrying native image attachments. The
// images ride on the message (and persist with the session). Text is charged
// as characters (AddNew applies the chars→tokens conversion) while image
// estimates are already token counts and must bypass that conversion —
// mixing them would undercharge images by 4x and delay compaction until the
// request overflows. Image tokens are charged only while the active model
// actually receives image input, so switching models re-prices history
// correctly.
func (m *Manager) AddUser(content string, images []types.MessageImage) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	message := types.Message{Role: "user", Content: content, Source: "user", Actor: m.state.actor, Images: slices.Clone(images)}
	m.state.ctx.Messages = append(m.state.ctx.Messages, message)
	m.state.transcript = append(m.state.transcript, message)
	m.state.tracker.AddNew(len("user") + len(content))
	if m.state.vision {
		imageTokens := 0
		for _, image := range images {
			imageTokens += token.EstimateImageTokens(image)
		}
		if imageTokens > 0 {
			m.state.tracker.AddEstimated(imageTokens)
		}
	}
	m.state.revision++
}

// AddAssistant persists the complete assistant message while charging only the
// reasoning that the active model contract will replay on its next request.
func (m *Manager) AddAssistant(message types.Message) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	message = message.Clone()
	message.Role = "assistant"
	message.Actor = m.state.actor
	m.state.ctx.Messages = append(m.state.ctx.Messages, message)
	m.state.transcript = append(m.state.transcript, message)
	m.state.lastAssistantSequence = m.state.transcriptBase + len(m.state.transcript)
	m.state.tracker.AddEstimated(token.EstimateModelTokens([]types.Message{message}, m.state.reasoning, m.state.vision))
	m.state.revision++
}

func (m *Manager) AddToolResultsBatch(results []ToolResultMsg) {
	if len(results) == 0 {
		return
	}
	m.state.mu.Lock()
	var loadedSkills []string
	defer func() {
		m.state.mu.Unlock()
		m.recordSkillsLoaded(loadedSkills)
	}()
	// Share half the remaining space after reserving metadata and compaction.
	window := token.EffectiveWindow(m.state.contextWindow)
	remaining := (window - m.estimatedTokens() - window/10) / 2
	for i := range results {
		remaining -= token.EstimateString(results[i].Message.ToolCallID) + 8
	}
	for i := range results {
		r := &results[i]
		left := len(results) - i
		maxBytes := core.ToolOutputBudget(r.ToolName)
		limit := min(maxBytes, max(0, remaining)/left)
		// worktree_diff and skill already enforce their own budgets; avoid slicing
		// across sibling tool calls when the turn budget can hold them intact.
		if (r.ToolName == "worktree_diff" || r.ToolName == "skill") && !r.Message.IsError {
			reserve := (left - 1) * 512
			limit = min(maxBytes, max(limit, remaining-reserve))
		}
		msg := types.Message{Role: "tool", Actor: m.state.actor, ToolCallID: r.Message.ToolCallID, IsError: r.Message.IsError}
		if msg.ToolCallID == "" {
			msg.Role = "user"
		} else if !msg.IsError && (r.ToolName == "read" || r.ToolName == "write" || r.ToolName == "edit") {
			msg.ReadID = r.Message.ReadID
		}
		original := r.deliver(m.state.outputStore, limit, &msg)
		if r.ToolName == "skill" {
			msg.SkillName = r.Message.SkillName
			msg.SkillDelivery = r.skillDelivery(&msg, original, m.state.transcriptBase+len(m.state.transcript)+1)
			if msg.SkillName != "" && msg.SkillDelivery.State == types.SkillReady {
				loadedSkills = append(loadedSkills, msg.SkillName)
			}
		}
		remaining -= len(msg.Content)
		m.state.ctx.Messages = append(m.state.ctx.Messages, msg)
		m.state.transcript = append(m.state.transcript, r.transcript(msg, original))
		m.state.tracker.AddNew(len(msg.Role) + len(msg.Content) + len(msg.ToolCallID))
	}
	m.state.revision++
}

// deliver selects a preview or deferred result before asking for file access.
// A failed grant is final for this delivery, regardless of the context budget.
func (r *ToolResultMsg) deliver(store *core.OutputStore, limit int, msg *types.Message) string {
	output := core.ToolOutput{Text: r.Message.Content, Artifact: r.Message.ToolOutput}
	original := output.Render()
	if len(original) <= limit {
		msg.Content, msg.ToolOutput = original, output.Artifact
		return original
	}
	deferred := true
	if limit >= 512 && r.ToolName != "skill" {
		if bounded, err := store.BoundOutput(output, limit); err == nil {
			// Reuse the artifact even if the manifest reference cannot fit.
			output.Artifact = bounded.Artifact
			if preview := r.preview(bounded); len(preview) <= limit {
				msg.Content, msg.ToolOutput = preview, bounded.Artifact
				deferred = false
			}
		}
	}
	var err error
	if deferred {
		err = r.deferOutput(store, output, original, msg)
	}
	if err == nil {
		err = store.AuthorizeDelivery(r.Message.ToolOutput, msg.ToolOutput, r.AllowOutputFile)
	}
	if err != nil {
		msg.Source, msg.Content = core.DeferredOutputSource, core.DeferredOutput+"\nFull result could not be saved."
		msg.DeferredContent = ""
		msg.ToolOutput = protocol.ToolOutputArtifact{}
	}
	return original
}

// A successful batch needs a complete JSON object even after deferred
// delivery. The artifact already contains the full ordered manifest.
func (r *ToolResultMsg) preview(bounded core.ToolOutput) string {
	if r.ToolName == "task_batch" && !r.Message.IsError && bounded.Artifact.Path != "" {
		bounded.Text = `{"batch_reply_in_artifact":true}`
	}
	return bounded.Render()
}

// Preserve the actual bounded delivery, including errors and capture status,
// so recovery never reconstructs the message from the raw artifact.
func (r *ToolResultMsg) deferOutput(store *core.OutputStore, output core.ToolOutput, original string, msg *types.Message) error {
	var err error
	msg.DeferredContent = original
	maxBytes := core.ToolOutputBudget(r.ToolName)
	if len(original) > maxBytes {
		output, err = store.BoundOutput(output, maxBytes)
		if err != nil {
			return err
		}
		msg.DeferredContent = r.preview(output)
	}
	if output.Artifact.Path == "" {
		output.Artifact.Path, err = store.PreserveOutput(output.Text)
		if err != nil {
			return err
		}
	}
	msg.ToolOutput, msg.Source = output.Artifact, core.DeferredOutputSource
	msg.Content = core.DeferredOutput + "\nFull result: " + output.Artifact.Path
	if output.Artifact.SavedRecord {
		msg.Content = core.DeferredOutput + "\n" + strings.TrimSpace(core.ArtifactHeader(output.Artifact))
	}
	return nil
}

func (r *ToolResultMsg) transcript(msg types.Message, original string) types.Message {
	msg.ToolEvidence, msg.NonExecution = r.Message.ToolEvidence, r.Message.NonExecution
	if msg.ToolEvidence.Schema == 1 && len(msg.ToolEvidence.Executions) > 0 {
		msg.ToolEvidence = msg.ToolEvidence.Clone()
		msg.ToolEvidence.VisibleHash = core.EvidenceHash([]byte(msg.Content))
		switch {
		case msg.Source == core.DeferredOutputSource:
			msg.ToolEvidence.Admission = "deferred"
		case msg.Content != original:
			msg.ToolEvidence.Admission = "budgeted"
		default:
			msg.ToolEvidence.Admission = "ready"
		}
	}
	msg.ReadID, msg.Source, msg.DeferredContent = "", "", ""
	if msg.Role == "user" {
		msg.Source = types.MessageSourceRuntimeEvent
	}
	msg.Content = capTranscriptContent(original)
	return msg
}

// transcriptContentLimit bounds a single transcript record. It sits far above
// the active-context budget (so the transcript stays a faithful record) and
// far below the reader's 32 MiB limit even after JSON escaping.
const transcriptContentLimit = 4 << 20

func capTranscriptContent(content string) string {
	if len(content) <= transcriptContentLimit {
		return content
	}
	end := transcriptContentLimit
	// Back off so the cut never lands inside a multi-byte rune: invalid UTF-8
	// would be mangled into U+FFFD when the transcript is re-serialized. The
	// cut is clean when the first excluded byte starts a new rune.
	for end > 0 && !utf8.RuneStart(content[end]) {
		end--
	}
	truncated := content[:end]
	if idx := strings.LastIndexByte(truncated, '\n'); idx > 0 {
		truncated = truncated[:idx]
	}
	logger.Log("transcript: capped tool result from %d to %d bytes", len(content), len(truncated))
	return truncated + "\n... [transcript record capped at 4 MiB]"
}

// Reset clears both active history and its compaction archive.
func (m *Manager) Reset() {
	m.todoWriteMu.Lock()
	defer m.todoWriteMu.Unlock()
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.clearLocked()
	m.state.ctx.Archive = ""
	m.state.ctx.CompactionBlob = ""
	m.state.ctx.UserRequests = nil
	m.state.transcript = nil
	m.state.transcriptBase = 0
	m.state.mixedRoles = false
	m.state.roleTodos = nil
	m.state.actor.RunID = ""
	m.state.lastAssistantSequence = 0
	m.state.transcriptLazy = false
	m.state.ctx.Hints = ""
	m.state.runtimePolicy = ""
	m.state.tracker.Restore(token.State{})
	m.state.prefix.Reset()
	m.resetRuntimeContextLocked()
	m.state.compactCount = 0
	m.state.trimCount = 0
	m.state.taskUpdateSequence = 0
	m.state.revision++
}

func (m *Manager) TruncateTo(n int) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	if n < 0 {
		n = 0
	}
	if n < len(m.state.ctx.Messages) {
		logger.Log("truncate_to: dropped %d messages (kept %d, was %d)", len(m.state.ctx.Messages)-n, n, len(m.state.ctx.Messages))
		m.state.ctx.Messages = m.state.ctx.Messages[:n]
		m.state.revision++
		m.state.tracker.RecordPrompt(m.totalTokenEstimate())
		m.restoreRuntimeContextLocked()
	}
}

func (m *Manager) RemoveMessages(startIdx, endIdx int) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	m.removeMessagesLocked(startIdx, endIdx)
}

func (m *Manager) removeMessagesLocked(startIdx, endIdx int) {
	if startIdx < 0 || endIdx >= len(m.state.ctx.Messages) || startIdx > endIdx {
		return
	}
	n := endIdx - startIdx + 1
	m.state.ctx.Messages = append(m.state.ctx.Messages[:startIdx], m.state.ctx.Messages[endIdx+1:]...)
	m.state.revision++
	m.state.tracker.RecordPrompt(m.totalTokenEstimate())
	m.restoreRuntimeContextLocked()
	logger.Log("remove_messages: dropped %d messages [%d:%d] (total now %d)", n, startIdx, endIdx, len(m.state.ctx.Messages))
}

func (m *Manager) clearLocked() {
	m.state.ctx.Messages = make([]types.Message, 0)
	m.state.ctx.TodoItems = nil
	m.state.ctx.TodoGroup = ""
	m.state.ctx.TodoPlans = nil
	m.state.ctx.SequentialPlans = nil
}

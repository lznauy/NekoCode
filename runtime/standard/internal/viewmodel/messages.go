package viewmodel

import (
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"maps"
	"os"
	"path/filepath"
	"strings"

	_ "golang.org/x/image/webp"

	"nekocode/internal/fs"
	textutil "nekocode/internal/text"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/runtime/api"
	"nekocode/tools/core"
)

// Transcript walks the current session from its durable prefix through its
// pending tail. A read error invalidates even an already filled page.
type Transcript func(visit func(types.Message) error) error

// Messages replays individual statements and results for append-only clients,
// or groups them into assistant turns for the session view.
func (read Transcript) Messages(replay bool) ([]api.DisplayMessage, error) {
	p := messageProjection{limit: -1, replay: replay}
	if err := read(p.add); err != nil {
		return nil, err
	}
	p.finishTurn()
	return p.out, nil
}

// Page counts visible groups but only materializes the requested page.
// Off-page terminal output and image dimensions are never decoded.
func (read Transcript) Page(offset, limit int) (api.SessionMessagePage, error) {
	const invalid = "offset must be within history; limit must be 1..1000"
	if offset < 0 || limit < 1 || limit > 1000 {
		return api.SessionMessagePage{}, errors.New(invalid)
	}
	p := messageProjection{offset: offset, limit: limit}
	if err := read(p.add); err != nil {
		return api.SessionMessagePage{}, err
	}
	p.finishTurn()
	if offset > p.total {
		return api.SessionMessagePage{}, errors.New(invalid)
	}
	if p.total > 0 && p.out == nil {
		p.out = []api.DisplayMessage{}
	}
	next := offset + len(p.out)
	return api.SessionMessagePage{Messages: p.out, NextOffset: next, HasMore: next < p.total, Total: p.total}, nil
}

// DisplayMessagesWindow preserves raw positions even when the first tool
// batch has a synthetic assistant header prepended by the history reader.
func DisplayMessagesWindow(messages []types.Message, end int) []api.DisplayMessage {
	base := end - len(messages)
	p := messageProjection{limit: -1, base: &base}
	for i := range messages {
		_ = p.add(messages[i])
	}
	p.finishTurn()
	return p.out
}

type messageProjection struct {
	offset, limit, total int
	position             int
	base                 *int
	replay               bool
	out                  []api.DisplayMessage
	turn                 assistantTurn
	// Scratch storage belongs to this read and is cleared between batches.
	calls map[string]types.FunctionCall
	parts []string
}

type assistantTurn struct {
	end        int
	actor      types.MessageActor
	inBatch    bool
	visible    bool
	blocks     []api.DisplayBlock
	images     []api.ImageRef
	seenImages map[string]bool
	tasks      map[taskIdentity]protocol.TaskObservation
}

func (p *messageProjection) selected() bool {
	return p.total >= p.offset && (p.limit < 0 || len(p.out) < p.limit)
}

// Count every visible message, but build only those inside the requested page.
func (p *messageProjection) nextVisible(end int) *api.DisplayMessage {
	selected := p.selected()
	p.total++
	if !selected {
		return nil
	}
	p.out = append(p.out, api.DisplayMessage{})
	msg := &p.out[len(p.out)-1]
	if p.base != nil {
		msg.Sequence = *p.base + end
	}
	return msg
}

func (p *messageProjection) add(m types.Message) error {
	p.position++
	t := &p.turn
	if t.end != 0 {
		if t.inBatch && m.ContinuesToolBatch() {
			// Hidden events between tool results belong to the same batch.
			// Trailing events still separate two assistant turns.
			if m.IsToolResultForRun(t.actor.RunID) {
				t.end = p.position
				p.tool(&m, p.calls[m.ToolCallID])
			}
			return nil
		}
		if m.Role != "assistant" || t.actor != m.Actor || t.end != p.position-1 {
			p.finishTurn()
		}
	}
	switch m.Role {
	case "assistant":
		p.assistant(&m)
	case "user", "system":
		if isInternalMessage(m) {
			return nil
		}
		if msg := p.nextVisible(p.position); msg != nil {
			msg.Role, msg.Content = m.Role, m.Content
			if m.Role == "user" {
				msg.Content = protocol.VisibleInputText(m.Content)
				if p.replay {
					msg.Images = replayImages(m)
				}
			}
		}
	}
	return nil
}

func replayImages(m types.Message) []api.ImageRef {
	var refs []api.ImageRef
	for _, img := range m.Images {
		refs = append(refs, api.ImageRef{Path: img.Path, Width: img.Width, Height: img.Height})
	}
	for _, path := range m.ToolImagePaths {
		refs = append(refs, api.ImageRef{Path: path})
	}
	return refs
}

func (p *messageProjection) assistant(m *types.Message) {
	t := &p.turn
	t.actor, t.end = m.Actor, p.position
	// Call IDs are scoped to a single assistant batch.
	t.inBatch = len(m.ToolCalls) > 0
	clear(p.calls)
	if t.inBatch {
		if p.calls == nil {
			p.calls = make(map[string]types.FunctionCall, len(m.ToolCalls))
		}
		for _, call := range m.ToolCalls {
			if call.ID != "" {
				p.calls[call.ID] = call.Function
			}
		}
		if !p.replay {
			return
		}
	}
	if content := m.PublicAssistantText(); strings.TrimSpace(content) != "" {
		t.visible = true
		if p.selected() {
			p.parts = append(p.parts, content)
		}
		if p.replay {
			p.emitAssistant()
		}
	}
}

func (p *messageProjection) tool(result *types.Message, call types.FunctionCall) {
	t := &p.turn
	if !p.selected() {
		if !t.visible {
			t.visible = call.Name == "task" || displayToolOutput(call.Name, result.IsError) ||
				isImageTool(call.Name) && len(appendImageRefs(nil, map[string]bool{}, result.Content, false)) > 0
		}
		return
	}
	if call.Name == "task" {
		t.recordTask(*result, call.Arguments)
	}
	if isImageTool(call.Name) && t.seenImages == nil {
		t.seenImages = make(map[string]bool)
	}
	t.blocks, t.images = appendDisplayToolResult(t.blocks, t.images, t.seenImages, call.Name, call.Arguments, *result)
	if p.replay && (len(t.blocks) > 0 || len(t.images) > 0) {
		p.emitAssistant()
	}
}

func (p *messageProjection) emitAssistant() {
	t := &p.turn
	if msg := p.nextVisible(t.end); msg != nil {
		msg.Role, msg.RoleID = "assistant", textutil.NormalizeTerminalOutput(t.actor.ID)
		msg.Content = strings.Join(p.parts, "\n\n")
		msg.Blocks, msg.Images = t.blocks, t.images
	}
	clear(p.parts)
	p.parts = p.parts[:0]
	t.visible = false
	t.blocks, t.images, t.seenImages = nil, nil, nil
}

func (p *messageProjection) finishTurn() {
	t := &p.turn
	if t.end == 0 {
		return
	}
	if len(t.tasks) != 0 {
		t.blocks = append(t.blocks, api.DisplayBlock{Summary: true, ToolName: "子任务", Content: api.TaskCounts(maps.Values(t.tasks))})
	}
	if t.visible || len(t.blocks) > 0 || len(t.images) > 0 {
		p.emitAssistant()
	}
	*t = assistantTurn{}
}

type taskIdentity struct {
	childID     string
	resultIndex int // distinct attempts that never acquired a child ID
}

// Only records predating task observations use the original tool headers.
// Free-form text and a requested resume ID cannot establish a successful run.
func savedTask(result types.Message) protocol.TaskObservation {
	if child := result.ToolEvidence.Task; child != (protocol.TaskObservation{}) {
		return child
	}
	child := protocol.TaskObservation{Status: "unknown"}
	if result.NonExecution.Stage != "" {
		child.Status = "not_started"
		return child
	}
	body, partial := strings.CutPrefix(result.Content, protocol.PartialTaskHeader)
	if partial {
		child.Status = "partial"
	} else if result.IsError {
		child.Status = "failed"
		return child
	}
	line, _, newline := strings.Cut(body, "\n")
	id, prefix := strings.CutPrefix(line, protocol.TaskIDPrefix)
	id, suffix := strings.CutSuffix(id, "]")
	if !newline || !prefix || !suffix || id == "" || strings.ContainsRune(id, ']') {
		return child
	}
	child.ID = id
	if !partial {
		child.Status = "completed"
	}
	return child
}

func (t *assistantTurn) recordTask(result types.Message, callArgs string) {
	child := savedTask(result)
	key := taskIdentity{childID: child.ID}
	if child.ID == "" {
		key.resultIndex = t.end
	}
	if t.tasks == nil {
		t.tasks = make(map[taskIdentity]protocol.TaskObservation)
	}
	t.tasks[key] = api.LatestTask(t.tasks[key], child)
	if detail := api.TaskResultBlock(child, result.ToolCallID, result.Content, result.IsError); detail.IsError {
		detail.Args = taskDetailLabel(callArgs, child)
		detail.Content = textutil.NormalizeTerminalOutput(detail.Content)
		t.blocks = append(t.blocks, detail)
	}
}

func taskDetailLabel(callArgs string, child protocol.TaskObservation) string {
	var parsed struct {
		Title string `json:"title"`
	}
	if callArgs != "" {
		_ = json.Unmarshal([]byte(callArgs), &parsed)
	}
	title := strings.Join(strings.Fields(textutil.NormalizeTerminalOutput(parsed.Title)), " ")
	var parts []string
	if title != "" {
		parts = append(parts, title)
	}
	if child.AttemptSeq > 1 {
		parts = append(parts, fmt.Sprintf("第 %d 轮", child.AttemptSeq))
	}
	return strings.Join(parts, " · ")
}

func displayToolOutput(name string, failed bool) bool {
	// Tasks have their own summary. Interactive tools are displayed by their dialogs.
	switch name {
	case "", "task", "todo_create", "todo_update", "todo_write", "question":
		return false
	}
	return failed || api.RetainsToolOutput(name)
}

func appendDisplayToolResult(blocks []api.DisplayBlock, images []api.ImageRef, seenImages map[string]bool, name, args string, msg types.Message) ([]api.DisplayBlock, []api.ImageRef) {
	if displayToolOutput(name, msg.IsError) {
		text := msg.Content
		if name == "shell" {
			text = ToolResultBody(msg)
		}
		if name == "task_batch" && msg.ToolOutput.Path != "" {
			header := core.ArtifactHeader(msg.ToolOutput)
			if !strings.HasPrefix(text, header) {
				text = header + text
			}
		}
		var errKind string
		if n := len(msg.ToolEvidence.Executions); n > 0 {
			last := msg.ToolEvidence.Executions[n-1]
			errKind = last.ErrorKind
			if errKind == "" && last.Status == "blocked" {
				errKind = "permission"
			}
		}
		if errKind == "" && msg.NonExecution.Outcome == "blocked" && msg.NonExecution.Stage == "permission" {
			errKind = "permission"
		}
		blocks = append(blocks, api.DisplayBlock{
			ToolName: name, CallID: msg.ToolCallID,
			Args:        args,
			Content:     textutil.NormalizeTerminalOutput(text),
			IsError:     msg.IsError,
			ErrorKind:   errKind,
			FileChanged: msg.ToolEvidence.FileChanged,
		})
	}
	if isImageTool(name) {
		images = appendImageRefs(images, seenImages, msg.Content, true)
	}
	return blocks, images
}

// ToolResultBody removes only the header for the artifact recorded with this result.
func ToolResultBody(msg types.Message) string {
	if msg.ToolOutput.Path == "" {
		return msg.Content
	}
	return strings.TrimPrefix(msg.Content, core.ArtifactHeader(msg.ToolOutput))
}

func isImageTool(name string) bool {
	return name == "image_gen"
}

func appendImageRefs(refs []api.ImageRef, seen map[string]bool, output string, dimensions bool) []api.ImageRef {
	for line := range strings.SplitSeq(output, "\n") {
		path := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "=>"))
		if strings.Contains(path, "://") {
			continue
		}
		switch strings.ToLower(filepath.Ext(path)) {
		case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		default:
			continue
		}
		abs, err := filepath.Abs(path)
		if err != nil || seen[abs] {
			continue
		}
		info, err := os.Stat(abs)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		ref := api.ImageRef{Path: abs}
		if dimensions {
			if dims := readImageDims(abs); dims != nil {
				ref.Width, ref.Height = dims[0], dims[1]
			}
		}
		seen[abs] = true
		refs = append(refs, ref)
	}
	return refs
}

func isInternalMessage(msg types.Message) bool {
	if msg.Role == "user" {
		return !msg.IsConversationUser()
	}
	switch msg.Source {
	case types.MessageSourceHint, types.MessageSourceRuntimeEvent, types.MessageSourceRuntimeContext,
		types.MessageSourceContextData, types.MessageSourceSkillWorkflow, types.MessageSourceVolatileTail:
		return true
	}
	return false
}

func readImageDims(path string) []int {
	f, err := fs.OpenRegularFile(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return nil
	}
	return []int{cfg.Width, cfg.Height}
}

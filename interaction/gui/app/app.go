// Package app adapts runtime.Runtime to the Wails binding surface.
// Runtime events are projected to Wails events consumed by the frontend.
//
// 事件协议 (Run-form):
//
//	agent:delta         { id, delta, done }                   — 流式文本增量
//	agent:reasoning     { delta, done }                       — reasoning 增量
//	agent:phase         { phase }                             — Agent phase 变化
//	agent:tool_start    { id, toolName, args, preview }       — 工具开始 (含 _preview)
//	agent:tool_blocked  { id, toolName, args, reason }       — 工具被钩子/策略阻塞
//	agent:tool_preview  { id, toolName, preview }                — edit 等的格式化预览替换
//	agent:tool_done     { id, toolName, args, output, isError }  — 工具完成
//	agent:subagent_start { id, profile, colorIdx }            — 子代理开始
//	agent:subagent_end   { id }                               — 子代理结束
//	agent:todos         { items }                             — Todo 列表更新
//	agent:metrics       { prompt, completion, cacheHit, ... } — Run 结束时的统计
//	agent:status        { status }                            — UI 顶层状态 (idle/thinking/running)
//	agent:done          { output, error }                    — Run 完结
//	agent:question      { id, questions }                     — 用户问题请求
package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"nekocode/interaction"
	"nekocode/mode"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
	"nekocode/runtime/standard"
	"nekocode/util/attachment"
	"nekocode/util/fs"

	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// App 是绑定到 Wails 前端的应用实例。
type App struct {
	ctx                      context.Context
	rt                       runtimeClient
	mu                       sync.Mutex
	attachmentMu             sync.Mutex
	runs                     int
	pendingImages            map[string]struct{}
	attachmentDraftSessionID string
	attachmentsClosed        bool
	start                    time.Time
}

type runtimeClient interface {
	InteractionMode() controlruntime.InteractionMode
	SessionSelectionSequence() uint64
	CommandMenuIfCurrent(context.Context, string, string) (controlruntime.CommandMenu, bool)
	StartRunIfCurrent(context.Context, string, controlruntime.Input) (controlruntime.RunID, error)
	LookupRun(controlruntime.RunID) (controlruntime.RunSnapshot, bool)
	MCPAuthorizationAction(string, string, string) error
	controlruntime.Interaction
	CurrentModel() controlruntime.ModelSelection
	SwitchModel(string) (controlruntime.ModelSelection, error)
	ContextSnapshot() controlruntime.ContextSnapshot
	MemoryView(controlruntime.MemoryScope) controlruntime.MemoryView
	SkillManagementView() controlruntime.SkillManagementView
	SelectSkill(string) error
	ClearSelectedSkill() error
	SetSelectedSkillIfCurrent(string, string) error
	SetInteractionModeIfCurrent(string, mode.ID) error
	RefreshSkillManagement() (controlruntime.SkillManagementView, error)
	ConfigView() controlruntime.ConfigView
	ResolveModelProfile(controlruntime.ModelSpec) controlruntime.ModelProfile
	ApplyConfigChanges(base, draft controlruntime.ConfigView) (controlruntime.ConfigView, error)
	CurrentSessionID() string
	ImageAttachmentsEnabled() bool
	ListSessions() []controlruntime.SessionMeta
	SessionMessages() []controlruntime.DisplayMessage
	ResumeSession(string) error
	ResumeSessionIfCurrent(string, string) error
	NewSession() (controlruntime.SessionMeta, error)
	DeleteSession(string) error
	Close() error
}

// NewApp creates the Wails adapter and its standard runtime.
func NewApp() (*App, error) {
	rt, err := standard.New()
	if err != nil {
		return nil, err
	}
	return &App{
		rt: rt,
	}, nil
}

// ---------- Wails 生命周期 ----------

// Startup 在 Wails 窗口启动时调用。
func (a *App) Startup(ctx context.Context) {
	a.ctx = ctx
	wailsruntime.LogInfo(ctx, "NekoCode GUI started, runtime ready")
}

// Shutdown 在窗口关闭时调用。
func (a *App) Shutdown(_ context.Context) {
	wailsruntime.LogInfo(a.ctx, "NekoCode GUI shutting down")
	a.attachmentMu.Lock()
	defer a.attachmentMu.Unlock()
	a.attachmentsClosed = true
	pending := make([]string, 0, len(a.pendingImages))
	for path := range a.pendingImages {
		pending = append(pending, path)
	}
	a.pendingImages = nil
	for _, path := range pending {
		if err := attachment.DeleteImage(path); err != nil {
			wailsruntime.LogError(a.ctx, "draft image cleanup failed: "+err.Error())
		}
	}
	if err := a.rt.Close(); err != nil {
		wailsruntime.LogError(a.ctx, "runtime shutdown failed: "+err.Error())
	}
}

// DomReady 在前端 DOM 就绪时调用。
func (a *App) DomReady(_ context.Context) {
	wailsruntime.LogInfo(a.ctx, "Frontend DOM ready")
	events, err := interaction.SubscribeRunEvents(a.ctx, a.rt, controlruntime.EventFilter{})
	if err != nil {
		wailsruntime.LogError(a.ctx, "runtime subscribe failed: "+err.Error())
		return
	}
	go func() {
		for ev := range events {
			a.dispatchRuntimeEvent(ev)
		}
	}()
}

// compactConfirmArgs 提取确认弹窗需要显示的 args。
func compactConfirmArgs(req controlruntime.ConfirmRequest) map[string]any {
	m := make(map[string]any, 4)
	switch req.ToolName {
	case "edit":
		if p, ok := req.Args["path"].(string); ok {
			m["path"] = p
		}
		if old, ok := req.Args["oldString"].(string); ok {
			m["oldString"] = truncateConfirmString(old)
		}
		if next, ok := req.Args["newString"].(string); ok {
			m["newString"] = truncateConfirmString(next)
		}
		if replaceAll, ok := req.Args["replaceAll"].(bool); ok {
			m["replaceAll"] = replaceAll
		}
	case "workspace":
		for _, key := range []string{"path", "access", "requested_path"} {
			if value, ok := req.Args[key].(string); ok {
				m[key] = value
			}
		}
	case "write":
		if p, ok := req.Args["path"].(string); ok {
			m["path"] = p
		}
		if content, ok := req.Args["content"].(string); ok {
			m["content"] = truncateConfirmString(content)
		}
	default:
		args := protocol.ToolInputArgs(req.Args)
		for key, value := range args {
			switch value.(type) {
			case string, bool, nil:
			default:
				// Format structured and numeric fields before the WebView can round their numbers.
				display, err := json.MarshalIndent(value, "", "  ")
				if err == nil {
					args[key] = string(display)
				}
			}
		}
		return args
	}
	return m
}

func truncateConfirmString(s string) string {
	const maxBytes = 200
	if len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + "..."
}

func confirmPreview(req controlruntime.ConfirmRequest) string {
	if p, ok := req.Args["_preview"].(string); ok {
		return p
	}
	return ""
}

// ---------- 前端可调用的 Method ----------

// CommandMenu returns the transport-neutral picker for the current input.
// Nil means the input has no finite choices and should remain normal text.
func (a *App) CommandMenu(input string) *controlruntime.CommandMenu {
	menu, ok := a.rt.CommandMenu(a.ctx, strings.TrimSpace(input))
	if !ok {
		return nil
	}
	return &menu
}

func (a *App) CommandMenuIfCurrent(input, sessionID string) *controlruntime.CommandMenu {
	menu, ok := a.rt.CommandMenuIfCurrent(a.ctx, sessionID, input)
	if !ok {
		return nil
	}
	return &menu
}

func (a *App) SendMessageIfCurrent(input string, images []controlruntime.ImageAttachment, sessionID, submissionID string) error {
	a.attachmentMu.Lock()
	defer a.attachmentMu.Unlock()
	if a.attachmentsClosed {
		return fmt.Errorf("application is shutting down")
	}
	request := controlruntime.Input{
		Source: controlruntime.SourceRef{Kind: "gui", ID: submissionID},
		Text:   input,
		Images: images,
	}
	_, err := a.rt.StartRunIfCurrent(a.ctx, sessionID, request)
	return err
}

func (a *App) commitAcceptedImages(images []controlruntime.ImageAttachment) {
	a.attachmentMu.Lock()
	defer a.attachmentMu.Unlock()
	for _, image := range images {
		delete(a.pendingImages, image.Path)
	}
}

// SaveClipboardImage persists a pasted GUI image in the active session's
// private temporary attachment directory.
func (a *App) SaveClipboardImage(dataURL string) (string, error) {
	comma := strings.IndexByte(dataURL, ',')
	if comma < 0 || !strings.HasPrefix(dataURL[:comma], "data:image/") || !strings.HasSuffix(dataURL[:comma], ";base64") {
		return "", fmt.Errorf("invalid clipboard image payload")
	}
	encoded := dataURL[comma+1:]
	if len(encoded) > base64.StdEncoding.EncodedLen(attachment.MaxImageBytes) {
		return "", fmt.Errorf("clipboard image exceeds 20 MiB limit")
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", fmt.Errorf("decode clipboard image: %w", err)
	}
	if len(data) > attachment.MaxImageBytes {
		return "", fmt.Errorf("clipboard image exceeds 20 MiB limit")
	}
	a.attachmentMu.Lock()
	defer a.attachmentMu.Unlock()
	if err := a.ensureAttachmentsOpenLocked(); err != nil {
		return "", err
	}
	if !a.rt.ImageAttachmentsEnabled() {
		return "", fmt.Errorf("当前模型不支持图片且未配置图片理解模型；可在模型配置中开启 vision，或配置 image_understand_models")
	}
	sessionID := a.rt.CurrentSessionID()
	createdSession := false
	if sessionID == "" {
		a.mu.Lock()
		createdSession = true
		meta, err := a.rt.NewSession()
		if err != nil {
			a.mu.Unlock()
			return "", fmt.Errorf("create attachment session: %w", err)
		}
		sessionID = meta.ID
		// The session event is already queued. Mark it as attachment-only before
		// any subsequent save can fail so the frontend preserves its draft while
		// still synchronizing the new session ID.
		a.attachmentDraftSessionID = sessionID
	}
	path, err := attachment.SaveImage(sessionID, data)
	if err != nil {
		if createdSession {
			a.mu.Unlock()
		}
		return "", err
	}
	if a.rt.CurrentSessionID() != sessionID {
		_ = attachment.DeleteImage(path)
		if createdSession {
			a.mu.Unlock()
		}
		return "", fmt.Errorf("session changed while saving clipboard image")
	}
	if createdSession {
		a.mu.Unlock()
	}
	if a.pendingImages == nil {
		a.pendingImages = make(map[string]struct{})
	}
	a.pendingImages[path] = struct{}{}
	return path, nil
}

func (a *App) DeleteClipboardImage(path string) error {
	a.attachmentMu.Lock()
	defer a.attachmentMu.Unlock()
	if err := a.ensureAttachmentsOpenLocked(); err != nil {
		return err
	}
	if _, ok := a.pendingImages[path]; !ok {
		return fmt.Errorf("clipboard image is not part of the active draft")
	}
	if err := attachment.DeleteImage(path); err != nil {
		return err
	}
	delete(a.pendingImages, path)
	return nil
}

func (a *App) ensureAttachmentsOpenLocked() error {
	if a.attachmentsClosed {
		return fmt.Errorf("application is shutting down")
	}
	return nil
}

func (a *App) consumeAttachmentDraftSession(sessionID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if sessionID == "" || sessionID != a.attachmentDraftSessionID {
		return false
	}
	a.attachmentDraftSessionID = ""
	return true
}

func (a *App) dispatchRuntimeEvent(ev controlruntime.Event) {
	if strings.HasPrefix(string(ev.RunID), "task_") {
		wailsruntime.EventsEmit(a.ctx, "background:changed", nil)
		switch ev.Type {
		case controlruntime.EventCompaction, controlruntime.EventMetricsUpdated, controlruntime.EventToolStarted, controlruntime.EventToolBlocked, controlruntime.EventToolPreview, controlruntime.EventToolCompleted, controlruntime.EventSubAgentStarted, controlruntime.EventSubAgentEnded:
			return
		}
	}

	switch ev.Type {
	case controlruntime.EventInteractionModeChanged:
		wailsruntime.EventsEmit(a.ctx, "mode:changed", a.InteractionMode())
	case controlruntime.EventInputAccepted:
		if p, ok := ev.Payload.(controlruntime.MessagePayload); ok {
			a.commitAcceptedImages(p.Images)
			wailsruntime.EventsEmit(a.ctx, "agent:input_accepted", struct {
				controlruntime.MessagePayload
				Queued bool `json:"queued"`
			}{MessagePayload: p, Queued: strings.HasPrefix(string(ev.RunID), "queued_")})
		}
	case controlruntime.EventCompaction:
		if p, ok := ev.Payload.(controlruntime.CompactionPayload); ok {
			wailsruntime.EventsEmit(a.ctx, "agent:compaction", p)
		}
	case controlruntime.EventRunStarted:
		a.mu.Lock()
		a.runs++
		a.start = time.Now()
		a.mu.Unlock()
		wailsruntime.EventsEmit(a.ctx, "agent:status", map[string]string{"status": "running", "source": ev.Source.Kind})
	case controlruntime.EventAssistantDelta:
		if p, ok := ev.Payload.(controlruntime.DeltaPayload); ok {
			wailsruntime.EventsEmit(a.ctx, "agent:delta", map[string]any{
				"id":    a.runNumber(),
				"delta": p.Delta,
				"done":  false,
			})
		}
	case controlruntime.EventReasoningDelta:
		if p, ok := ev.Payload.(controlruntime.DeltaPayload); ok {
			wailsruntime.EventsEmit(a.ctx, "agent:reasoning", map[string]any{
				"delta": p.Delta,
				"done":  false,
			})
		}
	case controlruntime.EventAssistantReset:
		wailsruntime.EventsEmit(a.ctx, "agent:delta", map[string]any{
			"id": a.runNumber(), "delta": "", "done": false, "reset": true,
		})
	case controlruntime.EventPhaseChanged:
		if p, ok := ev.Payload.(controlruntime.PhasePayload); ok {
			// Frontend AgentPhase keys are lowercase; the runtime constants are
			// capitalized ("Thinking", ...). Normalize at the emit boundary.
			wailsruntime.EventsEmit(a.ctx, "agent:phase", map[string]string{"phase": strings.ToLower(p.Phase)})
		}
	case controlruntime.EventTodosUpdated:
		wailsruntime.EventsEmit(a.ctx, "agent:todos", map[string]any{"items": ev.Payload})
	case controlruntime.EventSessionChanged:
		if p, ok := ev.Payload.(controlruntime.SessionPayload); ok {
			attachmentDraft := false
			var messages []controlruntime.DisplayMessage
			if p.Reason != "rename" && (p.Reason != "delete" || p.CurrentChanged) {
				attachmentDraft = a.consumeAttachmentDraftSession(p.ID)
				if !attachmentDraft {
					var current bool
					messages, current = a.sessionChangeMessages(p.ID)
					if !current {
						return
					}
				}
			}
			wailsruntime.EventsEmit(a.ctx, "session:changed", map[string]any{
				"id": p.ID, "sequence": ev.Sequence, "messages": messages, "attachmentDraft": attachmentDraft,
				"reason": p.Reason, "changedId": p.ChangedID, "currentChanged": p.CurrentChanged,
			})
		}
	case controlruntime.EventMetricsUpdated:
		if metrics, ok := ev.Payload.(controlruntime.MetricsSnapshot); ok {
			wailsruntime.EventsEmit(a.ctx, "agent:metrics", map[string]any{
				"prompt": metrics.TurnPrompt, "completion": metrics.TurnCompletion,
				"elapsedMs":    time.Since(a.startTime()).Milliseconds(),
				"compactCount": metrics.CompactCount,
			})
		}
	case controlruntime.EventToolStarted, controlruntime.EventToolBlocked, controlruntime.EventToolPreview, controlruntime.EventToolCompleted:
		if p, ok := ev.Payload.(controlruntime.ToolPayload); ok {
			if name, payload := guiToolEvent(ev.Type, p); name != "" {
				wailsruntime.EventsEmit(a.ctx, name, payload)
			}
		}
	case controlruntime.EventSubAgentStarted:
		if p, ok := ev.Payload.(controlruntime.SubAgentPayload); ok {
			wailsruntime.EventsEmit(a.ctx, "agent:subagent_start", map[string]any{
				"id": p.ID, "profile": p.Profile,
				"skills": p.Skills, "colorIdx": p.Color,
			})
		}
	case controlruntime.EventSubAgentEnded:
		if p, ok := ev.Payload.(controlruntime.SubAgentPayload); ok {
			wailsruntime.EventsEmit(a.ctx, "agent:subagent_end", map[string]any{"id": p.ID})
		}
	case controlruntime.EventApprovalRequested:
		if p, ok := ev.Payload.(controlruntime.ApprovalView); ok {
			req := p.ToConfirmRequest()
			wailsruntime.EventsEmit(a.ctx, "agent:confirm", map[string]any{
				"runID":      ev.RunID,
				"id":         p.ID,
				"toolName":   req.ToolName,
				"subAgentID": req.SubAgentID,
				"args":       compactConfirmArgs(req),
				"preview":    confirmPreview(req),
				"approval":   req.Approval,
			})
		}
	case controlruntime.EventApprovalResolved:
		if p, ok := ev.Payload.(controlruntime.ApprovalView); ok {
			wailsruntime.EventsEmit(a.ctx, "agent:confirm_resolved", map[string]string{"id": p.ID})
		}
	case controlruntime.EventQuestionRequested:
		if p, ok := ev.Payload.(controlruntime.QuestionView); ok {
			wailsruntime.EventsEmit(a.ctx, "agent:question", map[string]any{
				"runID":      ev.RunID,
				"id":         p.ID,
				"questions":  p.Questions,
				"subAgentID": p.SubAgentID,
			})
		}
	case controlruntime.EventQuestionResolved:
		if p, ok := ev.Payload.(controlruntime.QuestionView); ok {
			wailsruntime.EventsEmit(a.ctx, "agent:question_resolved", map[string]string{"id": p.ID})
		}
	case controlruntime.EventRunDone:
		payload, _ := ev.Payload.(controlruntime.RunResult)
		a.emitRunDone(ev.RunID, payload)
	case controlruntime.EventSystemMessage:
		// Command output (e.g. /connect, /model) reaches the UI as a
		// system message so the user sees the command's reply.
		if p, ok := ev.Payload.(controlruntime.MessagePayload); ok && strings.TrimSpace(p.Content) != "" {
			wailsruntime.EventsEmit(a.ctx, "agent:system", map[string]any{
				"content": p.Content,
			})
		}
	case controlruntime.EventRunFailed:
		payload, _ := ev.Payload.(controlruntime.RunResult)
		a.emitRunDone(ev.RunID, payload)
	case controlruntime.EventRunCancelled:
		payload, _ := ev.Payload.(controlruntime.RunResult)
		payload.Error = "cancelled"
		a.emitRunDone(ev.RunID, payload)

	}
}

// A queued change may arrive after a newer session has already been selected.
// Never publish another session's messages under the older event's identity.
func (a *App) sessionChangeMessages(id string) ([]controlruntime.DisplayMessage, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	messages, _, current := a.readSessionHistory(id)
	return messages, current
}

type guiRunResult struct {
	controlruntime.RunResult
	RunID              controlruntime.RunID `json:"runID,omitempty"`
	RejectedSubmission string               `json:"rejectedSubmission,omitempty"`
}

func (a *App) guiRunResult(id controlruntime.RunID, result controlruntime.RunResult) guiRunResult {
	done := guiRunResult{RunID: id, RunResult: result}
	if result.Error != "" {
		if run, ok := a.rt.LookupRun(id); ok && !run.InputAccepted && run.Source.Kind == "gui" {
			done.RejectedSubmission = run.Source.ID
		}
	}
	return done
}

func (a *App) emitRunDone(id controlruntime.RunID, result controlruntime.RunResult) {
	wailsruntime.EventsEmit(a.ctx, "agent:delta", map[string]any{
		"id":    a.runNumber(),
		"delta": "",
		"done":  true,
	})
	wailsruntime.EventsEmit(a.ctx, "agent:done", a.guiRunResult(id, result))
	wailsruntime.EventsEmit(a.ctx, "agent:status", map[string]string{
		"status": "idle",
	})
}

func (a *App) runNumber() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.runs
}

func (a *App) startTime() time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.start.IsZero() {
		return time.Now()
	}
	return a.start
}

func guiToolEvent(eventType controlruntime.EventType, p controlruntime.ToolPayload) (string, map[string]any) {
	if p.CallID == "" {
		return "", nil
	}
	payload := map[string]any{"id": p.CallID, "subAgentId": p.SubAgentID, "toolName": p.ToolName}
	switch eventType {
	case controlruntime.EventToolStarted, controlruntime.EventToolBlocked:
		blocked := eventType == controlruntime.EventToolBlocked
		payload["args"], payload["preview"], payload["blocked"] = p.DisplayArguments(), p.Preview, blocked
		payload["subAgentColor"] = p.SubAgentColor
		if blocked {
			payload["preview"], payload["reason"] = p.Output, p.Output
		}
		return "agent:tool_start", payload
	case controlruntime.EventToolPreview:
		payload["preview"] = p.Preview
		return "agent:tool_preview", payload
	case controlruntime.EventToolCompleted:
		payload["args"], payload["output"], payload["isError"] = p.DisplayArguments(), p.Output, p.IsError
		payload["fileChanged"] = p.Evidence.FileChanged
		payload["subAgentColor"] = p.SubAgentColor
		return "agent:tool_done", payload
	default:
		return "", nil
	}
}

func (a *App) Abort() error {
	// The terminal event is published after cleanup. An early idle here lets
	// the next send race cancellation and misattributes the old run's events.
	return a.rt.CancelRun(a.ctx, "")
}

func (a *App) CurrentModel() string {
	selection := a.rt.CurrentModel()
	if selection.Provider == "" {
		return ""
	}
	return selection.Provider + "|" + selection.Model
}

func (a *App) SwitchModel(name string) (string, error) {
	selection, err := a.rt.SwitchModel(name)
	if err != nil {
		return "", err
	}
	return selection.Provider + "|" + selection.Model, nil
}

func (a *App) ContextSnapshot() controlruntime.ContextSnapshot {
	return a.rt.ContextSnapshot()
}

func (a *App) MemoryView(scope string) controlruntime.MemoryView {
	return a.rt.MemoryView(controlruntime.MemoryScope(scope))
}

func (a *App) SelectSkill(name string) error {
	return a.rt.SelectSkill(name)
}

func (a *App) ClearSelectedSkill() error {
	return a.rt.ClearSelectedSkill()
}

func (a *App) SetSelectedSkillIfCurrent(sessionID, name string) error {
	return a.rt.SetSelectedSkillIfCurrent(sessionID, name)
}

func (a *App) SetInteractionModeIfCurrent(sessionID, id string) (controlruntime.InteractionMode, error) {
	err := a.rt.SetInteractionModeIfCurrent(sessionID, mode.ID(id))
	return a.InteractionMode(), err
}

func (a *App) GetConfig() controlruntime.ConfigView {
	return a.rt.ConfigView()
}

func (a *App) ResolveModelProfile(model controlruntime.ModelSpec) controlruntime.ModelProfile {
	return a.rt.ResolveModelProfile(model)
}

func (a *App) SaveConfig(draft, base controlruntime.ConfigView) (controlruntime.ConfigView, error) {
	return a.rt.ApplyConfigChanges(base, draft)
}

func (a *App) GetSkillManagement() controlruntime.SkillManagementView {
	return a.rt.SkillManagementView()
}

func (a *App) RefreshSkillManagement() (controlruntime.SkillManagementView, error) {
	return a.rt.RefreshSkillManagement()
}

// ---------- Session 管理 ----------

// ListSessions 返回所有已落盘的会话元数据。
func (a *App) ListSessions() []controlruntime.SessionMeta {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.rt.ListSessions()
}

func (a *App) CurrentSessionID() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.rt.CurrentSessionID()
}

// CurrentSessionHistory repairs a missed session event without selecting a
// session. The cursor lets the frontend discard events older than this view.
func (a *App) CurrentSessionHistory() (map[string]any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	id := a.rt.CurrentSessionID()
	messages, cursor, current := a.readSessionHistory(id)
	if !current {
		return nil, fmt.Errorf("session changed while reading its history")
	}
	return map[string]any{"id": id, "sequence": cursor, "reason": "resume", "messages": messages}, nil
}

func (a *App) readSessionHistory(id string) ([]controlruntime.DisplayMessage, uint64, bool) {
	cursor := a.rt.SessionSelectionSequence()
	if a.rt.CurrentSessionID() != id {
		return nil, 0, false
	}
	messages := a.rt.SessionMessages()
	if a.rt.CurrentSessionID() != id || a.rt.SessionSelectionSequence() != cursor {
		return nil, 0, false
	}
	return messages, cursor, true
}

// NewSession 创建一个新会话并将其设为当前会话，返回会话元数据。
func (a *App) NewSession() (controlruntime.SessionMeta, error) {
	a.attachmentMu.Lock()
	defer a.attachmentMu.Unlock()
	if err := a.ensureAttachmentsOpenLocked(); err != nil {
		return controlruntime.SessionMeta{}, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	meta, err := a.rt.NewSession()
	if err != nil {
		return controlruntime.SessionMeta{}, err
	}
	return meta, nil
}

// SelectSession returns history directly for initial hydration. Switching
// sessions delivers history through the ordered session:changed event.
func (a *App) SelectSession(id string, initial bool) ([]controlruntime.DisplayMessage, error) {
	a.attachmentMu.Lock()
	defer a.attachmentMu.Unlock()
	if err := a.ensureAttachmentsOpenLocked(); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	if id != "" && id == a.rt.CurrentSessionID() {
		messages, _, current := a.readSessionHistory(id)
		if !current {
			return nil, fmt.Errorf("selected session changed while loading history")
		}
		if messages == nil {
			// The frontend reserves null for a switch awaiting its history event.
			messages = []controlruntime.DisplayMessage{}
		}
		return messages, nil
	}
	var err error
	if initial {
		err = a.rt.ResumeSessionIfCurrent("", id)
		var conflict *controlruntime.ProtocolError
		if errors.As(err, &conflict) && conflict.Code == controlruntime.ErrorConflict {
			// The frontend will observe the winning event or recover its current history.
			return nil, nil
		}
	} else {
		err = a.rt.ResumeSession(id)
	}
	if err != nil {
		return nil, err
	}
	return nil, nil
}

// DeleteSession 删除指定会话。若删除的是当前会话，会清空上下文并等待下一次真实对话再创建会话。
func (a *App) DeleteSession(id string) error {
	a.attachmentMu.Lock()
	defer a.attachmentMu.Unlock()
	if err := a.ensureAttachmentsOpenLocked(); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.rt.DeleteSession(id)
}

func (a *App) ReadImageBase64(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve path: %w", err)
	}

	home, _ := os.UserHomeDir()
	nekocodeDir := filepath.Join(home, ".nekocode")
	cwd := a.currentSessionCWD()

	ext := strings.ToLower(filepath.Ext(abs))
	var mime string
	switch ext {
	case ".png":
		mime = "image/png"
	case ".gif":
		mime = "image/gif"
	case ".webp":
		mime = "image/webp"
	case ".jpg", ".jpeg":
		mime = "image/jpeg"
	default:
		return "", fmt.Errorf("unsupported image type: %s", ext)
	}

	f, err := fs.OpenRegularFile(abs)
	if err != nil {
		return "", fmt.Errorf("open: %w", err)
	}
	defer func() { _ = f.Close() }()

	realPath, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("resolve image target: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("stat image: %w", err)
	}
	realInfo, err := os.Stat(realPath)
	if err != nil || !os.SameFile(info, realInfo) {
		return "", fmt.Errorf("image target changed while opening: %s", abs)
	}
	if !pathWithin(cwd, realPath) && !pathWithin(nekocodeDir, realPath) {
		return "", fmt.Errorf("path outside allowed directories: %s", abs)
	}

	const maxImageBytes = 20 << 20
	if info.Size() > maxImageBytes {
		return "", fs.ErrFileTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(f, maxImageBytes+1))
	if err != nil {
		return "", fmt.Errorf("read: %w", err)
	}

	if len(data) > maxImageBytes {
		return "", fs.ErrFileTooLarge
	}
	encoded := base64.StdEncoding.EncodeToString(data)
	return fmt.Sprintf("data:%s;base64,%s", mime, encoded), nil
}

func pathWithin(dir, target string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(realDir, target)
	return err == nil && rel != ".." && !filepath.IsAbs(rel) &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (a *App) currentSessionCWD() string {
	current := a.rt.CurrentSessionID()
	for _, session := range a.rt.ListSessions() {
		if session.ID == current {
			return session.CWD
		}
	}
	return ""
}

// ReplyConfirm 由前端调用，回复确认弹窗。
func (a *App) ReplyConfirm(id string, ok bool) error {
	return a.ReplyConfirmDecision(id, ok, false)
}

// ReplyConfirmDecision 由前端调用，回复统一审批并可选择记住项目级权限。
// 请求卡已经列出当前命令和可预测的沙箱能力；一次决定原子覆盖两者。
func (a *App) ReplyConfirmDecision(id string, ok bool, remember bool) error {
	return a.rt.DecideApproval(a.ctx, id, controlruntime.ApprovalDecision{
		Allowed:  ok,
		Remember: ok && remember,
	})
}

// ReplyQuestion 由前端调用，回复 agent 发起的问题。
func (a *App) ReplyQuestion(id string, answersJSON string, rejected bool) error {
	var answers [][]string
	if answersJSON != "" {
		if err := json.Unmarshal([]byte(answersJSON), &answers); err != nil {
			return err
		}
	}
	return a.rt.AnswerQuestion(a.ctx, id, controlruntime.QuestionReply{Answers: answers, Rejected: rejected})
}

func (a *App) MCPAuthorizationAction(name, action, revision string) error {
	return a.rt.MCPAuthorizationAction(name, action, revision)
}

// InteractionMode returns the runtime's selected mode.
func (a *App) InteractionMode() controlruntime.InteractionMode {
	return a.rt.InteractionMode()
}

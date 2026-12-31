package standard

import (
	"context"
	"fmt"
	"slices"
	"unicode/utf8"

	"nekocode/extension/mcp"
	"nekocode/internal/attachment"
	"nekocode/internal/config"
	logger "nekocode/internal/logging"
	"nekocode/internal/mcpconfig"
	"nekocode/protocol"
	"nekocode/provider/types"
	controlruntime "nekocode/runtime"
	"nekocode/runtime/api"
	"nekocode/runtime/standard/internal/viewmodel"
	"nekocode/session"
)

// adapter is the only standard-application boundary between the bot domain
// and runtime's interaction/read-model protocol.
type adapter struct {
	bot *Bot
}

func (a *adapter) BeginSubmission(ctx context.Context, input string) (context.Context, func(), error) {
	return a.bot.BeginSubmission(ctx, input)
}

func (a *adapter) Run(ctx context.Context, input string, host controlruntime.RunHost) (string, error) {
	return a.bot.Run(ctx, input, messageImages(host), host)
}

// messageImages retrieves this run's attachments from the runtime host and
// converts them into message metadata for native delivery. The host is
// shared with the bot for the duration of the run, so reading it here is
// race-free. Attachment files are probed once; failures degrade to
// headerless entries that providers sniff themselves.
func messageImages(host controlruntime.RunHost) []types.MessageImage {
	source, ok := host.(controlruntime.RunImageSource)
	if !ok {
		return nil
	}
	attachments := source.RunImages()
	if len(attachments) == 0 {
		return nil
	}
	images := make([]types.MessageImage, 0, len(attachments))
	for _, item := range attachments {
		image := types.MessageImage{Path: item.Path}
		if mime, width, height, err := attachment.InspectImage(item.Path); err == nil {
			image.MIME, image.Width, image.Height = mime, width, height
		} else {
			logger.Log("vision: attachment %s could not be inspected (%v); provider will sniff its header", item.Path, err)
		}
		images = append(images, image)
	}
	return images
}

func (a *adapter) CurrentModel() controlruntime.ModelSelection {
	return viewmodel.Model(a.bot.CurrentModel())
}

func (a *adapter) ImageAttachmentsEnabled() bool {
	return a.VisionEnabled() || slices.Contains(a.bot.ToolNames(), "image_understand")
}

// VisionEnabled reports whether the active model accepts native image input.
func (a *adapter) VisionEnabled() bool {
	return a.bot.CurrentModel().EffectiveVision()
}

func (a *adapter) SwitchModel(name string) (controlruntime.ModelSelection, error) {
	if err := a.bot.SwitchModel(name); err != nil {
		return controlruntime.ModelSelection{}, err
	}
	return a.CurrentModel(), nil
}

func (a *adapter) SelectSessionModel(name string, effort *string) (controlruntime.ModelSelection, error) {
	model, err := a.bot.SelectSessionModel(name, effort)
	if err != nil {
		return controlruntime.ModelSelection{}, err
	}
	return viewmodel.Model(model), nil
}

// ModelOptions projects the selectable models and the active one for session
// config surfaces. API keys and other secrets stay in the config layer.
func (a *adapter) ModelOptions() ([]controlruntime.ModelOption, string) {
	models, active := a.bot.SelectableModels()
	return modelOptions(models), active
}

// ConfiguredModels projects model options without exposing provider credentials.
func ConfiguredModels(configuration Config) []controlruntime.ModelOption {
	return modelOptions(configuration.AllModels())
}

func modelOptions(models []config.ModelConfig) []controlruntime.ModelOption {
	options := make([]controlruntime.ModelOption, 0, len(models))
	for _, model := range models {
		capability := config.ReasoningCapabilityFor(model)
		options = append(options, controlruntime.ModelOption{
			Name:             model.Name,
			Model:            model.Model,
			ReasoningEffort:  model.ReasoningEffort,
			ReasoningEfforts: capability.Efforts, ReasoningSource: capability.Source, ReasoningReference: capability.Reference,
		})
	}
	return options
}

func (a *adapter) ContextSnapshot() controlruntime.ContextSnapshot {
	return viewmodel.ContextSnapshot(a.bot.ContextReport())
}

func (a *adapter) MemoryView(scope controlruntime.MemoryScope) controlruntime.MemoryView {
	memory := a.bot.Memory()
	return viewmodel.Memory(scope, memory.Path, memory.Content)
}

func (a *adapter) SkillManagementView() controlruntime.SkillManagementView {
	return viewmodel.Extension(a.bot.Extensions())
}

func (a *adapter) RefreshSkillManagement() controlruntime.SkillManagementView {
	a.bot.RefreshExtensions()
	return a.SkillManagementView()
}

func (a *adapter) ConfigView() controlruntime.ConfigView {
	return viewmodel.FromConfigSnapshot(a.bot.Configuration())
}

func (a *adapter) ApplyConfig(view controlruntime.ConfigView) (controlruntime.ConfigView, error) {
	if err := a.bot.ApplyConfiguration(viewmodel.ToConfig(view)); err != nil {
		return controlruntime.ConfigView{}, err
	}
	return a.ConfigView(), nil
}

func (a *adapter) ApplyConfigChanges(base, draft controlruntime.ConfigView) (controlruntime.ConfigView, error) {
	if err := a.bot.ApplyConfigurationChanges(viewmodel.ToConfig(base), viewmodel.ToConfig(draft)); err != nil {
		return controlruntime.ConfigView{}, err
	}
	return a.ConfigView(), nil
}

func (a *adapter) ListSessions() []controlruntime.SessionMeta {
	return viewmodel.SessionMetas(a.bot.ListSessions())
}

func (a *adapter) transcript() viewmodel.Transcript {
	return func(visit func(types.Message) error) error {
		return a.bot.WalkSessionHistory(context.Background(), a.bot.CurrentSessionID(), visit)
	}
}

func (a *adapter) sessionMessages(replay bool) []controlruntime.DisplayMessage {
	messages, err := a.transcript().Messages(replay)
	if err != nil {
		logger.Log("session: read transcript: %v", err)
		return nil
	}
	if !replay {
		a.labelSessionRoles(messages)
	}
	return messages
}

func (a *adapter) SessionMessagesPage(offset, limit int) (controlruntime.SessionMessagePage, error) {
	page, err := a.transcript().Page(offset, limit)
	if err == nil {
		a.labelSessionRoles(page.Messages)
	}
	return page, err
}

// maxHistoryPageRawBytes bounds the raw on-disk JSONL read for one history
// window before historyPreview and DisplayMessagesWindow collapse tool batches
// into compact display items. Long shell/tool chains easily exceed 1 MiB on disk
// while rendering as a single 3-line summary group.
const maxHistoryPageRawBytes = 8 << 20

func (a *adapter) SessionHistoryWindow(before, limit int) (controlruntime.SessionHistoryWindow, error) {
	raw, err := a.bot.HistoryPage(before, limit, maxHistoryPageRawBytes)
	if err != nil {
		return controlruntime.SessionHistoryWindow{}, err
	}
	// Bound display previews as well as page size. The complete text stays in
	// JSONL and remains available through streaming /export.
	for i := range raw.Messages {
		m := &raw.Messages[i]
		// User input is clipped after projection, once its attachment metadata
		// has been stripped from the complete message.
		if m.Role == "user" {
			continue
		}
		// Identify legacy tool placeholders before truncation adds a preview notice.
		if m.Role == "assistant" {
			m.Content = m.PublicAssistantText()
		}
		m.Content = historyPreview(m.Content)
		m.ReasoningContent = historyPreview(m.ReasoningContent)
		m.ToolCalls = slices.Clone(m.ToolCalls)
		for j := range m.ToolCalls {
			m.ToolCalls[j].Function.Arguments = historyPreview(m.ToolCalls[j].Function.Arguments)
		}
	}
	messages := viewmodel.DisplayMessagesWindow(raw.Messages, raw.End)
	for i := range messages {
		if messages[i].Role == "user" {
			messages[i].Content = historyPreview(messages[i].Content)
		}
	}
	a.labelSessionRoles(messages)
	return controlruntime.SessionHistoryWindow{SessionID: new(raw.SessionID), Messages: messages, Before: raw.Before, End: raw.End, HasMore: raw.HasMore, Total: raw.Total}, nil
}

func (a *adapter) CurrentAssistantRole() (id, displayName string) {
	role := a.bot.Role()
	id = role.HistoryID()
	if role == nil || role.DisplayName == id {
		return id, ""
	}
	return id, role.DisplayName
}

// Resolve the configured name only for messages attributed to this role.
func (a *adapter) labelSessionRoles(messages []controlruntime.DisplayMessage) {
	id, name := a.CurrentAssistantRole()
	if name == "" {
		return
	}
	for i := range messages {
		if messages[i].RoleID == id {
			messages[i].RoleDisplayName = name
		}
	}
}

func historyPreview(content string) string {
	if len(content) <= 64<<10 {
		return content
	}
	end := 64 << 10
	for end > 0 && !utf8.RuneStart(content[end]) {
		end--
	}
	return content[:end] + "\n… [显示预览；完整内容可用 /export 导出]"
}

func (a *adapter) NewSession() (controlruntime.SessionMeta, error) {
	snapshot, err := a.bot.NewSession()
	if snapshot == nil {
		return controlruntime.SessionMeta{}, err
	}
	return viewmodel.SessionSnapshot(snapshot), err
}

func (a *adapter) ReplaceMCPServers(ctx context.Context, source string, servers []controlruntime.MCPServerSpec) error {
	configs, err := sessionMCPConfigs(servers)
	if err != nil {
		return api.NewError(api.ErrorInvalidInput, "replace_mcp_servers", err.Error())
	}
	return a.bot.ReplaceSessionMCPServers(ctx, source, configs)
}

func (a *adapter) services() controlruntime.ServiceGroups {
	return controlruntime.ServiceGroups{
		Modes: controlruntime.ModesServices{Current: a.bot.InteractionMode, Options: a.bot.InteractionModes, Set: a.bot.SetInteractionMode, Resolve: a.bot.ResolveInteractionMode},
		Commands: controlruntime.CommandsServices{
			Worktree:            a.bot.Worktree,
			ExecuteCommand:      a.bot.ExecuteCommand,
			ExecuteLocalCommand: a.bot.ExecuteLocalCommand,
			IsSlashCommand:      a.bot.IsSlashCommand,
			CommandMenu:         a.bot.CommandMenu,
			Steer:               a.bot.Steer,
			SteerImages:         a.bot.SteerImages,
		},
		Models: controlruntime.ModelsServices{
			CurrentModel:            a.CurrentModel,
			SwitchModel:             a.SwitchModel,
			SelectSessionModel:      a.SelectSessionModel,
			ModelOptions:            a.ModelOptions,
			SetReasoningEffort:      a.bot.SetReasoningEffort,
			ImageAttachmentsEnabled: a.ImageAttachmentsEnabled,
			VisionEnabled:           a.VisionEnabled,
		},
		Permissions: controlruntime.PermissionsServices{
			PermissionMode: func() string { return a.bot.PermissionMode().Name() },
			SetFullAccess:  a.bot.SetFullAccess,
		},
		Context: controlruntime.ContextServices{
			ContextSnapshot:  a.ContextSnapshot,
			WorkspaceChanges: a.bot.WorkspaceChanges,
			MemoryView:       a.MemoryView,
		},
		Skills: controlruntime.SkillsServices{
			SkillManagementView:    a.SkillManagementView,
			SelectSkill:            a.bot.SelectSkill,
			ClearSelectedSkill:     a.bot.ClearSelectedSkill,
			RefreshSkillManagement: a.RefreshSkillManagement,
		},
		Config: controlruntime.ConfigServices{
			ConfigView:          a.ConfigView,
			ResolveModelProfile: a.ResolveModelProfile,
			ApplyConfig:         a.ApplyConfig,
			ApplyConfigChanges:  a.ApplyConfigChanges,
		},
		Sessions: controlruntime.SessionsServices{
			BackgroundStatePath:       a.bot.BackgroundStatePath,
			SubagentUsage:             subagentUsage,
			DeleteSubagent:            a.bot.DeleteSubagent,
			SubagentDeleted:           session.SubagentDeleted,
			SearchSubagentOutputs:     searchSubagentOutputs,
			ExportSubagentOutputs:     session.ExportSubagentOutputs,
			Subagents:                 subagents,
			SubagentsForAuthorization: subagentsForAuthorization,
			SubagentAttempts:          subagentAttempts,
			SubagentHistory:           subagentHistory,
			SubagentToolOutput:        subagentToolOutput,
			CurrentSessionID:          a.bot.CurrentSessionID,
			TaskRoleScope:             a.bot.TaskRoleScope,
			EnsureSessionIdentity:     a.bot.EnsureSessionIdentity,
			CaptureDraft:              a.bot.CaptureSessionDraft,
			ListSessions:              a.ListSessions,
			SessionMessages:           func() []controlruntime.DisplayMessage { return a.sessionMessages(false) },
			ReplayMessages:            func() []controlruntime.DisplayMessage { return a.sessionMessages(true) },
			SessionMessagesPage:       a.SessionMessagesPage,
			HistoryWindow:             a.SessionHistoryWindow,
			Activity:                  a,
			ResumeSession:             a.bot.ResumeSession,
			NewSession:                a.NewSession,
			DeleteSession:             a.bot.DeleteSession,
			RenameSession:             a.bot.RenameSession,
		},
		Tools: controlruntime.ToolsServices{
			ShellProcessPage:    a.bot.ShellProcessPage,
			StopShellProcess:    a.bot.StopShellProcess,
			WorkspaceRoot:       a.bot.WorkspaceRoot,
			WorkspaceWriteRoots: a.bot.WorkspaceWriteRoots,
			Checkpoints:         a.bot.Checkpoints,
			ToolNames:           a.bot.ToolNames,
			Rewind:              a.bot.Rewind,
		},
		MCP: controlruntime.MCPServices{
			MCPAuthorizationAction: a.bot.MCPAuthorizationAction,
			ReplaceMCPServers:      a.ReplaceMCPServers,
		},
		Lifecycle: controlruntime.LifecycleServices{
			BeginShutdown: a.bot.BeginShutdown,
			Metrics:       a.bot.Metrics,
			Close:         a.bot.Close,
		},
	}
}

var _ controlruntime.Runner = (*adapter)(nil)

// Validate the entire batch before opening the first transport. A duplicate
// must not silently replace an earlier definition when building the map.
func sessionMCPConfigs(servers []controlruntime.MCPServerSpec) (map[string]mcp.ServerConfig, error) {
	configs := make(map[string]mcp.ServerConfig, len(servers))
	for _, server := range servers {
		if !protocol.ValidMCPServerName(server.Name) {
			return nil, fmt.Errorf("invalid MCP server name %q", server.Name)
		}
		if _, exists := configs[server.Name]; exists {
			return nil, fmt.Errorf("duplicate MCP server name %q", server.Name)
		}
		if err := mcpconfig.NormalizeServer(&server.Config); err != nil {
			return nil, fmt.Errorf("MCP server %q: %w", server.Name, err)
		}
		if server.Config.Command == "" && server.Config.URL == "" {
			return nil, fmt.Errorf("MCP server %q requires a command or URL", server.Name)
		}
		configs[server.Name] = mcp.FromSettings(server.Config, "")
	}
	return configs, nil
}

// ResolveModelProfile previews unsaved settings against the same immutable
// catalog as the active bot, including the connection endpoint being edited.
func (a *adapter) ResolveModelProfile(spec controlruntime.ModelSpec) controlruntime.ModelProfile {
	// CurrentModel is a value with the active catalog already bound. Replace
	// every input used for the preview without cloning unrelated settings.
	m := a.bot.CurrentModel()
	m.Provider, m.BaseURL, m.Protocol = spec.Provider, spec.BaseURL, spec.Protocol
	m.Model, m.ContextWindow = spec.Model, spec.ContextWindow
	return viewmodel.ModelProfile(m)
}

func (a *adapter) PendingGoalRun(previous string) bool { return a.bot.PendingGoalRun(previous) }

func (a *adapter) ActiveSessionGoal() bool { return a.bot.ActiveSessionGoal() }

func (a *adapter) PrepareSideQuestion(question string) (func(context.Context) (string, error), error) {
	return a.bot.PrepareSideQuestion(question)
}

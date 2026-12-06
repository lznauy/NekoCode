package runtime

import (
	"errors"

	"nekocode/runtime/api"
)

// Application-facing contracts are declared in api so runner and service
// implementations can be built independently of the runtime engine.
type ModelSelection = api.ModelSelection
type ModelOption = api.ModelOption

type MemoryScope = api.MemoryScope
type MemorySection = api.MemorySection
type MemoryView = api.MemoryView

type SessionMeta = api.SessionMeta
type DisplayMessage = api.DisplayMessage
type DisplayBlock = api.DisplayBlock
type ImageRef = api.ImageRef

type SkillManagementView = api.SkillManagementView
type SkillView = api.SkillView
type MCPServerView = api.MCPServerView

type ConfigView = api.ConfigView
type JevConfig = api.JevConfig
type ProviderConfig = api.ProviderConfig
type ModelConfig = api.ModelConfig
type ModelProfile = api.ModelProfile
type ModelSpec = api.ModelSpec
type ImageGenConfig = api.ImageGenConfig
type ImageUnderstandConfig = api.ImageUnderstandConfig
type MCPServerConfig = api.MCPServerConfig
type MCPServerSpec = api.MCPServerSpec
type PermissionsConfig = api.PermissionsConfig
type SandboxConfig = api.SandboxConfig
type WorkspaceConfig = api.WorkspaceConfig

type Runner = api.Runner
type RunnerFunc = api.RunnerFunc
type RunHost = api.RunHost
type RunImageSource = api.RunImageSource
type RunTextResetter = api.RunTextResetter
type CommandAction = api.CommandAction
type CommandResult = api.CommandResult
type CommandMenu = api.CommandMenu
type CommandMenuItem = api.CommandMenuItem
type CommandMenuAction = api.CommandMenuAction

type ServiceGroups = api.ServiceGroups
type CommandsServices = api.CommandsServices
type ModelsServices = api.ModelsServices
type PermissionsServices = api.PermissionsServices
type ContextServices = api.ContextServices
type SkillsServices = api.SkillsServices
type ConfigServices = api.ConfigServices
type SessionsServices = api.SessionsServices
type ToolsServices = api.ToolsServices
type MCPServices = api.MCPServices
type LifecycleServices = api.LifecycleServices
type ModesServices = api.ModesServices

type SessionMessagePage = api.SessionMessagePage

type SessionHistoryWindow = api.SessionHistoryWindow

type SubagentSummary = api.SubagentSummary
type SubagentAttemptSummary = api.SubagentAttemptSummary
type SubagentFilter = api.SubagentFilter
type SubagentPage = api.SubagentPage

// TaskPageForDisplay lets a paged view recover after another window deletes
// tasks. The empty page carries the current count for choosing a valid offset.
func TaskPageForDisplay(page SubagentPage, err error) (SubagentPage, error) {
	if errors.Is(err, api.ErrTaskPagePastEnd) {
		return page, nil
	}
	return page, err
}

type SubagentAttemptPage = api.SubagentAttemptPage
type SubagentToolCall = api.SubagentToolCall
type SubagentRecord = api.SubagentRecord
type SubagentHistoryPage = api.SubagentHistoryPage

type SubagentOutputPage = api.SubagentOutputPage

type TaskSearchHit = api.TaskSearchHit
type TaskSearchPage = api.TaskSearchPage

const (
	MemoryScopeProject = api.MemoryScopeProject
	CommandIgnored     = api.CommandIgnored
	CommandHandled     = api.CommandHandled
	CommandContinue    = api.CommandContinue
)

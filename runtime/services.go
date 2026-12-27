package runtime

import (
	"nekocode/protocol"
	"nekocode/runtime/api"
)

// Application-facing contracts are declared in api so runner and service
// implementations can be built independently of the runtime engine.
type ModelSelection = api.ModelSelection
type ModelOption = api.ModelOption

const (
	SessionDefaultModel  = api.SessionDefaultModel
	SessionDefaultEffort = api.SessionDefaultEffort
)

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
type JevConfig = protocol.JevConfig
type ProviderConfig = api.ProviderConfig
type ModelConfig = api.ModelConfig
type ModelProfile = api.ModelProfile
type ModelSpec = api.ModelSpec
type ImageGenConfig = protocol.ImageGenConfig
type ImageUnderstandConfig = protocol.ImageUnderstandConfig
type MCPServerConfig = protocol.MCPServerConfig
type MCPServerSpec = api.MCPServerSpec
type PermissionsConfig = protocol.PermissionsConfig
type SandboxConfig = protocol.SandboxConfig
type WorkspaceConfig = protocol.WorkspaceConfig

type Runner = api.Runner
type WorktreeRequest = protocol.WorktreeRequest
type WorktreeResult = protocol.WorktreeResult
type RunnerFunc = api.RunnerFunc
type RunHost = protocol.RunHost
type RunImageSource = api.RunImageSource
type RunTextResetter = protocol.RunTextResetter
type CommandAction = protocol.CommandAction
type CommandResult = protocol.CommandResult
type CommandMenu = protocol.CommandMenu
type CommandMenuItem = protocol.CommandMenuItem
type CommandMenuAction = protocol.CommandMenuAction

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
	return api.TaskPageForDisplay(page, err)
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

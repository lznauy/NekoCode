package runtime

import (
	"nekocode/protocol"
	"nekocode/protocol/todo"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
)

const ProtocolVersion = core.ProtocolVersion

type BackgroundTask = core.BackgroundTask
type BackgroundDemand = core.BackgroundDemand
type BackgroundUsage = api.BackgroundUsage

type RunID = core.RunID

type SourceRef = core.SourceRef
type SenderRef = core.SenderRef
type Input = core.Input
type ImageAttachment = protocol.ImageAttachment

type RunStatus = core.RunStatus

const (
	RunIdle            = core.RunIdle
	RunRunning         = core.RunRunning
	RunWaitingApproval = core.RunWaitingApproval
	RunWaitingQuestion = core.RunWaitingQuestion
	RunDone            = core.RunDone
	RunFailed          = core.RunFailed
	RunCancelled       = core.RunCancelled
)

type EventType = core.EventType

const (
	EventInputAccepted          = core.EventInputAccepted
	EventSystemMessage          = core.EventSystemMessage
	EventAssistantDelta         = core.EventAssistantDelta
	EventAssistantReset         = core.EventAssistantReset
	EventAssistantMessage       = core.EventAssistantMessage
	EventReasoningDelta         = core.EventReasoningDelta
	EventPhaseChanged           = core.EventPhaseChanged
	EventCompaction             = core.EventCompaction
	EventToolStarted            = core.EventToolStarted
	EventToolBlocked            = core.EventToolBlocked
	EventToolPreview            = core.EventToolPreview
	EventToolCompleted          = core.EventToolCompleted
	EventSubAgentStarted        = core.EventSubAgentStarted
	EventSubAgentEnded          = core.EventSubAgentEnded
	EventSubAgentUpdated        = core.EventSubAgentUpdated
	EventTodosUpdated           = core.EventTodosUpdated
	EventInteractionQueue       = core.EventInteractionQueue
	EventApprovalRequested      = core.EventApprovalRequested
	EventApprovalResolved       = core.EventApprovalResolved
	EventQuestionRequested      = core.EventQuestionRequested
	EventQuestionResolved       = core.EventQuestionResolved
	EventRunStarted             = core.EventRunStarted
	EventInteractionModeChanged = core.EventInteractionModeChanged
	EventRunSummary             = core.EventRunSummary
	EventSubAgentOutput         = core.EventSubAgentOutput
	EventRunDone                = core.EventRunDone
	EventRunFailed              = core.EventRunFailed
	EventRunCancelled           = core.EventRunCancelled
	EventSessionChanged         = core.EventSessionChanged
	EventConnectorStatus        = core.EventConnectorStatus
	EventMetricsUpdated         = core.EventMetricsUpdated
	EventContextUpdated         = core.EventContextUpdated
)

type Event = core.Event
type EventFilter = core.EventFilter
type MessagePayload = core.MessagePayload
type DeltaPayload = core.DeltaPayload
type PhasePayload = core.PhasePayload
type CompactionPayload = protocol.CompactionEvent
type TodoItem = todo.Item

// LocalCommandResult and its values classify ExecuteLocalCommand outcomes.
type LocalCommandResult = protocol.LocalCommandResult

const (
	LocalCommandNotCommand   = protocol.LocalCommandNotCommand
	LocalCommandExecuted     = protocol.LocalCommandExecuted
	LocalCommandRequiresIdle = protocol.LocalCommandRequiresIdle
)

// MetricsSnapshot is independent from run lifecycle status.
type MetricsSnapshot = protocol.Metrics
type WorkspaceChanges = protocol.WorkspaceChanges
type CheckpointInfo = protocol.CheckpointInfo
type ToolPayload = core.ToolPayload
type InteractionQueuePayload = core.InteractionQueuePayload

type SubAgentPayload = core.SubAgentPayload
type SessionPayload = core.SessionPayload
type RunResult = core.RunResult

// ContextSegment describes one visible part of the active context window.
type ContextSegment = protocol.ContextSegment

// ContextSnapshot is the structured context status exposed by a Runner.
type ContextSnapshot = protocol.ContextSnapshot

// RetainsToolOutput forwards the display policy for existing runtime clients.
func RetainsToolOutput(name string) bool { return api.RetainsToolOutput(name) }

type ApprovalStatus = core.ApprovalStatus

const (
	ApprovalPending  = core.ApprovalPending
	ApprovalApproved = core.ApprovalApproved
	ApprovalRejected = core.ApprovalRejected
	ApprovalExpired  = core.ApprovalExpired
)

type ConfirmKind = protocol.ConfirmKind
type ApprovalScope = protocol.ApprovalScope
type ApprovalContext = protocol.ApprovalContext

const (
	ConfirmKindPermission = protocol.ConfirmKindPermission
	ApprovalScopeOnce     = protocol.ApprovalScopeOnce
	ApprovalScopeProject  = protocol.ApprovalScopeProject
)

type ConfirmRequest = protocol.ConfirmRequest
type ConfirmReply = protocol.ConfirmReply
type ApprovalDecision = core.ApprovalDecision
type ApprovalView = core.ApprovalView
type ConnectorRuntime = core.ConnectorRuntime
type RunSnapshot = core.RunSnapshot

type ToolStatus = core.ToolStatus

const (
	ToolRunning     = core.ToolRunning
	ToolDone        = core.ToolDone
	ToolBlocked     = core.ToolBlocked
	ToolInterrupted = core.ToolInterrupted
)

type ToolView = core.ToolView
type SubAgentView = core.SubAgentView
type ConnectorStatusPayload = core.ConnectorStatusPayload
type ConnectView = core.ConnectView
type ConnectorView = core.ConnectorView
type ConnectorDeviceView = core.ConnectorDeviceView

type QuestionStatus = core.QuestionStatus

const (
	QuestionPending  = core.QuestionPending
	QuestionAnswered = core.QuestionAnswered
	QuestionRejected = core.QuestionRejected
)

type QuestionView = core.QuestionView
type QuestionOption = protocol.QuestionOption
type QuestionItem = protocol.QuestionItem
type QuestionReply = protocol.QuestionReply
type QuestionRequest = protocol.QuestionRequest

type ErrorCode = api.ErrorCode
type ProtocolError = api.ProtocolError

const (
	OpScopedSessionNavigation = api.OpScopedSessionNavigation
	ErrorInvalidInput         = api.ErrorInvalidInput
	ErrorClosed               = api.ErrorClosed
	ErrorBusy                 = api.ErrorBusy
	ErrorNotFound             = api.ErrorNotFound
	ErrorConflict             = api.ErrorConflict
	ErrorUnsupported          = api.ErrorUnsupported
)

type RunSummary = protocol.RunSummary
type SubAgentOutput = protocol.SubAgentOutput

// BackgroundSettlement summarizes one successful scheduler read.
func BackgroundSettlement(tasks []BackgroundTask) string { return core.Settlement(tasks) }

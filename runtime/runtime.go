// Package runtime assembles the foreground and background controllers used by the interaction surfaces.
package runtime

import (
	"context"

	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/background"
	"nekocode/runtime/internal/connectors"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/eventbus"
	"nekocode/runtime/internal/foreground"
	"nekocode/runtime/internal/observation"
)

type CancellationState = foreground.CancellationState
type CapabilityManifest = core.CapabilityManifest
type Connector = foreground.Connector
type ConnectorFactory = foreground.ConnectorFactory
type InteractionMode = api.InteractionMode
type ObserveOverview = observation.ObserveOverview
type ObservedRunDetail = observation.ObservedRunDetail
type ObservedRunFilter = observation.ObservedRunFilter
type ObservedRunState = observation.ObservedRunState
type ObservedRunSummary = observation.ObservedRunSummary
type RunCancellation = foreground.RunCancellation
type RunStats = observation.RunStats
type runs = foreground.Runtime
type observations = observation.Reader
type tasks = coordination.TaskControl

// Runtime is the shared entry point for run control, task management and observation.
type Runtime struct {
	*runs
	tasks
	observations
}
type RuntimeState = core.RuntimeState
type RuntimeStatus = core.RuntimeStatus
type SessionSettings = foreground.SessionSettings
type SubagentAttemptReader = foreground.SubagentAttemptReader
type SubagentOutputReader = foreground.SubagentOutputReader
type SubagentReader = foreground.SubagentReader
type ToolActivity = observation.ToolActivity

const MaxImageAttachments = protocol.MaxImageAttachments

const (
	ObserveWindow        = observation.ObserveWindow
	ObserveRunLimit      = observation.ObserveRunLimit
	ObservedIdle         = observation.ObservedIdle
	ObservedRunning      = observation.ObservedRunning
	ObservedWaiting      = observation.ObservedWaiting
	ObservedDone         = observation.ObservedDone
	ObservedFailed       = observation.ObservedFailed
	ObservedCancelled    = observation.ObservedCancelled
	CancellationAbsent   = foreground.CancellationAbsent
	CancellationQueued   = foreground.CancellationQueued
	CancellationStarted  = foreground.CancellationStarted
	CancellationTerminal = foreground.CancellationTerminal
	RuntimeReady         = core.RuntimeReady
	RuntimeBusy          = core.RuntimeBusy
	RuntimeClosed        = core.RuntimeClosed
)

// New wires the run controller, task scheduler and observation reader to one application.
func New(runner Runner, services ServiceGroups) *Runtime {
	rt := &Runtime{}
	rt.runs, rt.tasks = foreground.Assemble(runner, services, eventbus.NewEventBus(), connectors.NewManager(rt), background.New)
	rt.observations = observation.New(rt.runs)
	return rt
}

// BindRecordedSession also accepts an absent runtime during session setup.
func (r *Runtime) BindRecordedSession(sessionID string) {
	if r != nil {
		r.runs.BindRecordedSession(sessionID)
	}
}

func InputWithImageAttachments(text string, images []ImageAttachment, vision bool) string {
	return protocol.InputWithImageAttachments(text, images, vision)
}
func ValidImageAttachments(text string, images []ImageAttachment) []ImageAttachment {
	return protocol.ValidImageAttachments(text, images)
}
func VisibleInputText(text string) string          { return protocol.VisibleInputText(text) }
func RunStateOf(status RunStatus) ObservedRunState { return observation.RunStateOf(status) }
func SummarizeObservedRun(run RunSnapshot) ObservedRunSummary {
	return observation.SummarizeObservedRun(run)
}
func RedactInputText(input string) string                 { return foreground.RedactInputText(input) }
func WithDetachedRun(ctx context.Context) context.Context { return foreground.WithDetachedRun(ctx) }

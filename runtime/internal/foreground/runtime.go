// Package foreground owns foreground run admission, cancellation and session changes.
package foreground

import (
	"context"
	"sync"
	"sync/atomic"

	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/broker"
	"nekocode/runtime/internal/commands"
	"nekocode/runtime/internal/connectors"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/eventbus"
	"nekocode/runtime/internal/history"
	"nekocode/runtime/internal/recording"
	"nekocode/runtime/internal/runcontrol"
	"nekocode/runtime/internal/runstore"
)

// Runtime coordinates the foreground lifecycle and exposes application operations.
type Runtime struct {
	runner     api.Runner
	services   api.ServiceGroups
	events     *eventbus.EventBus
	approvals  *broker.ApprovalBroker
	questions  *broker.QuestionBroker
	connectors *connectors.Manager
	runs       *runstore.RunStore
	recorder   *recording.EventRecorder
	commands   commands.Registry
	background coordination.Tasks

	mu            sync.Mutex
	mutationMu    runcontrol.Gate
	recordingMu   runcontrol.Gate
	mutating      bool
	turn          foregroundTurn
	goalTurn      core.RunID // most recent model turn accepted in the foreground session
	latestMetrics protocol.Metrics
	nextRun       uint64
	closed        bool
	closeOnce     sync.Once
	closeErr      error
	contextView   contextView
	history       *history.Archive

	sessionSelectionSequence atomic.Uint64
	sessionRestoreFailed     bool
	sessionDrafts            map[string]func() error
}

var (
	_ core.ConnectorRuntime = (*Runtime)(nil)
)

// Assemble constructs a runtime from a runner and explicit, domain-grouped services.
func Assemble[T coordination.Tasks](runner api.Runner, services api.ServiceGroups, events *eventbus.EventBus, manager *connectors.Manager, tasks func(coordination.Host) T) (*Runtime, T) {
	if runner == nil {
		panic("runtime: nil runner")
	}
	validateServices(services)
	rt := &Runtime{
		mutationMu:  runcontrol.NewGate(),
		recordingMu: runcontrol.NewGate(),
		runner:      runner,
		services:    services,
		events:      events,
		connectors:  manager,
		runs:        runstore.NewRunStore(0),
		turn:        foregroundTurn{status: core.RunIdle},
	}
	rt.history = history.New(rt.runs, events)
	events.AddOrderedObserver(rt.runs.Record)
	events.AddOrderedObserver(rt.recordStatus)
	rt.approvals = broker.NewApprovalBroker(events, core.SourceRef{Kind: "runtime"}, rt.currentRunID)
	rt.questions = broker.NewQuestionBroker(events, core.SourceRef{Kind: "runtime"}, rt.currentRunID)
	background := tasks(rt.taskHost())
	rt.background = background
	return rt, background
}

func validateServices(services api.ServiceGroups) {
	requireCompleteService("modes", services.Modes.Current != nil, services.Modes.Options != nil, services.Modes.Set != nil, services.Modes.Resolve != nil)
	requireCompleteService("commands", services.Commands.ExecuteCommand != nil, services.Commands.CommandMenu != nil)
	requireCompleteService("context", services.Context.ContextSnapshot != nil, services.Context.MemoryView != nil)
	requireCompleteService("config", services.Config.ConfigView != nil, services.Config.ResolveModelProfile != nil, services.Config.ApplyConfig != nil)
	requireCompleteService("sessions", services.Sessions.CurrentSessionID != nil, services.Sessions.ListSessions != nil, services.Sessions.SessionMessages != nil)
}

func requireCompleteService(name string, present ...bool) {
	count := 0
	for _, ok := range present {
		if ok {
			count++
		}
	}
	if count != 0 && count != len(present) {
		panic("runtime: incomplete " + name + " services")
	}
}

func (r *Runtime) registerConnectorCommands() {
	r.commands.Register("connect", "Configure or connect a messaging channel", func(ctx context.Context, args []string) (string, error) {
		return r.connectors.Handle(ctx, args)
	})
	r.commands.Register("disconnect", "Disconnect a messaging channel", func(ctx context.Context, args []string) (string, error) {
		connName := ""
		if len(args) > 0 {
			connName = args[0]
		}
		resp, err := r.connectors.Disconnect(connName)
		if err == nil && connName != "" {
			resp = ""
		}
		return resp, err
	})
}

func (r *Runtime) currentRunID() core.RunID {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.turn.id
}

func (r *Runtime) ensureOpen() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return api.NewError(api.ErrorClosed, "", "closed")
	}
	return nil
}

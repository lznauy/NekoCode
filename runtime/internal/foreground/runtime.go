// Package foreground owns foreground run admission, cancellation and session changes.
package foreground

import (
	"context"
	"sync"

	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/broker"
	"nekocode/runtime/internal/connectors"
	"nekocode/runtime/internal/coordination"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/eventbus"
	"nekocode/runtime/internal/history"
	"nekocode/runtime/internal/observation"
	"nekocode/runtime/internal/recording"
	"nekocode/runtime/internal/runcontrol"
	"nekocode/runtime/internal/runstore"
)

// Runtime coordinates the foreground lifecycle and exposes application operations.
type Runtime struct {
	runner     api.Runner
	services   api.ServiceGroups // fixed at assembly, callbacks run outside mu
	events     *eventbus.EventBus
	approvals  *broker.ApprovalBroker
	questions  *broker.QuestionBroker
	connectors *connectors.Manager
	runs       *runstore.RunStore
	recorder   *recording.EventRecorder
	background coordination.Tasks

	mu             sync.Mutex
	mutationMu     runcontrol.Gate
	recordingMu    runcontrol.Gate
	cancelMutation context.CancelFunc // non-nil while a host mutation owns admission
	turn           foregroundTurn
	goalTurn       core.RunID // most recent model turn accepted in the foreground session
	latestMetrics  protocol.Metrics
	nextRun        uint64
	closed         bool
	closeOnce      sync.Once
	closeErr       error
	contextView    contextView
	history        *history.Archive

	sessionRestoreFailed bool
	sessionDrafts        map[string]func() error
}

var (
	_ core.ConnectorRuntime = (*Runtime)(nil)
)

// Assemble constructs a runtime from a runner and explicit, domain-grouped services.
func Assemble[T coordination.Tasks](runner api.Runner, services api.ServiceGroups, events *eventbus.EventBus, manager *connectors.Manager, tasks func(coordination.Host) T) (*Runtime, T, observation.Reader) {
	if runner == nil {
		panic("runtime: nil runner")
	}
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
	return rt, background, observation.New(rt, rt.history)
}

func (r *Runtime) currentRunID() core.RunID {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.turn.id
}

func (r *Runtime) isClosed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closed
}

func (r *Runtime) ensureOpen() error {
	if r.isClosed() {
		return api.NewError(api.ErrorClosed, "", "closed")
	}
	return nil
}

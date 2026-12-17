package foreground

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/connectors"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/observation"
)

type observedConnector struct {
	statusPublishingConnector
	views int
}

func (c *observedConnector) ConnectorStatusView() core.ConnectorView {
	c.views++
	return core.ConnectorView{Running: true}
}

func TestConnectorCapabilityUsesRegistrationsOnly(t *testing.T) {
	rt := New(&testBot{}, api.ServiceGroups{})
	defer testutil.Cleanup(t, rt.Close)
	conn := &observedConnector{statusPublishingConnector: statusPublishingConnector{rt: rt}}
	register := func(core.ConnectorRuntime) connectors.Connector { return conn }
	check := func(want bool) {
		t.Helper()
		caps := rt.Status().Capabilities
		if caps.Connectors != want || caps.Commands != want || caps.CommandMenu != want || rt.IsSlashCommand("/im") != want {
			t.Errorf("registration=%t, capabilities=%+v, /im=%t", want, caps, rt.IsSlashCommand("/im"))
		}
	}
	rt.RegisterConnector(" ", register)
	rt.RegisterConnector("missing", nil)
	check(false)
	rt.RegisterConnector("demo", register)
	check(true)
	if _, err := rt.Connect(t.Context(), "demo", nil); err != nil {
		t.Fatal(err)
	}
	rt.RegisterConnector("other", register)
	observer := observation.New(rt, rt.history)
	overview := observer.ObservedOverview()
	_ = observer.Prometheus()
	if overview.Capabilities != overview.Runtime.Capabilities || !overview.Capabilities.Connectors || conn.views != 0 {
		t.Errorf("observing runtime polled connector status %d times, overview=%+v", conn.views, overview)
	}
	if view := rt.ConnectView(); len(view.Connectors) != 2 || !view.Connectors[0].Running || conn.views != 1 {
		t.Errorf("explicit view = %+v, calls=%d", view, conn.views)
	}
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	rt.RegisterConnector("late", register)
	check(false)
}

func TestObservationOmitsFreeText(t *testing.T) {
	rt := newTestRuntime(&testBot{})
	defer testutil.Cleanup(t, rt.Close)
	reader := observation.New(rt, rt.history)
	if got := reader.ObservedSourceKinds(); got == nil || len(got) != 0 {
		t.Fatalf("empty sources must encode as an array: %#v", got)
	}
	rt.events.Publish(core.Event{RunID: "run_private", Type: core.EventTodosUpdated, Payload: []protocol.TodoItem{{Content: "private task text"}}})
	rt.events.Publish(core.Event{RunID: "run_private", Type: core.EventRunFailed, Payload: core.RunResult{Error: "private error text"}})
	detail, ok := reader.ObservedRun("run_private")
	if !ok {
		t.Fatal("missing run")
	}
	data, err := json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "private task text") || strings.Contains(string(data), "private error text") {
		t.Fatalf("observation leaks free text: %s", data)
	}
}

func TestObservationReturnsDetachedActivity(t *testing.T) {
	rt := newTestRuntime(&testBot{})
	defer testutil.Cleanup(t, rt.Close)
	reader := observation.New(rt, rt.history)
	when := time.Unix(100, 0)
	for _, event := range []core.Event{
		{Type: core.EventRunStarted},
		{Type: core.EventToolBlocked, Payload: core.ToolPayload{CallID: "c", ToolName: "read"}},
		{Type: core.EventSubAgentEnded, Payload: core.SubAgentPayload{ID: "child", Status: "done", Skills: []string{"review"}}},
		{Type: core.EventRunDone},
	} {
		event.RunID, event.Time = "test", when
		rt.runs.Record(event)
	}
	rows := reader.ObservedRuns(observation.ObservedRunFilter{Limit: 1})
	if len(rows) != 1 || rows[0].ToolErrors != 1 || rows[0].FinishedAt == nil {
		t.Fatalf("summary = %+v", rows)
	}
	*rows[0].FinishedAt = time.Time{}
	detail, ok := reader.ObservedRun("")
	if !ok || detail.Run.FinishedAt == nil || !detail.Run.FinishedAt.Equal(when) ||
		len(detail.Tools) != 1 || detail.Tools[0].FinishedAt == nil ||
		len(detail.SubAgents) != 1 || detail.SubAgents[0].FinishedAt == nil || len(detail.SubAgents[0].Skills) != 1 {
		t.Fatalf("current run detail = %+v", detail)
	}
	*detail.Run.FinishedAt = time.Time{}
	*detail.Tools[0].FinishedAt = time.Time{}
	*detail.SubAgents[0].FinishedAt = time.Time{}
	detail.SubAgents[0].Skills[0] = "changed"
	got, _ := rt.LookupRun("test")
	if !got.FinishedAt.Equal(when) || !got.Tools[0].FinishedAt.Equal(when) ||
		!got.SubAgents[0].FinishedAt.Equal(when) || got.SubAgents[0].Skills[0] != "review" {
		t.Fatalf("reader mutated cached data: %+v", got)
	}
}

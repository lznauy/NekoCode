package foreground

import (
	"encoding/json"
	"strings"
	"testing"

	"nekocode/protocol"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/observation"
)

func TestObservationOmitsFreeText(t *testing.T) {
	rt := newTestRuntime(&testBot{})
	defer rt.Close()
	rt.events.Publish(core.Event{RunID: "run_private", Type: core.EventTodosUpdated, Payload: []protocol.TodoItem{{Content: "private task text"}}})
	rt.events.Publish(core.Event{RunID: "run_private", Type: core.EventRunFailed, Payload: core.RunResult{Error: "private error text"}})
	detail, ok := observation.New(rt).ObservedRun("run_private")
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

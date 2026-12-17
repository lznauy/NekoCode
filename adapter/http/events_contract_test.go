package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"testing"

	"nekocode/internal/testutil/eventcontract"
	rt "nekocode/runtime"
)

func TestSSELifecycleContract(t *testing.T) {
	for _, scenario := range eventcontract.Scenarios() {
		t.Run(scenario.Name, func(t *testing.T) {
			for _, ev := range scenario.Events {
				w := httptest.NewRecorder()
				if err := writeSSE(w, ev); err != nil {
					t.Fatal(err)
				}
				data, err := json.Marshal(ev)
				if err != nil {
					t.Fatal(err)
				}
				want := "event: " + string(ev.Type) + "\ndata: " + string(data) + "\n\n"
				if w.Body.String() != want {
					t.Fatalf("unexpected event frame %q", w.Body.String())
				}
			}
		})
	}
}

func TestSSEValidatesBeforeWriting(t *testing.T) {
	for _, ev := range []rt.Event{
		{ID: "evt_1", Type: rt.EventRunDone, Payload: rt.DeltaPayload{Delta: "private"}},
		{ID: "evt_2", Type: rt.EventAssistantReset, Payload: "private"},
	} {
		w := httptest.NewRecorder()
		if err := writeSSE(w, ev); err == nil || w.Body.Len() != 0 {
			t.Errorf("invalid %s wrote %d bytes, err=%v", ev.Type, w.Body.Len(), err)
		}
	}
	w := httptest.NewRecorder()
	if err := writeSSE(w, rt.Event{ID: "evt_3", Type: "future", Payload: 42}); err != nil || !bytes.HasPrefix(w.Body.Bytes(), []byte("id: evt_3\nevent: future\ndata: ")) {
		t.Fatalf("extension event: %v %s", err, w.Body)
	}
}

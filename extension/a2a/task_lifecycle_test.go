package a2a

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	wire "github.com/a2aproject/a2a-go/v2/a2a"

	"nekocode/protocol"
)

func TestTerminalObservationWhileCancellingOrReplying(t *testing.T) {
	for _, tc := range []struct {
		name, action string
		wantWrites   int32
		wantError    error
	}{
		{"finished before cancel", "cancel", 1, nil},
		{"finished during cancel", "cancel", 2, nil},
		{"finished during reply", "reply", 1, nil},
		{"finished on receipt of reply", "reply", 2, nil},
		{"reply declined while still waiting", "reply", 2, wire.ErrUnsupportedOperation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const waiting = `{"id":"job","contextId":"ctx","status":{"state":"TASK_STATE_INPUT_REQUIRED","message":{"role":"ROLE_AGENT","messageId":"question","parts":[{"text":"Which build?"}]}}}`
			const done = `{"id":"job","contextId":"ctx","status":{"state":"TASK_STATE_COMPLETED"},"artifacts":[{"artifactId":"report","parts":[{"text":"final report"}]}]}`
			var completed atomic.Bool
			var reads, writes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/card":
					_, _ = fmt.Fprintf(w, `{"supportedInterfaces":[{"protocolBinding":"HTTP+JSON","protocolVersion":"1.0","url":"http://%s"}]}`, r.Host)
				case "/message:send":
					if writes.Add(1) == 2 {
						completed.Store(tc.wantError == nil)
						w.WriteHeader(http.StatusBadRequest)
						_, _ = fmt.Fprint(w, `{"error":{"code":400,"status":"FAILED_PRECONDITION","message":"reply declined","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"UNSUPPORTED_OPERATION","domain":"a2a-protocol.org"}]}}`)
						return
					}
					_, _ = fmt.Fprintf(w, `{"task":%s}`, waiting)
				case "/tasks/job":
					reads.Add(1)
					if completed.Load() {
						_, _ = fmt.Fprint(w, done)
					} else {
						_, _ = fmt.Fprint(w, waiting)
					}
				case "/tasks/job:cancel":
					writes.Add(1)
					completed.Store(true)
					w.WriteHeader(http.StatusBadRequest)
					_, _ = fmt.Fprint(w, `{"error":{"code":400,"status":"FAILED_PRECONDITION","message":"already finished","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"TASK_NOT_CANCELABLE","domain":"a2a-protocol.org"}]}}`)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
				}
			}))
			defer server.Close()
			home := t.TempDir()
			current := func() string { return "session" }
			m := New(home, current, func(protocol.QuestionRequest) protocol.QuestionReply {
				if tc.name == "finished during reply" {
					completed.Store(true)
				}
				return protocol.QuestionReply{Answers: [][]string{{"build"}}}
			})
			configure(t, m, map[string]agentConfig{"peer": {CardURL: server.URL + "/card"}})
			out, err := m.dispatch(t.Context(), "peer", sendInput{text: "build"})
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "finished before cancel" {
				completed.Store(true)
			}
			got, err := m.task(t.Context(), tc.action, out.Ref)
			if tc.wantError != nil {
				if !errors.Is(err, tc.wantError) || got.Task != nil || writes.Load() != tc.wantWrites || reads.Load() != 3 {
					t.Fatalf("declined reply: %+v err=%v writes=%d reads=%d", got, err, writes.Load(), reads.Load())
				}
				return
			}
			if err != nil || got.Task == nil || got.Task.Status.State != wire.TaskStateCompleted || writes.Load() != tc.wantWrites {
				t.Fatalf("terminal %s: %+v err=%v modifying requests=%d", tc.action, got, err, writes.Load())
			}
			before := reads.Load()
			reopened := New(home, current, nil)
			for _, retry := range []string{"status", "cancel", "reply"} {
				got, err = reopened.task(t.Context(), retry, out.Ref)
				if err != nil || !got.Saved || got.Task == nil || len(got.Task.Artifacts) != 1 || reads.Load() != before || writes.Load() != tc.wantWrites {
					t.Fatalf("%s did not recover the terminal result locally: %+v %v", retry, got, err)
				}
			}
		})
	}
}

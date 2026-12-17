package acp

import (
	"context"
	"encoding/json"
	"net"
	"sync"
	"testing"
	"time"

	"nekocode/internal/testutil"
	rt "nekocode/runtime"
)

func TestCancel(t *testing.T) {
	backend := &fakeBackend{}
	cancelled := false
	s := &server{backend: backend, active: &activeTurn{sessionID: "session-1", runID: "run-1", cancel: func() { cancelled = true }}}
	if rpcErr := s.cancel(t.Context(), json.RawMessage(`{"sessionId":"other"}`)); rpcErr != nil || cancelled || backend.cancelled != "" {
		t.Fatalf("unrelated cancellation: %v, local=%v, run=%q", rpcErr, cancelled, backend.cancelled)
	}
	if rpcErr := s.cancel(t.Context(), json.RawMessage(`{"sessionId":"session-1"}`)); rpcErr != nil {
		t.Fatal(rpcErr)
	}
	if !cancelled || backend.cancelled != "run-1" {
		t.Fatalf("cancelled = %v, runID = %q", cancelled, backend.cancelled)
	}
}

type lateStartBackend struct {
	fakeBackend
	onStart func()
}

func (b *lateStartBackend) StartRun(context.Context, rt.Input) (rt.RunID, error) {
	b.onStart()
	return "late", nil
}

func (b *lateStartBackend) CancelRun(ctx context.Context, id rt.RunID) error {
	b.events <- rt.Event{RunID: id, Type: rt.EventRunCancelled, Payload: rt.RunResult{}}
	return b.fakeBackend.CancelRun(ctx, id)
}

func TestCancelBeforeRunAssignment(t *testing.T) {
	b := &lateStartBackend{fakeBackend: fakeBackend{current: "A", events: make(chan rt.Event, 2)}}
	s := &server{backend: b}
	params := json.RawMessage(`{"sessionId":"A","prompt":[{"type":"text","text":"hello"}]}`)
	b.onStart = func() {
		if _, failure := s.prompt(t.Context(), params, func() {}); failure == nil || failure.Code != -32000 {
			t.Fatalf("overlapping prompt: %v", failure)
		}
		if err := s.cancel(t.Context(), json.RawMessage(`{"sessionId":"A"}`)); err != nil || b.cancelled != "" {
			t.Fatalf("early cancel: %v, run=%q", err, b.cancelled)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	result, failure := s.prompt(ctx, params, func() {})
	if failure != nil || result.(map[string]any)["stopReason"] != "cancelled" || b.cancelled != "late" || !b.waited || s.active != nil {
		t.Fatalf("result=%v, error=%v, cancelled=%q, waited=%v", result, failure, b.cancelled, b.waited)
	}
}

// A client can cancel immediately, without waiting for a session update.
// Hold the session lock as a previous configuration change would.
func TestCancelWhilePromptWaitsForSession(t *testing.T) {
	client, conn := net.Pipe()
	defer testutil.Cleanup(t, conn.Close)
	defer testutil.Cleanup(t, client.Close)
	testutil.Check(t, client.SetDeadline(time.Now().Add(5*time.Second)))
	b := &fakeBackend{current: "A", events: make(chan rt.Event, 2)}
	s := &server{backend: b, conn: newConnection(conn), initialized: true}
	s.sessionMu.Lock()
	release := sync.OnceFunc(s.sessionMu.Unlock)
	defer release()
	done := make(chan error, 1)
	go func() { done <- s.conn.serve(t.Context(), conn, s.handle) }()
	frames := `{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"sessionId":"A","prompt":[{"type":"text","text":"skip"}]}}
{"jsonrpc":"2.0","id":2,"method":"session/cancel","params":{"sessionId":"A"}}
`
	_, err := client.Write([]byte(frames))
	testutil.Check(t, err)
	dec := json.NewDecoder(client)
	var ack, reply message
	testutil.Check(t, dec.Decode(&ack))
	if string(ack.ID) != "2" || ack.Error != nil {
		t.Fatalf("cancel acknowledgement: %+v", ack)
	}
	release()
	for {
		reply = message{}
		testutil.Check(t, dec.Decode(&reply))
		if reply.Method != "session/update" {
			break
		}
	}
	testutil.Cleanup(t, client.Close)
	testutil.Check(t, <-done)
	if string(reply.ID) != "1" || string(reply.Result) != `{"stopReason":"cancelled"}` || b.input.Text != "" {
		t.Fatalf("prompt response=%s, method=%q, backend input=%q", reply.Result, reply.Method, b.input.Text)
	}
}

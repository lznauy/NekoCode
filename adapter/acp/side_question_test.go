package acp

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	"nekocode/internal/testutil"
	rt "nekocode/runtime"
)

type sideTestBackend struct {
	fakeBackend
	mainStarted chan struct{}
	asking      chan context.Context
}

func (b *sideTestBackend) StartRun(_ context.Context, input rt.Input) (rt.RunID, error) {
	b.input = input
	close(b.mainStarted)
	return "main", nil
}
func (b *sideTestBackend) PrepareSideQuestion(id, q string) (func(context.Context) (string, error), error) {
	return func(ctx context.Context) (string, error) {
		if q == "wait" {
			b.asking <- ctx
			<-ctx.Done()
			return "late reply", nil
		}
		return id + " " + q, nil
	}, nil
}

func TestSideQuestionWireDuringPrompt(t *testing.T) {
	b := &sideTestBackend{fakeBackend: fakeBackend{current: "A", events: make(chan rt.Event, 1)}, mainStarted: make(chan struct{}), asking: make(chan context.Context, 1)}
	client, agent := net.Pipe()
	defer testutil.Cleanup(t, client.Close)
	defer testutil.Cleanup(t, agent.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	testutil.Check(t, client.SetDeadline(time.Now().Add(5*time.Second)))
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, agent, agent, b, "/workspace") }()
	enc, dec := json.NewEncoder(client), json.NewDecoder(client)
	send := func(id int, method string, params any) {
		t.Helper()
		if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "method": method, "id": id, "params": params}); err != nil {
			t.Fatal(err)
		}
	}
	receive := func() message {
		t.Helper()
		var msg message
		if err := dec.Decode(&msg); err != nil {
			t.Fatal(err)
		}
		return msg
	}
	send(1, "initialize", map[string]int{"protocolVersion": 1})
	if m := receive(); !strings.Contains(string(m.Result), sideMethod) {
		t.Fatalf("missing capability: %s", m.Result)
	}
	send(2, "session/prompt", json.RawMessage(`{"sessionId":"A","prompt":[{"type":"text","text":"main"}]}`))
	select {
	case <-b.mainStarted:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	send(3, sideMethod, sideParams{SessionID: "A", Text: "status?"})
	if m := receive(); string(m.ID) != "3" || string(m.Result) != `{"answer":"A status?"}` {
		t.Fatalf("unexpected update or response: %+v %s", m, m.Result)
	}
	p := sideParams{SessionID: "A", QuestionID: "one", Question: "wait"}
	send(4, sideMethod, p)
	var sideCtx context.Context
	select {
	case sideCtx = <-b.asking:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	send(5, sideMethod, p)
	if m := receive(); m.Error == nil || m.Error.Code != -32000 {
		t.Fatal("second concurrent side accepted")
	}
	send(6, cancelSideMethod, sideParams{SessionID: "A", QuestionID: "stale"})
	if m := receive(); string(m.Result) != `{"cancelled":false}` || sideCtx.Err() != nil {
		t.Fatal("stale cancellation matched")
	}
	send(7, cancelSideMethod, p)
	replies := map[string]message{}
	for range 2 {
		m := receive()
		replies[string(m.ID)] = m
	}
	if r := replies["4"]; r.Error == nil || r.Error.Code != -32800 || string(replies["7"].Result) != `{"cancelled":true}` {
		t.Fatal("late answer survived cancellation")
	}
	// The client has no signal that registration completed. Send both
	// frames together without waiting for the backend to start.
	frames := `{"jsonrpc":"2.0","id":8,"method":"_session/side_question","params":{"sessionId":"A","questionId":"two","question":"wait"}}
{"jsonrpc":"2.0","id":9,"method":"_session/cancel_side_question","params":{"sessionId":"A","questionId":"two"}}
`
	if _, err := client.Write([]byte(frames)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		m := receive()
		replies[string(m.ID)] = m
	}
	if r := replies["8"]; r.Error == nil || r.Error.Code != -32800 || string(replies["9"].Result) != `{"cancelled":true}` {
		t.Fatalf("immediate cancellation failed: %v, %s", r.Error, replies["9"].Result)
	}
	b.events <- rt.Event{RunID: "main", Type: rt.EventRunDone, Payload: rt.RunResult{Output: "done"}}
	for {
		m := receive()
		if m.Method == "session/update" {
			continue
		}
		if string(m.ID) != "2" || !strings.Contains(string(m.Result), "end_turn") {
			t.Fatalf("main result %s %v", m.Result, m.Error)
		}
		break
	}
	testutil.Cleanup(t, client.Close)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if b.cancelled != "" || b.input.Text != "main" || !b.waited {
		t.Fatal("main run disturbed")
	}
}

func TestSideQuestionScope(t *testing.T) {
	legacy := &server{backend: &fakeBackend{}}
	result, _ := legacy.initialize(json.RawMessage(`{"protocolVersion":1}`))
	if result.(initializeResponse).Meta != nil {
		t.Fatal("legacy backend advertised side questions")
	}
	if _, e := legacy.handle(t.Context(), sideMethod, nil, func() {}); e == nil || e.Code != -32601 {
		t.Fatal("legacy backend accepted question")
	}
	for _, reason := range []string{"switch", "disconnect"} {
		t.Run(reason, func(t *testing.T) {
			b := &sideTestBackend{fakeBackend: fakeBackend{current: "A"}, asking: make(chan context.Context, 1)}
			s := &server{initialized: true, backend: b, cwd: "/workspace", bindings: make(map[string]sessionBinding)}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			for _, q := range []sideParams{{SessionID: "B", Question: "test"}, {SessionID: "A", Question: " "}, {SessionID: "A", Question: strings.Repeat("x", 4097)}} {
				raw, _ := json.Marshal(q)
				if _, e := s.handle(ctx, sideMethod, raw, func() {}); e == nil || e.Code != -32602 {
					t.Fatal("invalid scope or question accepted")
				}
			}
			done := make(chan *wireError, 1)
			go func() {
				_, e := s.handle(ctx, sideMethod, json.RawMessage(`{"sessionId":"A","question":"wait"}`), func() {})
				done <- e
			}()
			select {
			case <-b.asking:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if reason == "switch" {
				if _, e := s.handle(ctx, "session/new", json.RawMessage(`{"cwd":"/workspace","mcpServers":[]}`), func() {}); e != nil {
					t.Fatal(e)
				}
			} else {
				cancel()
			}
			if e := <-done; e == nil || e.Code != -32800 || s.side != nil {
				t.Fatalf("stale request: %+v", e)
			}
		})
	}
}

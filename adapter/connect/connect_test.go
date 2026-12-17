package connect

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"nekocode/internal/testutil"
	controlruntime "nekocode/runtime"
)

type stopCommandRuntime struct {
	controlruntime.ConnectorRuntime
	cancelErr error
}

func (s stopCommandRuntime) CancelRun(context.Context, controlruntime.RunID) error {
	return s.cancelErr
}

func TestStopCommandReportsRuntimeResult(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{{nil, "已请求停止。"}, {context.DeadlineExceeded, "错误: context deadline exceeded"}} {
		handler := CommandHandler{RT: stopCommandRuntime{cancelErr: tc.err}}
		reply, handled := handler.Handle(t.Context(), "/stop")
		if !handled || reply != tc.want {
			t.Fatalf("cancel returned %v, /stop replied %q, handled=%v", tc.err, reply, handled)
		}
	}
}

func TestBaseLifecycle(t *testing.T) {
	base := NewBase(nil, "test", "Test")
	ctx, generation := base.Start(context.Background())
	if !base.IsRunning() || generation != 1 {
		t.Fatalf("Start state = running:%v generation:%d", base.IsRunning(), generation)
	}
	if err := base.Stop(); err != nil {
		t.Fatal(err)
	}
	if base.IsRunning() {
		t.Fatal("Stop left connector running")
	}
	select {
	case <-ctx.Done():
	default:
		t.Fatal("Stop did not cancel connector context")
	}
}

func TestBaseGenerationGuard(t *testing.T) {
	base := NewBase(nil, "test", "Test")
	_, gen1 := base.Start(context.Background())
	_, gen2 := base.Start(context.Background())

	// A stale generation (from an older Start) must not clear the state.
	base.MarkStopped(gen1)
	if !base.IsRunning() {
		t.Fatal("stale generation should not clear running state")
	}

	base.MarkStopped(gen2)
	if base.IsRunning() {
		t.Fatal("current generation should clear running state")
	}
}

func TestNaturalStopCancelsAllLoopsOfOnlyItsGeneration(t *testing.T) {
	b := NewBase(nil, "test", "Test")
	first, g1 := b.Start(t.Context())
	second, g2 := b.Start(t.Context())
	b.MarkStopped(g1)
	if first.Err() == nil || second.Err() != nil {
		t.Fatalf("stale completion: old=%v new=%v", first.Err(), second.Err())
	}
	b.MarkStopped(g2)
	if second.Err() == nil || b.IsRunning() {
		t.Fatal("natural stop left sibling loops active")
	}
}

type closingEventRuntime struct {
	menuRuntime
	first chan controlruntime.Event
	calls atomic.Int32
}

func (r *closingEventRuntime) Events(context.Context, controlruntime.EventFilter) (<-chan controlruntime.Event, error) {
	if r.calls.Add(1) == 1 {
		return r.first, nil
	}
	return nil, context.Canceled
}

type deliveryProbe chan Intent

func (deliveryProbe) Caps() Capabilities { return Capabilities{} }
func (p deliveryProbe) Post(_ context.Context, intent Intent) error {
	p <- intent
	return nil
}

func TestStartDispatchDeliversFirstResultAndStopsAfterRuntimeCloses(t *testing.T) {
	runtime := &closingEventRuntime{first: make(chan controlruntime.Event, 1)}
	base := NewBase(runtime, "test", "Test")
	defer testutil.Cleanup(t, base.Stop)
	sink := make(deliveryProbe, 1)
	run, _, err := base.StartDispatch(t.Context(), sink)
	if err != nil {
		t.Fatal(err)
	}
	runtime.first <- controlruntime.Event{RunID: "first", Type: controlruntime.EventRunDone, Payload: controlruntime.RunResult{Output: "ready"}}
	select {
	case got := <-sink:
		if got.RunID != "first" || got.Text != "ready" {
			t.Fatalf("first result: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("connector lost its first reply")
	}
	close(runtime.first)
	select {
	case <-run.Done():
		if base.IsRunning() {
			t.Fatal("connector still accepts input after its event stream closed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("connector failed to stop after runtime shutdown")
	}
}

type delayedEventRuntime struct {
	menuRuntime
	entered chan context.Context
	release chan struct{}
}

func (r *delayedEventRuntime) Events(ctx context.Context, _ controlruntime.EventFilter) (<-chan controlruntime.Event, error) {
	r.entered <- ctx
	<-r.release
	return make(chan controlruntime.Event), nil
}

func TestStoppedOrReplacedStartupCannotBecomeReady(t *testing.T) {
	for _, action := range []string{"stop", "replace"} {
		t.Run(action, func(t *testing.T) {
			rt := &delayedEventRuntime{entered: make(chan context.Context), release: make(chan struct{})}
			b := NewBase(rt, "test", "Test")
			defer testutil.Cleanup(t, b.Stop)
			result := make(chan error, 1)
			go func() {
				_, _, err := b.StartDispatch(t.Context(), make(deliveryProbe, 1))
				result <- err
			}()
			pending := <-rt.entered
			var next context.Context
			if action == "stop" {
				_ = b.Stop()
			} else {
				next, _ = b.Start(t.Context())
			}
			close(rt.release)
			if err := <-result; !errors.Is(err, context.Canceled) || pending.Err() == nil {
				t.Fatalf("superseded startup: err=%v, subscription=%v", err, pending.Err())
			}
			if b.IsRunning() != (next != nil) || next != nil && next.Err() != nil {
				t.Fatal("late subscription changed the current generation")
			}
		})
	}
}

type answerCommandRuntime struct {
	stopCommandRuntime
	id    string
	reply controlruntime.QuestionReply
}

func (r *answerCommandRuntime) AnswerQuestion(_ context.Context, id string, reply controlruntime.QuestionReply) error {
	r.id, r.reply = id, reply
	return nil
}

func TestSharedCommandsAcceptWhitespaceAfterCommand(t *testing.T) {
	for _, space := range []string{"\t", "\n", "\u3000"} {
		rt := &answerCommandRuntime{}
		h := CommandHandler{RT: rt, Questions: NewQuestionTracker()}
		h.Questions.Add(controlruntime.QuestionView{ID: "q_7", Questions: []controlruntime.QuestionItem{{Question: "Which?"}}})
		reply, handled := h.Handle(t.Context(), "/answer"+space+"q_7 first\nsecond")
		if !handled || rt.id != "q_7" || rt.reply.Answers[0][0] != "first\nsecond" {
			t.Fatalf("separator %q: handled=%v response=%q", space, handled, reply)
		}
	}
}

func TestMissingApprovalIDShowsUsage(t *testing.T) {
	h := CommandHandler{}
	for _, cmd := range []string{"/approve", "/always", "/reject"} {
		if reply, handled := h.Handle(t.Context(), cmd); !handled || reply == "" {
			t.Fatalf("missing ID for %s fell through to chat", cmd)
		}
	}
}

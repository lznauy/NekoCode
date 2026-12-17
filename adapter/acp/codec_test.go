package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"nekocode/internal/testutil"
)

func TestCodec(t *testing.T) {
	in := strings.NewReader("not-json\n" + `{"jsonrpc":"2.0","id":7,"method":"echo","params":{"text":"hi"}}` + "\n")
	var out bytes.Buffer
	c := newConnection(&out)
	err := c.serve(context.Background(), in, func(_ context.Context, method string, params json.RawMessage, _ func()) (any, *wireError) {
		if method != "echo" {
			t.Fatalf("method = %q", method)
		}
		return map[string]string{"text": "hi"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("responses = %q", out.String())
	}
	var response message
	if err := json.Unmarshal([]byte(lines[1]), &response); err != nil {
		t.Fatal(err)
	}
	if string(response.ID) != "7" || string(response.Result) != `{"text":"hi"}` {
		t.Fatalf("response = %#v", response)
	}
}

func TestCodecOverloadDoesNotBlockCancel(t *testing.T) {
	var input strings.Builder
	for i := 0; i < maxConcurrentRequests+1; i++ {
		fmt.Fprintf(&input, `{"jsonrpc":"2.0","id":%d,"method":"slow"}`+"\n", i+1)
	}
	input.WriteString(`{"jsonrpc":"2.0","method":"session/cancel"}` + "\n")

	release := make(chan struct{})
	var releaseOnce sync.Once
	conn := newConnection(&bytes.Buffer{})
	done := make(chan error, 1)
	go func() {
		done <- conn.serve(context.Background(), strings.NewReader(input.String()), func(_ context.Context, method string, _ json.RawMessage, _ func()) (any, *wireError) {
			if method == "session/cancel" {
				releaseOnce.Do(func() { close(release) })
				return struct{}{}, nil
			}
			<-release
			return struct{}{}, nil
		})
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		releaseOnce.Do(func() { close(release) })
		t.Fatal("reader stopped before processing session/cancel")
	}
}

type blockingWriter struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *blockingWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.started) })
	<-w.release
	return len(p), nil
}

func TestCodecBlockedOutputDoesNotBlockCancel(t *testing.T) {
	var input strings.Builder
	for i := 0; i < maxConcurrentRequests+1; i++ {
		fmt.Fprintf(&input, `{"jsonrpc":"2.0","id":%d,"method":"slow"}`+"\n", i+1)
	}
	input.WriteString(`{"jsonrpc":"2.0","method":"session/cancel"}` + "\n")

	writer := &blockingWriter{started: make(chan struct{}), release: make(chan struct{})}
	releaseHandlers := make(chan struct{})
	var once sync.Once
	conn := newConnection(writer)
	done := make(chan error, 1)
	go func() {
		done <- conn.serve(context.Background(), strings.NewReader(input.String()), func(_ context.Context, method string, _ json.RawMessage, _ func()) (any, *wireError) {
			if method == "session/cancel" {
				once.Do(func() { close(releaseHandlers) })
				return struct{}{}, nil
			}
			<-releaseHandlers
			return struct{}{}, nil
		})
	}()
	defer close(writer.release)

	select {
	case <-writer.started:
	case <-time.After(time.Second):
		t.Fatal("writer was not exercised")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		once.Do(func() { close(releaseHandlers) })
		t.Fatal("blocked output prevented cancellation from being read")
	}
}

func TestResponsePreservesRequestID(t *testing.T) {
	for _, id := range []json.RawMessage{json.RawMessage("9223372036854775807"), json.RawMessage(`"abc"`), json.RawMessage("null"), nil} {
		for _, failure := range []*wireError{nil, rpcError(-32600, "invalid request")} {
			encoded, err := json.Marshal(message{ID: id}.response(nil, failure))
			testutil.Check(t, err)
			var reply message
			testutil.Check(t, json.Unmarshal(encoded, &reply))
			want := string(id)
			if id == nil {
				want = "null"
			}
			if string(reply.ID) != want || (reply.Error == nil) != (failure == nil) {
				t.Fatalf("encoded=%s, want id=%s, failure=%v", encoded, want, failure)
			}
		}
	}
}

// TestCodecOverloadWithFullWriteQueueStopsReading covers the overload path
// where the concurrency slots and the write queue are both exhausted. The
// rejected request must never be dispatched (its slot release would block
// forever) and the read loop must terminate so serve can return.
func TestCodecOverloadWithFullWriteQueueStopsReading(t *testing.T) {
	pipeIn, pipeWriter := io.Pipe()
	release := make(chan struct{})
	overloadCalled := make(chan string, 1)

	writer := &blockingWriter{started: make(chan struct{}), release: make(chan struct{})}
	conn := newConnection(writer)
	done := make(chan error, 1)
	go func() {
		done <- conn.serve(context.Background(), pipeIn, func(_ context.Context, method string, _ json.RawMessage, _ func()) (any, *wireError) {
			if method == "overload" {
				select {
				case overloadCalled <- method:
				default:
				}
				return struct{}{}, nil
			}
			select {
			case <-release:
			case <-time.After(10 * time.Second):
			}
			return struct{}{}, nil
		})
	}()

	// Exhaust the request slots.
	for i := 0; i < maxConcurrentRequests; i++ {
		if _, err := fmt.Fprintf(pipeWriter, `{"jsonrpc":"2.0","id":%d,"method":"slow"}`+"\n", i+1); err != nil {
			t.Fatal(err)
		}
	}
	// Block the write loop on its first write, then fill the write queue with
	// parse-error responses (they are queued without waiting for delivery).
	if _, err := fmt.Fprint(pipeWriter, "not-json\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-writer.started:
	case <-time.After(2 * time.Second):
		t.Fatal("write loop never started")
	}
	for i := 0; i < maxQueuedWrites; i++ {
		if _, err := fmt.Fprint(pipeWriter, "not-json\n"); err != nil {
			t.Fatal(err)
		}
	}

	// This request is rejected while the write queue is full: the rejection
	// response cannot be delivered, so the read loop must stop instead of
	// dispatching it.
	if _, err := fmt.Fprint(pipeWriter, `{"jsonrpc":"2.0","id":999,"method":"overload"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	testutil.Cleanup(t, pipeWriter.Close)

	select {
	case method := <-overloadCalled:
		t.Fatalf("overloaded request %q was dispatched to a handler", method)
	case <-time.After(200 * time.Millisecond):
	}

	close(release)
	close(writer.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not return after overload rejection")
	}
}

func TestCodecCancellationInterruptsInput(t *testing.T) {
	in, peer := io.Pipe()
	defer testutil.Cleanup(t, in.Close)
	defer testutil.Cleanup(t, peer.Close)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- newConnection(io.Discard).serve(ctx, in, func(context.Context, string, json.RawMessage, func()) (any, *wireError) { return nil, nil })
	}()
	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Errorf("serve after cancel: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel did not interrupt input read")
	}
}

func TestCodecWriteFailureInterruptsInput(t *testing.T) {
	in, peer := io.Pipe()
	defer testutil.Cleanup(t, in.Close)
	defer testutil.Cleanup(t, peer.Close)
	done := make(chan error, 1)
	go func() {
		done <- newConnection(errorWriter{}).serve(context.Background(), in, func(context.Context, string, json.RawMessage, func()) (any, *wireError) { return nil, nil })
	}()
	if _, err := io.WriteString(peer, "invalid JSON\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "write message") {
			t.Fatalf("serve error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("write failure did not interrupt input read")
	}
}

type errorWriter struct{}

func (errorWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

type shortFrameWriter struct{}

func (shortFrameWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestNotificationRejectsTruncatedFrame(t *testing.T) {
	c := newConnection(shortFrameWriter{})
	if err := c.notify(t.Context(), "session/update", struct{}{}); err != io.ErrShortWrite {
		t.Fatalf("truncated notification reported %v", err)
	}
}

func TestExpiredPermissionQueuedBehindBlockedWriterIsDiscarded(t *testing.T) {
	var wire bytes.Buffer
	c := newConnection(&wire)
	c.writeQ = make(chan outboundMessage, 2)
	c.stopQ = make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- c.request(ctx, "session/request_permission", struct{}{}, nil) }()
	queued := <-c.writeQ
	cancel()
	select {
	case err := <-result:
		if err != context.Canceled {
			t.Fatalf("request error: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled request waited for its queued write")
	}
	c.writeQ <- queued
	drained := make(chan error, 1)
	c.writeQ <- outboundMessage{done: drained}
	go c.writeLoop()
	defer close(c.stopQ)
	if err := <-drained; err != nil {
		t.Fatal(err)
	}
	if wire.Len() != 0 {
		t.Fatalf("sent stale request: %s", wire.Bytes())
	}
}

func TestLargeImagePromptThroughCodec(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	png := append([]byte{0x89, 'P', 'N', 'G', 13, 10, 26, 10}, make([]byte, 1<<20)...)
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "session/prompt", "params": promptRequest{SessionID: "image-test", Prompt: []contentBlock{{Type: "image", Data: base64.StdEncoding.EncodeToString(png)}}}})
	if err != nil {
		t.Fatal(err)
	}
	received := false
	err = newConnection(io.Discard).serve(t.Context(), bytes.NewReader(body), func(_ context.Context, method string, params json.RawMessage, _ func()) (any, *wireError) {
		var req promptRequest
		if method != "session/prompt" || json.Unmarshal(params, &req) != nil {
			t.Errorf("bad image request")
			return nil, nil
		}
		_, imgs, failure := promptContent(req.Prompt, req.SessionID)
		received = failure == nil && len(imgs) == 1
		return nil, failure
	})
	if err != nil || !received {
		t.Fatalf("received=%v err=%v", received, err)
	}
}

func TestReadFrameDrainsOversizeAndAcceptsFollowingFrame(t *testing.T) {
	r := bufio.NewReaderSize(strings.NewReader(strings.Repeat("x", 65)+"\n"+strings.Repeat("y", 64)+"\nok"), 16)
	if _, err := readFrame(r, 64); !errors.Is(err, errFrameTooLarge) {
		t.Fatalf("oversize = %v", err)
	}
	for _, want := range []string{strings.Repeat("y", 64), "ok"} {
		line, err := readFrame(r, 64)
		if err != nil || string(line) != want {
			t.Fatalf("line=%q err=%v", line, err)
		}
	}
	if _, err := readFrame(r, 64); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
}

func TestCodecOversizeNotificationDoesNotEmitResponse(t *testing.T) {
	notification := `{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"` + strings.Repeat("x", maxMessageSize) + `"}}`
	var out bytes.Buffer
	err := newConnection(&out).serve(t.Context(), strings.NewReader(notification), func(context.Context, string, json.RawMessage, func()) (any, *wireError) {
		t.Error("oversized notification was dispatched")
		return nil, nil
	})
	if err != nil || out.Len() != 0 {
		t.Fatalf("notification response=%s err=%v", out.Bytes(), err)
	}
}

func TestFlushWritesWaitsForSpaceInFullQueue(t *testing.T) {
	var wire bytes.Buffer
	c := newConnection(&wire)
	c.writeQ = make(chan outboundMessage, 1)
	c.stopQ = make(chan struct{})
	defer close(c.stopQ)
	c.writeQ <- outboundMessage{body: []byte("last response")}
	done := make(chan struct{})
	go func() {
		if err := c.flushWrites(time.Second); err != nil {
			t.Error(err)
		}
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("flush returned while the last response was still queued")
	case <-time.After(25 * time.Millisecond):
	}
	go c.writeLoop()
	select {
	case <-done:
		if got := wire.String(); got != "last response" {
			t.Fatalf("flushed %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("flush did not complete after writer resumed")
	}
}

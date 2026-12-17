package types

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"nekocode/internal/testutil"
)

const streamReturnTimeout = 2 * time.Second

type blockingStreamBody struct {
	reader    *strings.Reader
	closed    chan struct{}
	closeOnce sync.Once
}

func (b *blockingStreamBody) Read(p []byte) (int, error) {
	if b.reader.Len() > 0 {
		return b.reader.Read(p)
	}
	<-b.closed
	return 0, io.EOF
}

func (b *blockingStreamBody) Close() error {
	b.closeOnce.Do(func() { close(b.closed) })
	return nil
}

func TestStreamSSEStopsAtDoneWithoutWaitingForEOF(t *testing.T) {
	body := &blockingStreamBody{
		reader: strings.NewReader("data: payload\n\ndata: [DONE]\n\n"),
		closed: make(chan struct{}),
	}
	resp := &http.Response{StatusCode: http.StatusOK, Body: body}
	errCh := make(chan error, 1)
	returned := make(chan struct{})
	parsed := 0

	go func() {
		StreamSSE(context.Background(), resp, make(chan StreamToken), errCh,
			func(data string, _ chan<- StreamToken) error {
				parsed++
				return nil
			})
		close(returned)
	}()

	select {
	case <-returned:
	case <-time.After(streamReturnTimeout):
		_ = body.Close()
		t.Fatal("StreamSSE waited for EOF after receiving [DONE]")
	}
	if parsed != 1 {
		t.Fatalf("parsed events = %d, want 1", parsed)
	}
	select {
	case err := <-errCh:
		t.Fatalf("unexpected stream error: %v", err)
	default:
	}
}

func TestStreamSSEStopsOnProviderTerminalEvent(t *testing.T) {
	body := &blockingStreamBody{
		reader: strings.NewReader("data: message-stop\n\n"),
		closed: make(chan struct{}),
	}
	resp := &http.Response{StatusCode: http.StatusOK, Body: body}
	returned := make(chan struct{})

	go func() {
		StreamSSE(context.Background(), resp, make(chan StreamToken), make(chan error, 1),
			func(string, chan<- StreamToken) error { return ErrStreamDone })
		close(returned)
	}()

	select {
	case <-returned:
	case <-time.After(streamReturnTimeout):
		_ = body.Close()
		t.Fatal("StreamSSE waited for EOF after a provider terminal event")
	}
}

func TestStreamSSEDispatchesDataEvents(t *testing.T) {
	for _, tc := range []struct {
		name, payload string
		want          []string
	}{
		{"multiline JSON", "data: {\"choices\":\r\ndata: []}\r\n\r\ndata: [DONE]\r\n\r\n", []string{"{\"choices\":\n[]}"}},
		{"fields and empty data", ": comment\nevent: message\nid: 1\ndata\ndata:  tail\nretry: 10\n\ndata: [DONE]\n\n", []string{"\n tail"}},
		{"BOM and CR lines", "\ufeffdata: hello\rdata: world\r\rdata: [DONE]\r\r", []string{"hello\nworld"}},
		{"empty events", "\nevent: message\n\ndata:\n\ndata: [DONE]\n\n", []string{""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			errs := make(chan error, 1)
			StreamSSE(context.Background(), &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tc.payload))}, make(chan StreamToken), errs, func(data string, _ chan<- StreamToken) error { got = append(got, data); return nil })
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("events = %#v, want %#v", got, tc.want)
			}
			select {
			case err := <-errs:
				t.Fatal(err)
			default:
			}
		})
	}
}

func TestStreamSSEDiscardsUnterminatedEvent(t *testing.T) {
	for _, payload := range []string{"data: partial", "data: [DONE]\n"} {
		errs := make(chan error, 1)
		StreamSSE(context.Background(), &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(payload))}, make(chan StreamToken), errs, func(string, chan<- StreamToken) error { t.Error("dispatched incomplete event"); return nil })
		select {
		case err := <-errs:
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatal(err)
			}
		default:
			t.Fatal("missing EOF error")
		}
	}
}

func TestStreamSSEBoundsMultilineEvent(t *testing.T) {
	errs := make(chan error, 1)
	payload := strings.Repeat("data: "+strings.Repeat("x", 1024)+"\n", 1025) + "\n"
	StreamSSE(context.Background(), &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(payload))}, make(chan StreamToken), errs, func(string, chan<- StreamToken) error { t.Error("dispatched oversized event"); return nil })
	select {
	case err := <-errs:
		if err == nil || errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("expected size error, got %v", err)
		}
	default:
		t.Fatal("missing size error")
	}
}

func TestResponseErrorBoundsDiagnostic(t *testing.T) {
	body := strings.NewReader(strings.Repeat("x", 128<<10))
	err := responseError(t.Context(), &http.Response{StatusCode: 502, Body: io.NopCloser(body)})
	if body.Len() == 0 || !strings.HasSuffix(err.Error(), "[truncated]") || !strings.Contains(err.Error(), "502") {
		t.Fatal("missing bounded HTTP diagnostic")
	}
}

func TestReadSSEDispatchesFinalCRWithoutAnotherNetworkRead(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), streamReturnTimeout)
	defer cancel()
	reader, writer := io.Pipe()
	defer testutil.Cleanup(t, writer.Close)
	go func() {
		for _, fragment := range []string{"data: hello\r", "\n\r", "\ndata: [DONE]\r\r"} {
			if _, err := io.WriteString(writer, fragment); err != nil {
				return
			}
		}
	}()
	var events []string
	err := ReadSSE(ctx, &http.Response{StatusCode: 200, Body: reader}, nil, func(data string, _ chan<- StreamToken) error {
		events = append(events, data)
		return nil
	})
	if err != nil || ctx.Err() != nil || !reflect.DeepEqual(events, []string{"hello"}) {
		t.Fatalf("events=%v error=%v context=%v", events, err, ctx.Err())
	}
}

func TestReadSSEAllowsOneMiBPayloadOnOneLine(t *testing.T) {
	payload := strings.Repeat("x", 1<<20)
	stream := "\ufeffdata: " + payload + "\r\n\r\ndata: [DONE]\n\n"
	received := false
	err := ReadSSE(t.Context(), &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(stream))}, nil, func(data string, _ chan<- StreamToken) error {
		received = data == payload
		return nil
	})
	if err != nil || !received {
		t.Fatalf("received=%t error=%v", received, err)
	}
}

func TestReadSSEHonorsCancellationBeforeBufferedDone(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	body := io.NopCloser(strings.NewReader("data: token\n\ndata: [DONE]\n\n"))
	err := ReadSSE(ctx, &http.Response{StatusCode: 200, Body: body}, nil, func(string, chan<- StreamToken) error {
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled stream returned %v", err)
	}
}

type cancelledDiagnostic struct{ cancel context.CancelFunc }

func (body cancelledDiagnostic) Read([]byte) (int, error) {
	body.cancel()
	return 0, context.Canceled
}

func TestCancelledHTTPErrorBodyRetainsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	resp := &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(cancelledDiagnostic{cancel})}
	if err := ReadSSE(ctx, resp, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled while reading an HTTP 503: %v", err)
	}
}

func TestCancelledStreamClosesWithoutPosting(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	tokens, errs := StartJSONStream(ctx, RequestMeta{}, "", nil, func() any { return nil },
		func(*http.Response, chan<- StreamToken) error { t.Error("unexpected response"); return nil })
	if _, ok := <-tokens; ok {
		t.Fatal("cancelled stream published metadata")
	}
	if err := <-errs; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	if _, ok := <-errs; ok {
		t.Fatal("error channel still open")
	}
}

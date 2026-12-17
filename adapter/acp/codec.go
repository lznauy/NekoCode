package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"nekocode/internal/attachment"
	"nekocode/internal/stdio"
)

const maxMessageSize = 1 << 20

// Include one full-size image in base64 plus the normal message envelope.
// Multiple image blocks share the same frame budget.
const maxPromptFrameSize = (attachment.MaxImageBytes+2)/3*4 + maxMessageSize
const maxInflightRequestBytes = 64 << 20

var errFrameTooLarge = errors.New("ACP prompt frame exceeds size limit")

const maxConcurrentRequests = 64
const maxQueuedWrites = 128

type handler func(ctx context.Context, method string, params json.RawMessage, registered func()) (any, *wireError)

// Only registration and cancellation are ordered. The reader stays free to
// resolve backend RPCs, and side questions never wait for a main turn to end.
type admissionOrder chan struct{}

func (last *admissionOrder) enqueue() (<-chan struct{}, func()) {
	previous, ready := *last, make(chan struct{})
	*last = ready
	return previous, sync.OnceFunc(func() { close(ready) })
}

type outboundMessage struct {
	ctx  context.Context
	body []byte
	done chan error
}

type connection struct {
	out io.Writer

	writeMu  sync.Mutex
	writeQ   chan outboundMessage
	stopQ    chan struct{}
	ctxDone  <-chan struct{}
	cancel   context.CancelFunc
	writeErr chan error
	mu       sync.Mutex
	pending  map[string]chan message
	nextID   atomic.Uint64
}

func newConnection(out io.Writer) *connection {
	return &connection{out: out, pending: make(map[string]chan message)}
}

// serve owns cancellation of closable inputs: Close must interrupt Read.
// Nonclosable readers must be finite or provide their own cancellation.
func (c *connection) serve(ctx context.Context, in io.Reader, handle handler) error {
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if closer, ok := in.(io.Closer); ok {
		closed := make(chan struct{})
		stop := context.AfterFunc(ctx, func() { _ = closer.Close(); close(closed) })
		defer func() {
			if !stop() {
				<-closed
			}
		}()
	}
	c.writeQ = make(chan outboundMessage, maxQueuedWrites)
	c.stopQ = make(chan struct{})
	c.writeErr = make(chan error, 1)
	c.ctxDone = ctx.Done()
	c.cancel = cancel
	go c.writeLoop()
	defer close(c.stopQ)

	reader := bufio.NewReaderSize(in, 64*1024)
	var readErr error
	var inflightBytes atomic.Int64
	var workers sync.WaitGroup
	slots := make(chan struct{}, maxConcurrentRequests)
	cancelSlot := make(chan struct{}, 1)
	sideCancelSlot := make(chan struct{}, 1)
	var prompts, sides admissionOrder
	for ctx.Err() == nil {
		line, err := readFrame(reader, maxPromptFrameSize)
		if errors.Is(err, errFrameTooLarge) {
			c.tryWrite(message{}.response(nil, rpcError(-32600, "%s", err)))
			continue
		}
		if err != nil {
			readErr = err
			break
		}
		if ctx.Err() != nil {
			break
		}
		msg, ok := c.decodeRequest(line)
		if !ok {
			continue
		}
		slot := slots
		switch msg.Method {
		case "session/cancel":
			slot = cancelSlot
		case cancelSideMethod:
			slot = sideCancelSlot
		}
		select {
		case slot <- struct{}{}:
		default:
			c.reject(msg, rpcError(-32000, "too many concurrent requests"))
			continue
		}
		size := int64(len(line))
		if slot == slots && inflightBytes.Load()+size > maxInflightRequestBytes {
			<-slot
			c.reject(msg, rpcError(-32000, "in-flight request byte limit reached"))
			continue
		}
		var previous <-chan struct{}
		registered := func() {}
		switch msg.Method {
		case "session/prompt", "session/cancel":
			previous, registered = prompts.enqueue()
		case sideMethod, cancelSideMethod:
			previous, registered = sides.enqueue()
		}
		inflightBytes.Add(size)
		workers.Go(func() {
			defer inflightBytes.Add(-size)
			if previous != nil {
				<-previous
			}
			result, rpcErr := handle(ctx, msg.Method, msg.Params, registered)
			registered() // Rejection or cancellation.
			if slot != slots {
				// Release before acknowledging, so a client can immediately
				// follow a stale cancellation with a valid one.
				<-slot
				if !msg.notification() {
					c.tryWrite(msg.response(result, rpcErr))
				}
				return
			}
			if !msg.notification() {
				_ = c.writeContext(context.Background(), msg.response(result, rpcErr))
			}
			<-slot
		})
	}
	cancel()
	workers.Wait()
	flushErr := c.flushWrites(100 * time.Millisecond)
	c.failPending()
	select {
	case err := <-c.writeErr:
		return fmt.Errorf("acp: write message: %w", err)
	default:
	}
	if flushErr != nil {
		return flushErr
	}
	if err := parent.Err(); err != nil {
		return err
	}
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return fmt.Errorf("acp: read message: %w", readErr)
	}
	return nil
}

// decodeRequest consumes responses and invalid frames on the reader goroutine.
// tryWrite cancels the connection on queue exhaustion, so a blocked peer
// cannot stall the reader or cause a rejected request to be dispatched.
func (c *connection) decodeRequest(line []byte) (message, bool) {
	var msg message
	switch {
	case json.Unmarshal(line, &msg) != nil:
		c.tryWrite(message{}.response(nil, rpcError(-32700, "parse error")))
	case msg.JSONRPC != "2.0":
		c.tryWrite(msg.response(nil, rpcError(-32600, "invalid request")))
	case len(line) > maxMessageSize && msg.Method != "session/prompt":
		failure := rpcError(-32600, "message exceeds 1 MiB")
		if msg.Method == "" {
			c.resolve(message{ID: msg.ID, Error: failure})
		} else {
			c.reject(msg, failure)
		}
	case msg.Method == "":
		c.resolve(msg)
	case msg.Method == sideMethod && msg.notification():
		// A notification has no recipient for a billable side answer.
	default:
		return msg, true
	}
	return message{}, false
}

func (c *connection) reject(msg message, failure *wireError) {
	if !msg.notification() {
		c.tryWrite(msg.response(nil, failure))
	}
}

// readFrame consumes an oversized line through its delimiter, so the next
// JSON-RPC message (including cancellation) starts at a clean boundary.
func readFrame(r *bufio.Reader, limit int) ([]byte, error) {
	var data []byte
	oversized := false
	for {
		part, err := r.ReadSlice('\n')
		part = bytes.TrimSuffix(part, []byte{'\n'})
		if !oversized {
			if len(data)+len(part) > limit {
				oversized = true
				data = nil
			} else if err == nil && len(data) == 0 {
				return part, nil
			} else {
				data = append(data, part...)
			}
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if oversized {
			return nil, errFrameTooLarge
		}
		if len(data) == 0 && errors.Is(err, io.EOF) {
			return nil, io.EOF
		}
		return data, nil
	}
}

func (c *connection) flushWrites(timeout time.Duration) error {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	done := make(chan error, 1)
	select {
	case c.writeQ <- outboundMessage{done: done}:
	case <-timer.C:
		return nil
	}
	select {
	case err := <-done:
		return err
	case <-timer.C:
		return nil
	}
}

func (c *connection) notify(ctx context.Context, method string, params any) error {
	return c.writeContext(ctx, map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (c *connection) request(ctx context.Context, method string, params any, result any) error {
	id := c.nextID.Add(1)
	key := fmt.Sprintf("%d", id)
	reply := make(chan message, 1)
	c.mu.Lock()
	c.pending[key] = reply
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, key)
		c.mu.Unlock()
	}()

	if err := c.writeContext(ctx, map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return err
	}
	select {
	case msg, ok := <-reply:
		if !ok {
			return io.EOF
		}
		if msg.Error != nil {
			return fmt.Errorf("acp client: %s", msg.Error.Message)
		}
		if result == nil || len(msg.Result) == 0 || string(msg.Result) == "null" {
			return nil
		}
		if err := json.Unmarshal(msg.Result, result); err != nil {
			return fmt.Errorf("acp: decode %s response: %w", method, err)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *connection) writeContext(ctx context.Context, value any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if c.writeQ != nil {
		done := make(chan error, 1)
		message := outboundMessage{ctx: ctx, body: b, done: done}
		// Prefer an immediately available queue slot even if shutdown raced
		// with a handler finishing its response.
		select {
		case c.writeQ <- message:
		default:
			select {
			case c.writeQ <- message:
			case <-ctx.Done():
				return ctx.Err()
			case <-c.ctxDone:
				return context.Canceled
			case <-c.stopQ:
				return io.ErrClosedPipe
			}
		}
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			return ctx.Err()
		case <-c.ctxDone:
			return context.Canceled
		case <-c.stopQ:
			return io.ErrClosedPipe
		}
	}
	return c.writeDirect(b)
}

// tryWrite never waits for the peer. It is used by the reader loop so a peer
// that stops consuming output cannot prevent cancellation messages arriving.
func (c *connection) tryWrite(value any) bool {
	b, err := json.Marshal(value)
	if err != nil {
		return false
	}
	b = append(b, '\n')
	if c.writeQ == nil {
		return c.writeDirect(b) == nil
	}
	select {
	case c.writeQ <- outboundMessage{body: b}:
		return true
	default:
		if c.cancel != nil {
			c.cancel()
		}
		return false
	}
}

func (c *connection) writeLoop() {
	for {
		select {
		case message := <-c.writeQ:
			if message.ctx != nil && message.ctx.Err() != nil {
				message.done <- message.ctx.Err()
				continue
			}
			var err error
			if len(message.body) != 0 {
				err = c.writeDirect(message.body)
			}
			if message.done != nil {
				message.done <- err
			}
			if err != nil {
				select {
				case c.writeErr <- err:
				default:
				}
				if c.cancel != nil {
					c.cancel()
				}
				return
			}
		case <-c.stopQ:
			return
		}
	}
}

func (c *connection) writeDirect(b []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return stdio.WriteFrame(c.out, b)
}

func (c *connection) resolve(msg message) {
	c.mu.Lock()
	reply := c.pending[string(msg.ID)]
	c.mu.Unlock()
	if reply != nil {
		select {
		case reply <- msg:
		default:
		}
	}
}

func (c *connection) failPending() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, reply := range c.pending {
		close(reply)
		delete(c.pending, key)
	}
}

package lspcore

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"nekocode/internal/testutil"
)

// Flush the server's last frame and close its output as it consumes the
// request body, before the requesting goroutine starts waiting for a reply.
type finalReplyWriter func([]byte) (int, error)

func (w finalReplyWriter) Write(p []byte) (int, error) { return w(p) }

func TestConnKeepsFinalReplyBeforeEOF(t *testing.T) {
	for _, tc := range []struct {
		name, frame string
	}{
		{"result", `{"jsonrpc":"2.0","id":1,"result":"finished"}`},
		{"rpc error", `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"method unavailable"}}`},
		{"no reply", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 64 {
				var reply bytes.Buffer
				if tc.frame != "" {
					server := newConn(&reply, nil, nil)
					if err := server.writeMsg(json.RawMessage(tc.frame)); err != nil {
						t.Fatal(err)
					}
				}
				var client *conn
				client = newConn(finalReplyWriter(func(p []byte) (int, error) {
					if json.Valid(p) {
						client.readLoop(&reply)
					}
					return len(p), nil
				}), nil, nil)
				got, err := client.call(t.Context(), "shutdown", nil)
				switch tc.name {
				case "result":
					if err != nil || string(got) != `"finished"` {
						t.Fatalf("final result = %s, %v", got, err)
					}
				case "rpc error":
					var rpcErr *rpcError
					if !errors.As(err, &rpcErr) || rpcErr.Code != -32601 {
						t.Fatalf("final error = %v", err)
					}
				case "no reply":
					if !errors.Is(err, io.EOF) {
						t.Fatalf("close without reply = %v", err)
					}
				}
			}
		})
	}
}

func TestConnBidirectional(t *testing.T) {
	caR, caW := io.Pipe()
	acR, acW := io.Pipe()
	// Close the writers at the end so both readLoop goroutines see EOF and exit
	// (in production the subprocess pipe EOFs on kill; here nothing else closes it).
	defer testutil.Cleanup(t, caW.Close)
	defer testutil.Cleanup(t, acW.Close)

	notif := make(chan string, 4)
	var client *conn
	client = newConn(caW,
		func(method string, _ json.RawMessage) { notif <- method },
		func(id json.RawMessage, _ string, _ json.RawMessage) {
			_ = client.reply(id, map[string]any{"ok": true})
		})

	var server *conn
	server = newConn(acW,
		func(string, json.RawMessage) {},
		func(id json.RawMessage, method string, _ json.RawMessage) {
			_ = server.reply(id, map[string]any{"echo": method})
		})

	go client.readLoop(acR)
	go server.readLoop(caR)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	res, err := client.call(ctx, "ping", map[string]any{"x": 1})
	if err != nil {
		t.Fatalf("client call: %v", err)
	}
	if !strings.Contains(string(res), `"echo":"ping"`) {
		t.Fatalf("unexpected response: %s", res)
	}

	if err := server.notify("textDocument/publishDiagnostics", map[string]any{}); err != nil {
		t.Fatalf("server notify: %v", err)
	}
	select {
	case m := <-notif:
		if m != "textDocument/publishDiagnostics" {
			t.Fatalf("notify method = %q", m)
		}
	case <-ctx.Done():
		t.Fatal("notification not delivered")
	}

	sres, err := server.call(ctx, "workspace/configuration", nil)
	if err != nil {
		t.Fatalf("server→client call: %v", err)
	}
	if !strings.Contains(string(sres), `"ok":true`) {
		t.Fatalf("server→client reply: %s", sres)
	}
}

func TestReadFrame(t *testing.T) {
	in := "Content-Length: 17\r\nContent-Type: x\r\n\r\n" + `{"jsonrpc":"2.0"}` + "content-length: 2\r\n\r\n{}"
	r := bufio.NewReader(strings.NewReader(in))
	first, err := readFrame(r)
	if err != nil || string(first) != `{"jsonrpc":"2.0"}` {
		t.Fatalf("first frame = %q, err %v", first, err)
	}
	second, err := readFrame(r)
	if err != nil || string(second) != `{}` {
		t.Fatalf("second frame = %q, err %v", second, err)
	}
	if _, err := readFrame(r); err == nil {
		t.Fatal("expected EOF on third read")
	}
}

func TestReadFrameCapsOversizedBody(t *testing.T) {
	in := "Content-Length: 99999999999\r\n\r\n{}"
	r := bufio.NewReader(strings.NewReader(in))
	if _, err := readFrame(r); err == nil || !strings.Contains(err.Error(), "frame cap") {
		t.Fatalf("expected frame cap error, got %v", err)
	}
}

func TestStringRequestIDIsEchoed(t *testing.T) {
	var wire, replies bytes.Buffer
	sender := &conn{w: &wire}
	request := json.RawMessage(`{"jsonrpc":"2.0","id":"config-1","method":"workspace/configuration","params":{"items":[{}]}}`)
	if err := sender.writeMsg(request); err != nil {
		t.Fatal(err)
	}
	c := &client{conn: &conn{w: &replies, closed: make(chan struct{})}}
	c.conn.onRequest = c.handleRequest
	c.conn.readLoop(&wire)
	frame, err := readFrame(bufio.NewReader(&replies))
	if err != nil {
		t.Fatal(err)
	}
	var reply map[string]json.RawMessage
	if err := json.Unmarshal(frame, &reply); err != nil {
		t.Fatal(err)
	}
	if string(reply["id"]) != `"config-1"` || string(reply["result"]) != "[null]" {
		t.Fatalf("reply = %s", frame)
	}
}

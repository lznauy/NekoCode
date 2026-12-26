package lspcore

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestEnsureSyncedConcurrentEditsMonotonicVersions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "live.go")
	if err := os.WriteFile(path, []byte("package main\n// v0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	uri := pathToURI(path)

	pr, pw := io.Pipe()
	c := &client{
		langID:  "go",
		docs:    map[string]*docState{},
		diags:   map[string][]Diagnostic{},
		diagVer: map[string]int{},
	}
	c.conn = newConn(pw, c.handleNotify, c.handleRequest)

	// Record every notification received by the server in arrival order.
	type sentEvent struct {
		method  string
		version int
		text    string
	}
	var events []sentEvent
	var eventsMu sync.Mutex
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		srv := newConn(io.Discard, func(method string, params json.RawMessage) {
			var ev sentEvent
			ev.method = method
			if method == "textDocument/didOpen" {
				var p struct {
					TextDocument struct {
						Version int    `json:"version"`
						Text    string `json:"text"`
					} `json:"textDocument"`
				}
				_ = json.Unmarshal(params, &p)
				ev.version = p.TextDocument.Version
				ev.text = p.TextDocument.Text
			} else if method == "textDocument/didChange" {
				var p struct {
					TextDocument struct {
						Version int `json:"version"`
					} `json:"textDocument"`
					ContentChanges []struct {
						Text string `json:"text"`
					} `json:"contentChanges"`
				}
				_ = json.Unmarshal(params, &p)
				ev.version = p.TextDocument.Version
				if len(p.ContentChanges) > 0 {
					ev.text = p.ContentChanges[0].Text
				}
			}
			eventsMu.Lock()
			events = append(events, ev)
			eventsMu.Unlock()
		}, nil)
		srv.readLoop(pr)
	}()

	// Hammer ensureSynced concurrently while modifying the file multiple times.
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, ver, err := c.ensureSynced(uri, path); err != nil {
					t.Errorf("ensureSynced failed: %v", err)
					return
				} else if ver < 1 {
					t.Errorf("invalid version %d", ver)
					return
				}
			}
		}()
	}

	for v := 1; v <= 15; v++ {
		tmp := path + ".tmp"
		data := []byte(fmt.Sprintf("package main\n// v%d\n", v))
		if err := os.WriteFile(tmp, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
		if _, _, err := c.ensureSynced(uri, path); err != nil {
			t.Fatalf("sync after edit %d: %v", v, err)
		}
	}
	close(stop)
	wg.Wait()
	_ = pw.Close()
	<-serverDone

	eventsMu.Lock()
	defer eventsMu.Unlock()
	if len(events) == 0 {
		t.Fatal("expected at least one didOpen event")
	}
	if events[0].method != "textDocument/didOpen" || events[0].version != 1 {
		t.Fatalf("first event must be didOpen v1, got %+v", events[0])
	}
	for i := 1; i < len(events); i++ {
		if events[i].method != "textDocument/didChange" {
			t.Fatalf("event %d: expected didChange, got %+v", i, events[i])
		}
		if events[i].version != events[i-1].version+1 {
			t.Fatalf("non-monotonic versions: prev=%d curr=%d", events[i-1].version, events[i].version)
		}
	}
	last := events[len(events)-1]
	if last.text != "package main\n// v15\n" {
		t.Fatalf("final synced text = %q, want v15", last.text)
	}
}

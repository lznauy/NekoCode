package lspcore

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"nekocode/internal/fs"
	"nekocode/internal/testutil"
)

func TestLSPReadsOnlyRegularSourceFiles(t *testing.T) {
	// On Unix /dev/null is a character device with an immediate EOF.
	if info, err := os.Stat(os.DevNull); err != nil || info.Mode()&os.ModeCharDevice == 0 {
		t.Skip("requires a character device")
	}
	c := &client{conn: &conn{w: io.Discard}, docs: map[string]*docState{}}
	if _, _, err := c.ensureSynced(pathToURI(os.DevNull), os.DevNull); !errors.Is(err, fs.ErrNotRegular) {
		t.Errorf("document sync accepted a device: %v", err)
	}
	if lines := readSourceLines(os.DevNull); lines != nil {
		t.Errorf("snippet loader accepted a device: %q", lines)
	}
}

func TestDiagnosticsSnippetUsesAnalyzedDocument(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "source.go")
	if err := os.WriteFile(path, []byte("package original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	r, w := io.Pipe()
	defer testutil.Cleanup(t, r.Close)
	defer testutil.Cleanup(t, w.Close)
	c := &client{conn: &conn{w: w}, docs: map[string]*docState{}, diags: map[string][]Diagnostic{}, diagVer: map[string]int{}}
	m := NewManager(dir, DefaultSpecs())
	defer m.cancel()
	m.clients["go"] = c
	server := make(chan error, 1)
	go func() {
		_, err := readFrame(bufio.NewReader(r))
		if err == nil {
			err = os.WriteFile(path, []byte("package edited\n"), 0600)
		}
		if err == nil {
			c.handleNotify("textDocument/publishDiagnostics", json.RawMessage(`{"uri":`+strconv.Quote(pathToURI(path))+`,"version":1,"diagnostics":[{"message":"problem"}]}`))
		}
		server <- err
	}()
	out, err := m.Diagnostics(t.Context(), path)
	if serverErr := <-server; serverErr != nil {
		t.Fatal(serverErr)
	}
	if err != nil || !strings.Contains(out, "package original") || strings.Contains(out, "package edited") {
		t.Fatalf("snippet does not match analyzed document: %q, %v", out, err)
	}
}

func TestDiagnosticsRequiresCurrentPublishedResult(t *testing.T) {
	for _, state := range []string{"missing", "stale", "fresh"} {
		t.Run(state, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "main.go")
			if err := os.WriteFile(path, []byte("package main\n"), 0600); err != nil {
				t.Fatal(err)
			}
			uri := pathToURI(path)
			c := &client{conn: &conn{}, docs: map[string]*docState{uri: {version: 2, hash: sha256.Sum256([]byte("package main\n"))}}, diags: map[string][]Diagnostic{}, diagVer: map[string]int{}}
			if state != "missing" {
				c.diags[uri] = nil
				c.diagVer[uri] = 1
			}
			if state == "fresh" {
				c.diagVer[uri] = 2
			}
			m := NewManager(dir, DefaultSpecs())
			m.clients["go"] = c
			// No subprocess was started; only release the manager context.
			defer m.cancel()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
			defer cancel()
			out, err := m.Diagnostics(ctx, path)
			if state == "fresh" {
				if err != nil || !strings.Contains(out, "no problems found") {
					t.Fatalf("fresh empty result: %q %v", out, err)
				}
			} else if !errors.Is(err, context.DeadlineExceeded) || strings.Contains(out, "no problems found") {
				t.Fatalf("unconfirmed diagnostics reported as success: %q %v", out, err)
			}
		})
	}
}

func TestWaitDiagnosticsTimeoutAndCancellation(t *testing.T) {
	c := &client{diags: map[string][]Diagnostic{}, diagVer: map[string]int{}}
	if _, err := c.waitDiagnostics(t.Context(), "file:///missing.go", 1, time.Millisecond); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("missing diagnostics must report unknown: %v", err)
	}
	c.diagVer["file:///fresh.go"] = 1
	if _, err := c.waitDiagnostics(t.Context(), "file:///fresh.go", 0, time.Second); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("later diagnostics accepted for an earlier document: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.waitDiagnostics(ctx, "file:///fresh.go", 1, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation masked by cached diagnostics: %v", err)
	}
}

func TestDiagnosticsPreservesUnversionedFreshnessUncertainty(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.go")
	if err := os.WriteFile(path, []byte("package main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	uri := pathToURI(path)
	c := &client{conn: &conn{}, docs: map[string]*docState{uri: {version: 2, hash: sha256.Sum256([]byte("package main\n"))}}, diags: map[string][]Diagnostic{}, diagVer: map[string]int{}}
	m := NewManager(dir, DefaultSpecs())
	m.clients["go"] = c
	defer m.cancel()
	for _, diagnostics := range []string{"[]", `[{"severity":1,"message":"unverified error"}]`} {
		payload := json.RawMessage(`{"uri":` + strconv.Quote(uri) + `,"diagnostics":` + diagnostics + `}`)
		c.handleNotify("textDocument/publishDiagnostics", payload)
		out, err := m.Diagnostics(t.Context(), path)
		if err != nil || !strings.Contains(out, "freshness is unverified") || strings.Contains(out, "no problems found") {
			t.Fatalf("versionless publication confirmed current file: %q %v", out, err)
		}
		if diagnostics != "[]" && !strings.Contains(out, "unverified error") {
			t.Fatalf("versionless findings were discarded: %q", out)
		}
	}
	// A later explicitly versioned publication restores verified freshness.
	c.handleNotify("textDocument/publishDiagnostics", json.RawMessage(`{"uri":`+strconv.Quote(uri)+`,"version":2,"diagnostics":[]}`))
	out, err := m.Diagnostics(t.Context(), path)
	if err != nil || !strings.Contains(out, "no problems found") || strings.Contains(out, "unverified") {
		t.Fatalf("versioned publication did not restore verification: %q %v", out, err)
	}
}

func TestNumericAndStringDiagnosticCodes(t *testing.T) {
	const uri = "file:///example.ts"
	c := &client{diags: map[string][]Diagnostic{}, diagVer: map[string]int{}}
	c.handleNotify("textDocument/publishDiagnostics", json.RawMessage(`{
		"uri":"file:///example.ts","version":1,
		"diagnostics":[
			{"severity":1,"code":2322,"message":"Type mismatch"},
			{"severity":1,"code":"unused","message":"Unused variable"},
			{"severity":2,"message":"Warning"}
		]
	}`))
	result, err := c.waitDiagnostics(t.Context(), uri, 1, time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.items) != 3 || result.items[0].Code != "2322" || result.items[1].Code != "unused" || result.items[2].Code != "" {
		t.Fatalf("diagnostics = %#v", result.items)
	}
}

func TestIncompletePublicationCannotClearDiagnostics(t *testing.T) {
	const uri = "file:///sample.go"
	c := &client{diags: map[string][]Diagnostic{}, diagVer: map[string]int{}}
	publish := func(fields string) {
		c.handleNotify("textDocument/publishDiagnostics", json.RawMessage(`{"uri":"file:///sample.go",`+fields+`}`))
	}
	publish(`"version":1,"diagnostics":[{"message":"previous finding"}]`)
	for _, fields := range []string{`"version":2`, `"version":2,"diagnostics":null`} {
		publish(fields)
		if _, err := c.waitDiagnostics(t.Context(), uri, 2, time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("incomplete diagnostic publication marked version 2 clean: %s", fields)
		}
		if len(c.diags[uri]) != 1 {
			t.Fatalf("incomplete publication removed the previous finding: %s", fields)
		}
	}
	publish(`"version":2,"diagnostics":[]`)
	result, err := c.waitDiagnostics(t.Context(), uri, 2, time.Millisecond)
	if err != nil || len(result.items) != 0 {
		t.Fatalf("explicit empty publication did not clear diagnostics: %+v, %v", result, err)
	}
}

func TestDiagnoseSameSizeContentWithRestoredMtime(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.go")
	if err := os.WriteFile(path, []byte("package main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	uri := pathToURI(path)
	var sent bytes.Buffer
	c := &client{conn: &conn{w: &sent}, docs: map[string]*docState{}, diags: map[string][]Diagnostic{}, diagVer: map[string]int{}}
	if _, _, err := c.ensureSynced(uri, path); err != nil {
		t.Fatal(err)
	}
	c.handleNotify("textDocument/publishDiagnostics", json.RawMessage(`{"uri":`+strconv.Quote(uri)+`,"version":1,"diagnostics":[]}`))
	if err := os.WriteFile(path, []byte("package 123!\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	m := NewManager(dir, DefaultSpecs())
	defer m.cancel()
	m.clients["go"] = c
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	out, err := m.Diagnostics(ctx, path)
	if !errors.Is(err, context.DeadlineExceeded) || strings.Contains(out, "no problems found") {
		t.Fatalf("diagnostics from the previous snapshot: %q, %v", out, err)
	}
	if !strings.Contains(sent.String(), "textDocument/didChange") || !strings.Contains(sent.String(), "package 123!") {
		t.Fatalf("updated document missing from frames: %s", &sent)
	}
	sent.Reset()
	c.handleNotify("textDocument/publishDiagnostics", json.RawMessage(`{"uri":`+strconv.Quote(uri)+`,"version":2,"diagnostics":[{"message":"invalid package name","severity":1}]}`))
	out, err = m.Diagnostics(t.Context(), path)
	if err != nil || !strings.Contains(out, "invalid package name") || sent.Len() != 0 {
		t.Fatalf("current diagnostics = %q, error %v, resent %d bytes", out, err, sent.Len())
	}
}

func TestDocumentSyncRetriesAndCoalescesConcurrentOpens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sample.go")
	const source = "package sample\n"
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	uri := pathToURI(path)
	r, w := io.Pipe()
	testutil.Cleanup(t, r.Close)
	defer testutil.Cleanup(t, w.Close)
	c := &client{conn: &conn{w: w}, docs: map[string]*docState{}}
	if _, _, err := c.ensureSynced(uri, path); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("first send error = %v", err)
	}
	var sent bytes.Buffer
	c.conn.w = &sent
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			content, version, err := c.ensureSynced(uri, path)
			if err != nil || string(content) != source || version != 1 {
				t.Errorf("open = %q, version %d, error %v", content, version, err)
			}
		})
	}
	group.Wait()
	if got := strings.Count(sent.String(), "textDocument/didOpen"); got != 1 {
		t.Errorf("sent %d didOpen notifications, want 1", got)
	}
}

func TestDiagnosticsLatePublicationDoesNotEvictCurrentResult(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "main.go")
	source := []byte("package main\n")
	if err := os.WriteFile(path, source, 0600); err != nil {
		t.Fatal(err)
	}
	uri := pathToURI(path)
	c := &client{conn: &conn{}, docs: map[string]*docState{uri: {version: 2, hash: sha256.Sum256(source)}}, diags: map[string][]Diagnostic{}, diagVer: map[string]int{}}
	m := NewManager(dir, DefaultSpecs())
	m.clients["go"] = c
	defer m.cancel()
	publish := func(version string, diagnostics string) {
		c.handleNotify("textDocument/publishDiagnostics", json.RawMessage(`{"uri":`+strconv.Quote(uri)+`,"version":`+version+`,"diagnostics":`+diagnostics+`}`))
	}
	publish("2", `[{"message":"current warning","severity":2}]`)
	publish("1", "[]")
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	out, err := m.Diagnostics(ctx, path)
	if err != nil || !strings.Contains(out, "current warning") {
		t.Fatalf("late publication evicted current warnings: %q, %v", out, err)
	}
	publish("2", "[]")
	out, err = m.Diagnostics(ctx, path)
	if err != nil || !strings.Contains(out, "no problems found") {
		t.Fatalf("same-version replacement failed: %q, %v", out, err)
	}
}

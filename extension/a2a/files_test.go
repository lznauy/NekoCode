package a2a

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	wire "github.com/a2aproject/a2a-go/v2/a2a"
)

func TestFilesOnWire(t *testing.T) {
	const version = "1.0"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/card" {
			_, _ = fmt.Fprintf(w, `{"defaultInputModes":["image/png"],"defaultOutputModes":["text/markdown"],"supportedInterfaces":[{"url":"http://%s/a2a","protocolVersion":%q,"protocolBinding":"JSONRPC"}]}`, r.Host, version)
			return
		}
		var req struct {
			ID     json.RawMessage
			Params struct {
				Message       struct{ Parts []map[string]any }
				Configuration struct{ AcceptedOutputModes []string }
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if len(req.Params.Configuration.AcceptedOutputModes) != 0 {
			t.Errorf("restricted output to %v", req.Params.Configuration.AcceptedOutputModes)
		}
		parts := req.Params.Message.Parts
		if len(parts) == 0 {
			t.Error("empty request")
			return
		}
		part := parts[len(parts)-1]
		key := "url"
		if len(parts) == 1 {
			key = "raw"
		}
		if part["filename"] != "tile.png" || part["mediaType"] != "image/png" {
			t.Error("lost file metadata")
		}
		if len(parts) == 1 && part[key] != "AQID" || len(parts) == 2 && (part[key] != "https://example.org/tile.png" || parts[0]["text"] != "describe") {
			t.Errorf("file on wire: %v", parts)
		}
		res := `{"message":{"role":"ROLE_AGENT","messageId":"m","parts":[{"text":"ok","mediaType":"text/markdown"}]}}`
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, res)
	}))
	defer server.Close()
	m := New(t.TempDir(), func() string { return "s" }, nil)
	configure(t, m, map[string]agentConfig{"peer": {CardURL: server.URL + "/card"}})
	for _, inline := range []bool{true, false} {
		file := map[string]any{"filename": "tile.png", "media_type": "image/png"}
		args := map[string]any{"agent": "peer", "action": "send", "file": file}
		if inline {
			file["base64"] = "AQID"
		} else {
			file["url"] = "https://example.org/tile.png"
			args["text"] = "describe"
		}
		if _, err := (&TaskTool{Manager: m}).Execute(t.Context(), args); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStatusShowsFileArtifacts(t *testing.T) {
	ref := wire.NewFileURLPart("https://example.org/image.png", "image/png")
	file := wire.NewRawPart([]byte("abc"))
	file.Filename = "sample.bin"
	task := &wire.Task{Status: wire.TaskStatus{State: wire.TaskStateCompleted}, Artifacts: []*wire.Artifact{{Parts: wire.ContentParts{ref, file}}}}
	status := formatTaskStatus(result{Task: task})
	for _, s := range []string{"https://example.org/image.png", "sample.bin", "3 B"} {
		if !strings.Contains(status, s) {
			t.Errorf("missing %q in %q", s, status)
		}
	}
}

func TestInvalidFileInputs(t *testing.T) {
	for _, fields := range []map[string]any{
		{},
		{"url": "file:///tmp/sample.bin"},
		{"url": "https://user:password@example.org/file"},
		{"url": "https://example.org/", "base64": "AQID"},
		{"base64": "bad!"},
		{"base64": strings.Repeat("A", 2<<20)},
		{"url": 123},
		{"path": "tile.png"},
	} {
		if _, err := parseFilePart(fields); err == nil {
			t.Errorf("accepted invalid file with %d fields", len(fields))
		}
	}
}

func TestFileInputBudgetAndMode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/card" {
			t.Error("unexpected dispatch")
			return
		}
		_, _ = fmt.Fprintf(w, `{"defaultInputModes":["text/plain"],"supportedInterfaces":[{"url":"http://%s/api","protocolVersion":"1.0","protocolBinding":"JSONRPC"}]}`, r.Host)
	}))
	defer server.Close()
	m := New(t.TempDir(), func() string { return "session" }, nil)
	configure(t, m, map[string]agentConfig{"peer": {CardURL: server.URL + "/card"}})
	for _, tc := range []struct{ text, want string }{{"", "text/plain"}, {strings.Repeat("a", maxPayloadBytes-2), "1 MiB"}} {
		args := map[string]any{"action": "send", "agent": "peer", "text": tc.text, "file": map[string]any{"base64": "AQID", "media_type": "image/png"}}
		if _, err := (&TaskTool{Manager: m}).Execute(t.Context(), args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("want %s: %v", tc.want, err)
		}
	}
}

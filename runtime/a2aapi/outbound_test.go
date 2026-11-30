package a2aapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	outbound "nekocode/bot/extension/a2a"
	rt "nekocode/runtime"
)

// Run the shipping client tools against NekoCode's A2A server and task store.
func TestOutboundToolReadsNekoCodeArtifact(t *testing.T) {
	mux := http.NewServeMux()
	httpServer := httptest.NewServer(mux)
	defer httpServer.Close()
	server, err := New(&fakeRuntime{eventBatches: [][]rt.Event{{{Sequence: 1, Type: rt.EventRunDone, Payload: rt.RunResult{Output: "review complete"}}}}}, Options{Endpoint: httpServer.URL + "/a2a", Secured: true})
	if err != nil {
		t.Fatal(err)
	}
	mux.Handle("GET /.well-known/agent-card.json", server.AgentCardHandler())
	mux.HandleFunc("/a2a/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-secret" {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		http.StripPrefix("/a2a", server.Handler()).ServeHTTP(w, r)
	})
	home := t.TempDir()
	t.Setenv("NEKO_TEST_A2A_TOKEN", "test-secret")
	config := fmt.Sprintf(`{"agents":{"peer":{"card_url":"%s/.well-known/agent-card.json","bearer_token_env":"NEKO_TEST_A2A_TOKEN"}}}`, httpServer.URL)
	if err := os.WriteFile(filepath.Join(home, ".a2a.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	tool := outbound.TaskTool{Manager: outbound.New(home, func() string { return "caller" }, nil)}
	do := func(args map[string]any) (string, *a2a.Task) {
		t.Helper()
		out, err := tool.Execute(t.Context(), args)
		if err != nil {
			t.Fatal(err)
		}
		var res struct {
			Ref  string
			Task *a2a.Task
		}
		if err := json.Unmarshal([]byte(out.Text), &res); err != nil || res.Ref == "" || res.Task == nil {
			t.Fatalf("result %s: %v", out.Text, err)
		}
		return res.Ref, res.Task
	}
	ref, task := do(map[string]any{"action": "send", "agent": "peer", "text": "review"})
	deadline := time.Now().Add(3 * time.Second)
	for !task.Status.State.Terminal() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		_, task = do(map[string]any{"action": "status", "ref": ref})
	}
	if task.Status.State != a2a.TaskStateCompleted || len(task.Artifacts) != 1 || task.Artifacts[0].Parts[0].Text() != "review complete" {
		t.Fatalf("unexpected final task: %+v", task)
	}
}

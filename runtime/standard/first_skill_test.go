package standard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nekocode/internal/config"
	"nekocode/internal/testutil"
	rt "nekocode/runtime"
)

func TestFirstManualSkillReachesModelAfterHostToolRegistration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	project := t.TempDir()
	t.Chdir(project)
	where := filepath.Join(project, ".nekocode", "skills", "tracer")
	if err := os.MkdirAll(where, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(where, "SKILL.md"), []byte("---\nname: tracer\ndescription: Test skill\n---\nRun the UNIQUE_WORKFLOW_MARKER_5347 work now.\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out := make(chan string, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Messages []struct{ Content string } }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		var sb strings.Builder
		for _, m := range body.Messages {
			sb.WriteString(m.Content)
			sb.WriteString("\n")
		}
		out <- sb.String()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"}}]}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	cfg := config.Config{Active: "local/test", Providers: []config.ProviderConfig{{Name: "local", Protocol: "openai", BaseURL: srv.URL, APIKey: "local-test", Models: []config.ModelDefinition{{Name: "test", Model: "gpt-4o"}}}}}
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	engine, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, engine.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	id, err := engine.StartRun(ctx, rt.Input{Text: "$tracer review the outline", EnsureSessionIdentity: true})
	if err != nil {
		t.Fatal(err)
	}
	if err = engine.WaitRun(ctx, id); err != nil {
		t.Fatal(err)
	}
	select {
	case body := <-out:
		if !strings.Contains(body, "UNIQUE_WORKFLOW_MARKER_5347") || !strings.Contains(body, "review the outline") {
			t.Fatal("first model request lost the selected skill or its arguments")
		}
	case <-ctx.Done():
		t.Fatal("no model request", ctx.Err())
	}
}

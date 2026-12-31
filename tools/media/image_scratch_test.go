package media_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/internal/config"
	"nekocode/protocol"
	"nekocode/tools"
	"nekocode/tools/core"
	"nekocode/tools/executor"
	"nekocode/tools/media"
	"nekocode/tools/workspace"
)

func TestExecutorImageUnderstandReadsScratchAlias(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"mobile viewport ok"}}]}`)
	}))
	defer server.Close()

	wsRoot := t.TempDir()
	hostScratch := t.TempDir()
	imgFile := filepath.Join(hostScratch, "mobile.png")
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0, 'I', 'H', 'D', 'R'}
	if err := os.WriteFile(imgFile, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	aliasDir := "/tmp/.nekocode-actor-test-img"

	ws := workspace.New(wsRoot, nil)
	if err := ws.RegisterScratchReadAlias(aliasDir, hostScratch); err != nil {
		t.Fatal(err)
	}
	imgTool := media.NewImageUnderstandTool([]config.ImageUnderstandConfig{{
		Name: "fast", Protocol: "openai", Model: "vision-1", BaseURL: server.URL,
	}})
	reg := tools.New(imgTool)
	reg.SetWorkspace(ws)

	exec := executor.NewExecutor(reg)
	exec.SetWorkspace(wsRoot, os.Getenv("HOME"))
	exec.SetConfirmFn(func(protocol.ConfirmRequest) protocol.ConfirmReply {
		return protocol.ConfirmReply{Allowed: true}
	})

	calls := []core.ToolCallItem{{
		ID:   "img-1",
		Name: "image_understand",
		Args: map[string]any{"path": filepath.Join(aliasDir, "mobile.png"), "prompt": "check layout"},
	}}
	batch, blocked := exec.AdmitBatch(context.Background(), calls)
	if blocked != nil {
		t.Fatalf("blocked: %+v", blocked)
	}
	res := batch.Execute(context.Background(), calls)[0]
	if res.Error != "" {
		t.Fatalf("image_understand rejected $NEKOCODE_SCRATCH image: %s", res.Error)
	}
	if !strings.Contains(res.Output, "mobile viewport ok") {
		t.Fatalf("unexpected output: %q", res.Output)
	}
}

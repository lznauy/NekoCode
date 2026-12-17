package integration_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"nekocode/agent"
	"nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/protocol"
	"nekocode/provider/llm"
	"nekocode/provider/types"
	"nekocode/tools/catalog"
	"nekocode/tools/workspace"
)

type btwModel struct {
	llm.RequestClient
	started chan struct{}
	main    chan types.StreamToken
	t       *testing.T
}

func (b *btwModel) ChatStreamWithOptions(ctx context.Context, m []types.Message, tools []types.ToolDef, o types.RequestOptions) (<-chan types.StreamToken, <-chan error) {
	if !strings.HasSuffix(m[len(m)-1].Content, "side?") {
		close(b.started)
		return b.main, nil
	}
	if len(tools) > 0 || o.MaxTokens == nil || *o.MaxTokens != 1024 || o.DisableThinking != nil {
		b.t.Error("invalid side options")
	}
	var visible string
	for _, msg := range m {
		visible += msg.Content
	}
	if !strings.Contains(visible, "foreground task") || strings.Contains(visible, "later") {
		b.t.Error("wrong snapshot")
	}
	c := make(chan types.StreamToken, 1)
	c <- types.StreamToken{Content: "answer", ReasoningContent: "private", FinishReason: "stop"}
	close(c)
	return c, nil
}

func TestSideQuestionDuringRun(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client := &btwModel{started: make(chan struct{}), main: make(chan types.StreamToken, 1), t: t}
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(t.TempDir(), nil)})
	cm := contextmgr.New(contextmgr.Config{ContextWindow: 64000})
	a := agent.New(ctx, agent.Config{Model: client, Context: cm, Policy: policy.New(), Tools: box.Registry})
	done := make(chan *agent.RunResult, 1)
	go func() { done <- a.RunContext(ctx, "foreground task", nil, func(protocol.StepEvent) {}) }()
	select {
	case <-client.started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	ask, err := a.PrepareSideQuestion("side?")
	if err != nil {
		t.Fatal(err)
	}
	cm.AddUser("later", nil)
	before := len(cm.Snapshot().Messages)
	stopped, stop := context.WithCancel(ctx)
	stop()
	if _, err := ask(stopped); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	answer, err := ask(ctx)
	if err != nil || answer != "answer" || len(cm.Snapshot().Messages) != before {
		t.Fatalf("answer %q err %v", answer, err)
	}
	client.main <- types.StreamToken{Content: "main answer", FinishReason: "stop"}
	close(client.main)
	select {
	case r := <-done:
		if r.Error != nil || r.FinalOutput != "main answer" {
			t.Fatalf("%+v", r)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

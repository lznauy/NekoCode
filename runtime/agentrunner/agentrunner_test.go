package agentrunner

import (
	"context"
	"testing"

	"nekocode/agent"
	"nekocode/agent/contextmgr"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/runtime/api"
	"nekocode/tools"
)

const fenced = "```json\n[1,2]\n```"

type jsonModel struct{}

func (jsonModel) Chat(context.Context, []types.Message, []types.ToolDef) (*types.Response, error) {
	panic("unexpected non-streaming call")
}
func (jsonModel) ChatStream(context.Context, []types.Message, []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	ch := make(chan types.StreamToken, 3)
	ch <- types.StreamToken{ReasoningContent: "first "}
	ch <- types.StreamToken{ReasoningContent: "second"}
	ch <- types.StreamToken{Content: fenced}
	close(ch)
	return ch, nil
}

type appendHost struct{ visible, reasoning string }

func (h *appendHost) Text(s string)                                       { h.visible += s }
func (h *appendHost) Reason(s string)                                     { h.reasoning += s }
func (*appendHost) Phase(string)                                          {}
func (*appendHost) Step(protocol.StepEvent)                               {}
func (*appendHost) Todos([]protocol.TodoItem)                             {}
func (*appendHost) Confirm(protocol.ConfirmRequest) protocol.ConfirmReply { return protocol.Deny() }
func (*appendHost) Ask(protocol.QuestionRequest) protocol.QuestionReply {
	return protocol.QuestionReply{Rejected: true}
}

type resetHost struct {
	appendHost
	resets int
}

func (h *resetHost) ResetText() { h.visible = ""; h.resets++ }

func TestStreamResetCapabilityIsScopedToRun(t *testing.T) {
	a := agent.New(t.Context(), agent.Config{Context: contextmgr.New(contextmgr.Config{ContextWindow: 128000}), Tools: tools.New(), Model: jsonModel{}})
	r := New(a)
	ctx := agent.WithDeliveryOptions(t.Context(), agent.DeliveryOptions{Format: agent.JSONAnswer})
	for _, reset := range []bool{true, false, true} {
		h := &resetHost{}
		var host api.RunHost = &h.appendHost
		want, resets := fenced, 0
		if reset {
			host = h
			want, resets = "[1,2]", 1
		}
		final, err := r.Run(ctx, "return the list", host)
		if h.reasoning != "first second" {
			t.Fatalf("reasoning = %q", h.reasoning)
		}
		if err != nil || final != "[1,2]" || h.visible != want || h.resets != resets {
			t.Fatalf("reset=%v final=%q visible=%q resets=%d err=%v", reset, final, h.visible, h.resets, err)
		}
	}
}

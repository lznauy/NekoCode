package agent

import (
	"context"
	"errors"
	"strings"

	"nekocode/agent/internal/llmstream"
	textutil "nekocode/internal/text"
	"nekocode/provider/llm"
	"nekocode/provider/types"
)

// PrepareSideQuestion pins evidence now. The returned request owns no run,
// tools, steering channel or write path back into the session.
func (a *Agent) PrepareSideQuestion(question string) (func(context.Context) (string, error), error) {
	return a.prepareSideQuestion(question, types.RoleIdentity{}, nil)
}

// PrepareSideQuestionForRole scopes evidence to the host's current permission revision.
func (a *Agent) PrepareSideQuestionForRole(question string, owner types.RoleIdentity) (func(context.Context) (string, error), error) {
	return a.prepareSideQuestion(question, owner, nil)
}

func (a *Agent) prepareSideQuestion(question string, owner types.RoleIdentity, usage func(types.StreamUsage)) (func(context.Context) (string, error), error) {
	client, ok := a.deps.llmClient.(llm.RequestClient)
	if !ok || a.deps.ctxMgr == nil {
		return nil, errors.New("btw: model unavailable or missing per-request options")
	}
	limit := 1024
	if n := llm.MaxOutputTokensFor(client); n > 0 {
		limit = min(limit, n)
	}
	messages, err := a.deps.ctxMgr.SideQuestionMessagesForRole(question, limit, owner)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		result, err := llmstream.CallLLM(client, llmstream.LLMCallOptions{
			Ctx: ctx, Source: "btw", Messages: messages,
			Request:   types.RequestOptions{MaxTokens: &limit},
			Callbacks: llmstream.StreamCallbacks{OnUsage: usage},
		})
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err != nil {
			return "", err
		}
		if result == nil || len(result.ToolCalls) > 0 {
			return "", errors.New("btw: expected a text answer")
		}
		var decoder textutil.AssistantTextDecoder
		answer := strings.TrimSpace(decoder.Decode(result.Text) + decoder.Finish())
		if answer == "" {
			return "", errors.New("btw: empty answer")
		}
		return answer, nil
	}, nil
}

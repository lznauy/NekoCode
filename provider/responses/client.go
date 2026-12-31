// Package responses implements the OpenAI Responses API (/v1/responses) client.
package responses

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	utilhttp "nekocode/internal/httpx"
	logger "nekocode/internal/logging"
	"nekocode/internal/url"
	"nekocode/protocol"
	"nekocode/provider/types"
)

type Client struct {
	types.BaseClient
}

func New(apiKey, baseURL, model string) *Client {
	return &Client{
		BaseClient: types.BaseClient{
			APIKey:    apiKey,
			BaseURL:   types.ModelBaseURL("openai-responses", baseURL),
			Model:     model,
			MaxTokens: 32768,
		},
	}
}

func (c *Client) headers() map[string]string {
	headers := map[string]string{}
	if c.APIKey != "" {
		headers["Authorization"] = "Bearer " + c.APIKey
	}
	return headers
}

func (c *Client) RequestMeta() types.RequestMeta {
	reasoning := c.ReasoningSettings()
	return types.RequestMeta{
		Model:           c.Model,
		Protocol:        "openai-responses",
		BaseURL:         c.BaseURL,
		RequestedEffort: reasoning.RequestedValue(),
		EffectiveEffort: reasoning.EffectiveValue(),
	}
}

func (c *Client) endpoint(path string) string {
	return url.JoinURLPathWithVersion(c.BaseURL, "v1", path)
}

func (c *Client) Chat(ctx context.Context, messages []types.Message, tools []types.ToolDef) (*types.Response, error) {
	return c.ChatWithOptions(ctx, messages, tools, types.RequestOptions{})
}

func (c *Client) ChatWithOptions(ctx context.Context, messages []types.Message, tools []types.ToolDef, options types.RequestOptions) (*types.Response, error) {
	scoped := &Client{BaseClient: c.ForRequest(options)}
	body := scoped.buildBody(messages, tools, false)
	data, err := types.DoJSONRequest(ctx, scoped.endpoint("responses"), scoped.headers(), body)
	if err != nil {
		return nil, err
	}
	return parseResponse(data)
}

func (c *Client) ChatStream(ctx context.Context, messages []types.Message, tools []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	return c.ChatStreamWithOptions(ctx, messages, tools, types.RequestOptions{})
}

func (c *Client) ChatStreamWithOptions(ctx context.Context, messages []types.Message, tools []types.ToolDef, options types.RequestOptions) (<-chan types.StreamToken, <-chan error) {
	scoped := &Client{BaseClient: c.ForRequest(options)}
	return types.StartJSONStream(ctx, scoped.RequestMeta(), scoped.endpoint("responses"), scoped.headers(),
		func() any { return scoped.buildBody(messages, tools, true) },
		func(resp *http.Response, tokenCh chan<- types.StreamToken) error {
			state := newStreamState(func(tok types.StreamToken) error {
				return types.SendStreamToken(ctx, tokenCh, tok)
			})
			return types.ReadSSE(ctx, resp, tokenCh, func(data string, _ chan<- types.StreamToken) error {
				return state.consume(data)
			}, func() bool { return state.completed })
		})
}

func (c *Client) buildBody(messages []types.Message, tools []types.ToolDef, stream bool) map[string]any {
	settings := c.ReasoningSettings()
	instructions, input := c.toInput(messages)
	body := map[string]any{
		"model":  c.Model,
		"input":  input,
		"stream": stream,
		"store":  false,
	}
	if instructions != "" {
		body["instructions"] = instructions
	}
	if maxTokens := c.GetMaxTokens(); maxTokens > 0 {
		body["max_output_tokens"] = maxTokens
	}
	if c.Temperature != 0 {
		body["temperature"] = c.Temperature
	}
	if len(tools) > 0 {
		body["tools"] = toTools(tools)
		body["tool_choice"] = "auto"
	}
	if settings.Disabled {
		if settings.DisableEffort != "" {
			body["reasoning"] = map[string]string{"effort": settings.DisableEffort}
		}
	} else if settings.Effort != "" {
		body["reasoning"] = map[string]string{"effort": settings.Effort}
	}
	return body
}

func toTools(tools []types.ToolDef) []map[string]any {
	out := make([]map[string]any, len(tools))
	for i, t := range tools {
		out[i] = map[string]any{
			"type":        "function",
			"name":        t.Function.Name,
			"description": t.Function.Description,
			"parameters":  t.Function.Parameters,
		}
	}
	return out
}

func (c *Client) toInput(messages []types.Message) (string, []any) {
	var instructions strings.Builder
	input := make([]any, 0, len(messages))
	strippedImages, strippedMessages := 0, 0
	for _, m := range messages {
		if m.Source == types.MessageSourceCompaction {
			if m.Content != "" {
				input = append(input, map[string]any{
					"type":              "compaction",
					"encrypted_content": m.Content,
				})
			}
			continue
		}
		if m.Role == "system" {
			if m.Source == types.MessageSourceVolatileTail {
				if m.Content != "" {
					input = append(input, map[string]any{
						"type":    "message",
						"role":    "user",
						"content": m.Content,
					})
				}
				continue
			}
			if m.Content == "" {
				continue
			}
			if instructions.Len() > 0 {
				instructions.WriteString("\n\n")
			}
			instructions.WriteString(m.Content)
			continue
		}
		if m.Role == "tool" {
			input = append(input, map[string]any{
				"type":    "function_call_output",
				"call_id": m.ToolCallID,
				"output":  m.Content,
			})
			continue
		}
		if m.Role == "assistant" {
			if m.Content != "" && !(len(m.ToolCalls) > 0 && strings.TrimSpace(m.Content) == ".") {
				input = append(input, map[string]any{
					"type": "message",
					"role": "assistant",
					"content": []map[string]any{
						{"type": "output_text", "text": m.Content},
					},
				})
			}
			for _, tc := range m.ToolCalls {
				args := tc.Function.Arguments
				if args == "" {
					args = "{}"
				}
				input = append(input, map[string]any{
					"type":      "function_call",
					"call_id":   tc.ID,
					"name":      tc.Function.Name,
					"arguments": args,
				})
			}
			continue
		}
		// User (or fallback) message.
		var content any = m.Content
		if c.Vision && m.Role == "user" && len(m.Images) > 0 {
			if parts := imageInputParts(m); parts != nil {
				content = parts
			}
		} else if !c.Vision && m.Role == "user" && len(m.Images) > 0 {
			strippedImages += len(m.Images)
			strippedMessages++
		}
		input = append(input, map[string]any{
			"type":    "message",
			"role":    "user",
			"content": content,
		})
	}
	if strippedImages > 0 {
		c.LogVisionStripped("openai-responses", strippedImages, strippedMessages)
	}
	return instructions.String(), input
}

func imageInputParts(m types.Message) []map[string]any {
	parts := make([]map[string]any, 0, len(m.Images)+1)
	if m.Content != "" {
		parts = append(parts, map[string]any{"type": "input_text", "text": m.Content})
	}
	loaded := 0
	for _, image := range m.Images {
		data, mediaType, ok := types.LoadImage(image)
		if !ok {
			logger.Log("openai-responses vision: skipped unreadable image %s", image.Path)
			continue
		}
		parts = append(parts, map[string]any{
			"type":      "input_image",
			"image_url": "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(data),
		})
		loaded++
	}
	if loaded == 0 {
		return nil
	}
	return parts
}

type wireUsage struct {
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	TotalTokens        int `json:"total_tokens"`
	InputTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"input_tokens_details,omitempty"`
	OutputTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"output_tokens_details,omitempty"`
}

func normalizeUsage(u *wireUsage) types.StreamUsage {
	if u == nil {
		return types.StreamUsage{}
	}
	out := types.StreamUsage{
		PromptTokens:     u.InputTokens,
		CompletionTokens: u.OutputTokens,
		TotalTokens:      u.TotalTokens,
		UsageReported:    true,
	}
	if u.InputTokensDetails != nil {
		out.CacheUsageReported = true
		out.CacheHitTokens = u.InputTokensDetails.CachedTokens
	}
	if u.OutputTokensDetails != nil {
		out.ReasoningTokens = u.OutputTokensDetails.ReasoningTokens
	}
	out.Normalize()
	return out
}

type wireOutputContent struct {
	Type    string `json:"type"`
	Text    string `json:"text,omitempty"`
	Refusal string `json:"refusal,omitempty"`
}

type wireOutputItem struct {
	ID               string              `json:"id,omitempty"`
	Type             string              `json:"type"`
	Role             string              `json:"role,omitempty"`
	CallID           string              `json:"call_id,omitempty"`
	Name             string              `json:"name,omitempty"`
	Arguments        string              `json:"arguments,omitempty"`
	Content          []wireOutputContent `json:"content,omitempty"`
	Summary          []wireOutputContent `json:"summary,omitempty"`
	EncryptedContent string              `json:"encrypted_content,omitempty"`
}

type wireIncompleteDetails struct {
	Reason string `json:"reason"`
}

type wireResponse struct {
	types.ErrorEnvelope
	ID                string                 `json:"id"`
	Status            string                 `json:"status"`
	IncompleteDetails *wireIncompleteDetails `json:"incomplete_details,omitempty"`
	Output            []wireOutputItem       `json:"output"`
	Usage             *wireUsage             `json:"usage,omitempty"`
}

func mapIncompleteReason(details *wireIncompleteDetails) string {
	if details == nil {
		return "length"
	}
	switch details.Reason {
	case "max_output_tokens":
		return "length"
	case "content_filter":
		return "content_filter"
	case "":
		return "length"
	default:
		return details.Reason
	}
}

func parseResponse(data []byte) (*types.Response, error) {
	var raw wireResponse
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	if err := raw.ResponseError(data); err != nil {
		return nil, err
	}
	if raw.Status == "failed" {
		return nil, utilhttp.NewHTTPError(http.StatusInternalServerError, string(data))
	}
	var text strings.Builder
	var reasoning strings.Builder
	var calls []types.ToolCall
	refused := false
	for _, item := range raw.Output {
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				switch part.Type {
				case "output_text", "text":
					text.WriteString(part.Text)
				case "refusal":
					refused = true
				}
			}
		case "reasoning":
			for _, part := range item.Summary {
				if part.Text != "" {
					reasoning.WriteString(part.Text)
				}
			}
		case "function_call":
			callID := item.CallID
			if callID == "" {
				callID = item.ID
			}
			calls = append(calls, types.ToolCall{
				Index: len(calls),
				ID:    callID,
				Type:  "function",
				Function: types.FunctionCall{
					Name:      item.Name,
					Arguments: item.Arguments,
				},
			})
		}
	}
	finishReason := "stop"
	switch {
	case refused:
		finishReason = "refusal"
	case raw.Status == "incomplete":
		finishReason = mapIncompleteReason(raw.IncompleteDetails)
	case len(calls) > 0:
		finishReason = "tool_calls"
	}
	return &types.Response{
		ID: raw.ID,
		Choices: []types.Choice{{
			Message: types.Message{
				Role:             "assistant",
				Content:          text.String(),
				ReasoningContent: reasoning.String(),
				ToolCalls:        calls,
			},
			FinishReason: finishReason,
		}},
		Usage: normalizeUsage(raw.Usage),
	}, nil
}

func failedResponseError(raw json.RawMessage, full []byte) error {
	if len(raw) > 0 && string(raw) != "null" {
		env := types.ErrorEnvelope{Error: raw}
		if err := env.ResponseError(full); err != nil {
			return err
		}
	}
	return fmt.Errorf("%w: response failed", protocol.ErrIncompleteResponse)
}

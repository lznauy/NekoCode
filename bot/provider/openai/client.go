package openai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	neturl "net/url"
	"strings"

	"nekocode/bot/provider/types"
	"nekocode/bot/reasoning"
	"nekocode/logger"
	"nekocode/protocol"
	"nekocode/util/url"
)

type streamChunk struct {
	types.ErrorEnvelope
	Choices           []json.RawMessage  `json:"choices"`
	Usage             *types.StreamUsage `json:"usage"`
	SystemFingerprint string             `json:"system_fingerprint"`
}

type delta struct {
	Refusal          string `json:"refusal"`
	Content          string `json:"content"`
	ReasoningContent string `json:"reasoning_content"`
	ToolCalls        []struct {
		Index    *int               `json:"index"`
		ID       string             `json:"id"`
		Function types.FunctionCall `json:"function"`
	} `json:"tool_calls,omitempty"`
}

type apiMessage struct {
	Role             string           `json:"role"`
	Content          any              `json:"content"` // string, or []contentPart for vision user messages
	ReasoningContent *string          `json:"reasoning_content,omitempty"`
	Name             string           `json:"name,omitempty"`
	ToolCalls        []types.ToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string           `json:"tool_call_id,omitempty"`
}

// contentPart is one OpenAI multimodal content part. Text parts carry the
// message text; image parts reference local files as data URLs.
type contentPart struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *imageURL `json:"image_url,omitempty"`
}

type imageURL struct {
	URL string `json:"url"`
}

type Client struct {
	types.BaseClient
}

func New(apiKey, baseURL, model string) *Client {
	if baseURL == "" {
		baseURL = "https://api.deepseek.com/v1"
	}
	return &Client{
		BaseClient: types.BaseClient{
			APIKey:    apiKey,
			BaseURL:   baseURL,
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
	return types.RequestMeta{Model: c.Model, Protocol: "openai", BaseURL: c.BaseURL,
		RequestedEffort: reasoning.RequestedValue(), EffectiveEffort: reasoning.EffectiveValue()}
}

func (c *Client) endpoint(path string) string {
	return url.JoinURLPathWithVersion(c.BaseURL, "v1", path)
}

func (c *Client) Chat(ctx context.Context, messages []types.Message, tools []types.ToolDef) (*types.Response, error) {
	return c.ChatWithOptions(ctx, messages, tools, types.RequestOptions{})
}

func (c *Client) ChatWithOptions(ctx context.Context, messages []types.Message, tools []types.ToolDef, options types.RequestOptions) (*types.Response, error) {
	scoped := &Client{BaseClient: c.BaseClient.ForRequest(options)}
	return scoped.chat(ctx, messages, tools)
}

func (c *Client) chat(ctx context.Context, messages []types.Message, tools []types.ToolDef) (*types.Response, error) {
	body := c.buildBody(messages, tools, false)
	data, err := types.DoJSONRequest(ctx, c.endpoint("chat/completions"), c.headers(), body)
	if err != nil {
		return nil, err
	}
	var r types.Response
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	r.Usage.Normalize()
	return &r, nil
}

func (c *Client) ChatStream(ctx context.Context, messages []types.Message, tools []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	return c.ChatStreamWithOptions(ctx, messages, tools, types.RequestOptions{})
}

func (c *Client) ChatStreamWithOptions(ctx context.Context, messages []types.Message, tools []types.ToolDef, options types.RequestOptions) (<-chan types.StreamToken, <-chan error) {
	scoped := &Client{BaseClient: c.BaseClient.ForRequest(options)}
	return scoped.chatStream(ctx, messages, tools)
}

func (c *Client) chatStream(ctx context.Context, messages []types.Message, tools []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	tokenCh := make(chan types.StreamToken)
	errCh := make(chan error, 1)

	go func() {
		defer close(tokenCh)
		defer close(errCh)

		body := c.buildBody(messages, tools, true)
		meta := c.RequestMeta()
		if err := types.SendStreamToken(ctx, tokenCh, types.StreamToken{Request: &meta}); err != nil {
			errCh <- err
			return
		}
		resp, err := types.PostJSON(ctx, types.SharedHTTPStreamClient, c.endpoint("chat/completions"), c.headers(), body)
		if err != nil {
			errCh <- err
			return
		}

		finishReason := ""
		multipleChoices := false
		unindexedChoice := false
		types.StreamSSE(ctx, resp, tokenCh, errCh, func(data string, tokenCh chan<- types.StreamToken) error {
			var chunk streamChunk
			raw := []byte(data)
			if err := json.Unmarshal(raw, &chunk); err != nil {
				if providerErr := types.StreamError(data); providerErr != nil {
					return providerErr
				}
				if raw := bytes.TrimSpace(raw); len(raw) > 0 && raw[0] == '{' {
					return fmt.Errorf("%w: malformed stream chunk", protocol.ErrIncompleteResponse)
				}
				logger.Log("openai stream: ignored unparseable SSE payload (%d bytes)", len(data))
				return nil
			}
			if err := chunk.ResponseError(raw); err != nil {
				return err
			}
			if chunk.Usage != nil {
				chunk.Usage.SystemFingerprint = chunk.SystemFingerprint
				chunk.Usage.Normalize()
			}
			// This client requests one completion. Other candidate indices have
			// independent text, tool calls, and finish reasons.
			var primary json.RawMessage
			for _, raw := range chunk.Choices {
				var header struct {
					Index json.RawMessage `json:"index"`
				}
				if err := json.Unmarshal(raw, &header); err != nil {
					return fmt.Errorf("%w: malformed choice index", protocol.ErrIncompleteResponse)
				}
				var index int
				if len(header.Index) == 0 {
					unindexedChoice = true
					if multipleChoices || len(chunk.Choices) > 1 {
						return fmt.Errorf("%w: ambiguous choice without an index", protocol.ErrIncompleteResponse)
					}
				} else if string(header.Index) == "null" || json.Unmarshal(header.Index, &index) != nil || index < 0 {
					return fmt.Errorf("%w: invalid choice index", protocol.ErrIncompleteResponse)
				}
				if index != 0 {
					if unindexedChoice {
						return fmt.Errorf("%w: multiple candidates after an unindexed choice", protocol.ErrIncompleteResponse)
					}
					multipleChoices = true
				}
				if index == 0 {
					if primary != nil {
						return fmt.Errorf("%w: repeated primary choice", protocol.ErrIncompleteResponse)
					}
					primary = raw
				}
			}
			if primary == nil {
				// Mimo sends usage in a separate final chunk with empty choices.
				if chunk.Usage != nil {
					if err := types.SendStreamToken(ctx, tokenCh, types.StreamToken{Usage: chunk.Usage}); err != nil {
						return err
					}
				}
				return nil
			}
			var choice struct {
				Delta        delta  `json:"delta"`
				FinishReason string `json:"finish_reason"`
			}
			if err := json.Unmarshal(primary, &choice); err != nil {
				if terminal := types.StreamCompletionError(choice.FinishReason, false); terminal != nil {
					return terminal
				}
				return fmt.Errorf("%w: malformed stream choice", protocol.ErrIncompleteResponse)
			}
			delta := choice.Delta
			if finishReason != "" {
				if delta.Content != "" || delta.ReasoningContent != "" || delta.Refusal != "" || len(delta.ToolCalls) != 0 {
					return fmt.Errorf("%w: provider sent output after finish_reason", protocol.ErrIncompleteResponse)
				}
				if choice.FinishReason != "" && choice.FinishReason != finishReason {
					return fmt.Errorf("%w: provider changed finish_reason", protocol.ErrIncompleteResponse)
				}
			}
			if choice.FinishReason != "" {
				finishReason = choice.FinishReason
			}
			token := types.StreamToken{
				Content:          delta.Content,
				ReasoningContent: delta.ReasoningContent,
				Usage:            chunk.Usage,
				FinishReason:     choice.FinishReason,
				Refused:          delta.Refusal != "",
			}
			if token.Content != "" || token.ReasoningContent != "" || token.Usage != nil || token.FinishReason != "" || token.Refused {
				if err := types.SendStreamToken(ctx, tokenCh, token); err != nil {
					return err
				}
			}
			for _, tc := range delta.ToolCalls {
				if tc.Index == nil || *tc.Index < 0 {
					return fmt.Errorf("%w: tool call requires a non-negative index", protocol.ErrIncompleteResponse)
				}
				if err := types.SendStreamToken(ctx, tokenCh, types.StreamToken{
					ToolCallDelta: &types.ToolCallDelta{
						Index: *tc.Index, ID: tc.ID, Name: tc.Function.Name, Arguments: tc.Function.Arguments,
					},
				}); err != nil {
					return err
				}
			}
			return nil
		}, func() bool { return finishReason != "" })
	}()

	return tokenCh, errCh
}

// SetTokenOptions applies the completion limit and requests official streamed
// usage. Compatible endpoints keep their existing field names and options.
func SetTokenOptions(body map[string]any, endpoint string, limit int) {
	u, err := neturl.Parse(endpoint)
	if err == nil && strings.EqualFold(u.Hostname(), "api.openai.com") {
		body["max_completion_tokens"] = limit
		if body["stream"] == true {
			body["stream_options"] = map[string]bool{"include_usage": true}
		}
		return
	}
	body["max_tokens"] = limit
}

func (c *Client) buildBody(messages []types.Message, tools []types.ToolDef, stream bool) map[string]any {
	settings := c.ReasoningSettings()
	body := map[string]any{
		"model": c.Model, "messages": c.toAPIMessages(messages, settings),
		"stream": stream,
	}
	SetTokenOptions(body, c.BaseURL, c.GetMaxTokens())
	if c.Temperature != 0 {
		body["temperature"] = c.Temperature
	}
	if len(tools) > 0 {
		body["tools"] = tools
		if settings.Replay != reasoning.ReplayToolCalls {
			body["tool_choice"] = "auto"
		}
	}
	if settings.Disabled {
		if settings.DisableEffort != "" {
			body["reasoning_effort"] = settings.DisableEffort
		}
		if settings.ThinkingMode != "" {
			body["thinking"] = map[string]string{"type": "disabled"}
		}
	} else if settings.Effort != "" {
		body["reasoning_effort"] = settings.Effort
		if settings.ThinkingMode != "" {
			body["thinking"] = map[string]string{"type": settings.ThinkingMode}
		}
	}
	return body
}

// toAPIMessages converts internal messages to the wire format, preserving
// their order and positions. Dynamic controller state is already represented
// as tagged user messages in the append-only history; moving or hoisting any
// message here would invalidate the provider's cached prefix. When vision is
// enabled, user messages carrying Images become multimodal content arrays;
// otherwise Images are stripped and the placeholder text plus
// image_attachments envelope remain the only image trace.
func (c *Client) toAPIMessages(messages []types.Message, reasoning types.ReasoningSettings) []apiMessage {
	out := make([]apiMessage, 0, len(messages))
	for _, m := range messages {
		if m.Role == "system" && m.Content == "" {
			continue
		}
		wire := apiMessage{
			Role:       m.Role,
			Content:    m.Content,
			Name:       m.Name,
			ToolCalls:  m.ToolCalls,
			ToolCallID: m.ToolCallID,
		}
		if content, replay := types.ReasoningForRequest(m, reasoning); replay {
			wire.ReasoningContent = &content
		}
		if c.Vision && m.Role == "user" && len(m.Images) > 0 {
			if parts := imageContentParts(m); parts != nil {
				wire.Content = parts
			}
		} else if !c.Vision && m.Role == "user" && len(m.Images) > 0 {
			logger.Log("openai vision: model is not vision-capable, %d image(s) stripped from request", len(m.Images))
		}
		out = append(out, wire)
	}
	return out
}

// imageContentParts builds the multimodal content array for one user message:
// the text part first, then one image part per readable attachment. Missing
// files are skipped with a log trail so one deleted temp image cannot fail an
// entire conversation; when nothing loads the caller keeps plain text.
func imageContentParts(m types.Message) []contentPart {
	parts := make([]contentPart, 0, len(m.Images)+1)
	if m.Content != "" {
		parts = append(parts, contentPart{Type: "text", Text: m.Content})
	}
	loaded := 0
	for _, image := range m.Images {
		data, mediaType, ok := types.LoadImage(image)
		if !ok {
			logger.Log("openai vision: skipped unreadable image %s", image.Path)
			continue
		}
		parts = append(parts, contentPart{
			Type:     "image_url",
			ImageURL: &imageURL{URL: "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(data)},
		})
		loaded++
	}
	if loaded > 0 {
		logger.Log("openai vision: encoded %d image(s) as native content parts", loaded)
	}
	if loaded == 0 {
		return nil
	}
	return parts
}

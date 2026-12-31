package openai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	neturl "net/url"
	"strconv"
	"strings"

	logger "nekocode/internal/logging"
	"nekocode/internal/url"
	"nekocode/protocol"
	"nekocode/provider/reasoning"
	"nekocode/provider/types"
)

type streamChunk struct {
	types.ErrorEnvelope
	Choices           []json.RawMessage  `json:"choices"`
	Usage             *types.StreamUsage `json:"usage"`
	SystemFingerprint string             `json:"system_fingerprint"`
}

type streamChoice struct {
	Index        json.RawMessage `json:"index"`
	Delta        delta           `json:"delta"`
	FinishReason string          `json:"finish_reason"`
}

type delta struct {
	Refusal          string `json:"refusal"`
	Content          string `json:"content"`
	ReasoningContent string `json:"reasoning_content"`
	Reasoning        string `json:"reasoning"`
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
	return &Client{
		BaseClient: types.BaseClient{
			APIKey:    apiKey,
			BaseURL:   types.ModelBaseURL("openai", baseURL),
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
	scoped := &Client{BaseClient: c.ForRequest(options)}
	body := scoped.buildBody(messages, tools, false)
	data, err := types.DoJSONRequest(ctx, scoped.endpoint("chat/completions"), scoped.headers(), body)
	if err != nil {
		return nil, err
	}
	var r struct {
		types.Response
		Choices []struct {
			types.Choice
			Message struct {
				types.Message
				Reasoning string `json:"reasoning"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	resp := r.Response
	if len(r.Choices) > 0 {
		resp.Choices = make([]types.Choice, len(r.Choices))
		for i, ch := range r.Choices {
			choice := ch.Choice
			msg := ch.Message.Message
			if msg.ReasoningContent == "" {
				msg.ReasoningContent = ch.Message.Reasoning
			}
			choice.Message = msg
			resp.Choices[i] = choice
		}
	}
	resp.Usage.Normalize()
	return &resp, nil
}

func (c *Client) ChatStream(ctx context.Context, messages []types.Message, tools []types.ToolDef) (<-chan types.StreamToken, <-chan error) {
	return c.ChatStreamWithOptions(ctx, messages, tools, types.RequestOptions{})
}

func (c *Client) ChatStreamWithOptions(ctx context.Context, messages []types.Message, tools []types.ToolDef, options types.RequestOptions) (<-chan types.StreamToken, <-chan error) {
	scoped := &Client{BaseClient: c.ForRequest(options)}
	return types.StartJSONStream(ctx, scoped.RequestMeta(), scoped.endpoint("chat/completions"), scoped.headers(),
		func() any { return scoped.buildBody(messages, tools, true) },
		func(resp *http.Response, tokenCh chan<- types.StreamToken) error {
			var state streamState
			return types.ReadSSE(ctx, resp, tokenCh, func(data string, out chan<- types.StreamToken) error {
				return state.consume(ctx, data, out)
			}, func() bool { return state.finishReason != "" })
		})
}

type streamState struct {
	finishReason        string
	multiple, unindexed bool
}

// Only a single-candidate stream can omit index. Remember that decision
// across chunks, including events that contain only a secondary choice.
func (s *streamState) primary(choices []json.RawMessage) (streamChoice, error) {
	var primary streamChoice
	found := false
	for _, raw := range choices {
		if len(raw) == 0 || raw[0] != '{' {
			return streamChoice{}, fmt.Errorf("%w: malformed stream choice", protocol.ErrIncompleteResponse)
		}
		var choice streamChoice
		decodeErr := json.Unmarshal(raw, &choice)
		index := 0
		if len(choice.Index) == 0 {
			if s.multiple || len(choices) > 1 {
				return streamChoice{}, fmt.Errorf("%w: ambiguous choice without an index", protocol.ErrIncompleteResponse)
			}
			s.unindexed = true
		} else {
			var err error
			index, err = strconv.Atoi(string(choice.Index))
			if err != nil || index < 0 {
				return streamChoice{}, fmt.Errorf("%w: invalid choice index", protocol.ErrIncompleteResponse)
			}
		}
		// A secondary candidate's payload and terminal reason are independent.
		if index != 0 {
			if s.unindexed {
				return streamChoice{}, fmt.Errorf("%w: multiple candidates after an unindexed choice", protocol.ErrIncompleteResponse)
			}
			s.multiple = true
			continue
		}
		if found {
			return streamChoice{}, fmt.Errorf("%w: repeated primary choice", protocol.ErrIncompleteResponse)
		}
		if decodeErr != nil {
			if terminal := types.StreamCompletionError(choice.FinishReason, false); terminal != nil {
				return streamChoice{}, terminal
			}
			return streamChoice{}, fmt.Errorf("%w: malformed stream choice", protocol.ErrIncompleteResponse)
		}
		primary, found = choice, true
	}
	return primary, nil
}

func (s *streamState) consume(ctx context.Context, data string, tokenCh chan<- types.StreamToken) error {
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
	primary, err := s.primary(chunk.Choices)
	if err != nil {
		return err
	}
	// Some providers send usage alone in a final chunk with empty choices.
	d := primary.Delta
	reasoningText := d.ReasoningContent
	if reasoningText == "" {
		reasoningText = d.Reasoning
	}
	token := types.StreamToken{
		Content:          d.Content,
		ReasoningContent: reasoningText,
		Refused:          d.Refusal != "",
		FinishReason:     primary.FinishReason,
		Usage:            chunk.Usage,
	}
	hasText := token.Content != "" || token.ReasoningContent != "" || token.Refused
	if s.finishReason != "" {
		if hasText || len(d.ToolCalls) != 0 {
			return fmt.Errorf("%w: provider sent output after finish_reason", protocol.ErrIncompleteResponse)
		}
		if token.FinishReason != "" && token.FinishReason != s.finishReason {
			return fmt.Errorf("%w: provider changed finish_reason", protocol.ErrIncompleteResponse)
		}
	}
	if token.FinishReason != "" {
		s.finishReason = token.FinishReason
	}
	if hasText || token.Usage != nil || token.FinishReason != "" {
		if err := types.SendStreamToken(ctx, tokenCh, token); err != nil {
			return err
		}
	}
	for _, tc := range d.ToolCalls {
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
		switch settings.ThinkingMode {
		case "enable_thinking":
			body["enable_thinking"] = false
		case "":
		default:
			body["thinking"] = map[string]string{"type": "disabled"}
		}
	} else if settings.Effort != "" {
		body["reasoning_effort"] = settings.Effort
		switch settings.ThinkingMode {
		case "enable_thinking":
			body["enable_thinking"] = true
		case "":
		default:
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
	strippedImages, strippedMessages := 0, 0
	turnStart := types.ReplayTurnStart(messages)
	for i, m := range messages {
		if m.Source == types.MessageSourceCompaction {
			continue
		}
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
		if content, replay := types.ReasoningForRequestInTurn(m, reasoning, i >= turnStart); replay {
			wire.ReasoningContent = &content
		}
		if c.Vision && m.Role == "user" && len(m.Images) > 0 {
			if parts := imageContentParts(m); parts != nil {
				wire.Content = parts
			}
		} else if !c.Vision && m.Role == "user" && len(m.Images) > 0 {
			strippedImages += len(m.Images)
			strippedMessages++
		}
		out = append(out, wire)
	}
	if strippedImages > 0 {
		c.LogVisionStripped("openai", strippedImages, strippedMessages)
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

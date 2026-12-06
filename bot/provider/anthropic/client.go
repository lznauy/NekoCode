package anthropic

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	replay "nekocode/bot/reasoning"
	"strings"

	"nekocode/bot/provider/types"
	"nekocode/logger"
	"nekocode/protocol"
	textutil "nekocode/util/text"
	"nekocode/util/url"
)

type Client struct {
	types.BaseClient
}

func New(apiKey, baseURL, model string) *Client {
	if baseURL == "" {
		baseURL = "https://api.anthropic.com/v1"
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

// --- request/response types ---

type contentBlock struct {
	Data      string          `json:"data,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Thinking  *string         `json:"thinking,omitempty"`
	Signature string          `json:"signature,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
	Source    *imageSource    `json:"source,omitempty"`
}

// imageSource carries base64 image input for user messages.
type imageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type tool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	InputSchema any    `json:"input_schema"`
}

type message struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type request struct {
	Model        string          `json:"model"`
	MaxTokens    int             `json:"max_tokens"`
	Temperature  float64         `json:"temperature,omitempty"`
	System       string          `json:"system,omitempty"`
	Messages     []message       `json:"messages"`
	Tools        []tool          `json:"tools,omitempty"`
	Stream       bool            `json:"stream"`
	OutputConfig *outputConfig   `json:"output_config,omitempty"`
	Thinking     *thinkingConfig `json:"thinking,omitempty"`
}

type outputConfig struct {
	Effort string `json:"effort"`
}

type thinkingConfig struct {
	Type string `json:"type"`
}

type response struct {
	StopReason string         `json:"stop_reason"`
	ID         string         `json:"id"`
	Content    []contentBlock `json:"content"`
	Usage      wireUsage      `json:"usage"`
}

type wireUsage struct {
	InputTokens              int  `json:"input_tokens"`
	OutputTokens             int  `json:"output_tokens"`
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     *int `json:"cache_read_input_tokens"`
}

type sseEvent struct {
	types.ErrorEnvelope
	Type         string          `json:"type"`
	Index        *int            `json:"index"`
	Delta        json.RawMessage `json:"delta"`
	ContentBlock json.RawMessage `json:"content_block"`
	Usage        *wireUsage      `json:"usage"`
	Message      struct {
		Usage wireUsage `json:"usage"`
	} `json:"message"`
}

type contentDelta struct {
	Type        string  `json:"type"`
	Text        *string `json:"text"`
	Thinking    string  `json:"thinking"`
	Signature   string  `json:"signature"`
	PartialJSON *string `json:"partial_json"`
}

// --- conversion ---

func toTools(tools []types.ToolDef) []tool {
	if len(tools) == 0 {
		return nil
	}
	out := make([]tool, len(tools))
	for i, t := range tools {
		out[i] = tool{
			Name:        t.Function.Name,
			Description: t.Function.Description,
			InputSchema: t.Function.Parameters,
		}
	}
	return out
}

// orderedAssistantBlocks reuses the live message fields so compaction or a
// policy edit cannot resurrect text or tool calls from an older projection.
func orderedAssistantBlocks(msg types.Message) []contentBlock {
	var out []contentBlock
	text := msg.Content
	signed := msg.SignedThinking
	calls := make(map[string]types.ToolCall, len(msg.ToolCalls))
	for _, call := range msg.ToolCalls {
		calls[call.ID] = call
	}
	appendCall := func(call types.ToolCall) {
		out = append(out, contentBlock{Type: "tool_use", ID: call.ID, Name: call.Function.Name, Input: json.RawMessage(call.Function.Arguments)})
		delete(calls, call.ID)
	}
	for _, slot := range msg.ReplayBlocks {
		switch slot.Type {
		case "text":
			part, rest := slot.SplitText(text)
			if part != "" {
				out = append(out, contentBlock{Type: "text", Text: part})
			}
			text = rest
		case "thinking":
			if len(signed) > 0 {
				out = append(out, contentBlock{Type: "thinking", Thinking: &signed[0].Text, Signature: signed[0].Signature})
				signed = signed[1:]
			}
		case "redacted_thinking":
			out = append(out, contentBlock{Type: "redacted_thinking", Data: slot.Data})
		case "tool_use":
			if call, ok := calls[slot.ToolCallID]; ok {
				appendCall(call)
			}
		}
	}
	if text != "" {
		out = append(out, contentBlock{Type: "text", Text: text})
	}
	for _, call := range msg.ToolCalls {
		if _, ok := calls[call.ID]; ok {
			appendCall(call)
		}
	}
	return out
}

func (c *Client) toMessages(messages []types.Message, reasoning types.ReasoningSettings) ([]message, string) {
	var systemPrompt string
	var out []message

	for _, msg := range messages {
		if msg.Role == "system" {
			if msg.Source == types.MessageSourceVolatileTail {
				out = append(out, message{Role: "user", Content: msg.Content})
				continue
			}
			if systemPrompt != "" {
				systemPrompt += "\n\n"
			}
			systemPrompt += msg.Content
			continue
		}
		if msg.Role == "tool" {
			out = append(out, message{
				Role: "user",
				Content: []contentBlock{{
					Type:      "tool_result",
					ToolUseID: msg.ToolCallID,
					IsError:   msg.IsError,
					Content:   msg.Content,
				}},
			})
			continue
		}
		if msg.Role == "assistant" && reasoning.Replay == replay.ReplaySigned && len(msg.ReplayBlocks) > 0 {
			out = append(out, message{Role: msg.Role, Content: orderedAssistantBlocks(msg)})
			continue
		}
		if msg.Role == "assistant" && (len(msg.ToolCalls) > 0 || msg.ReasoningSignature != "" || len(msg.SignedThinking) != 0) {
			blocks := make([]contentBlock, 0, len(msg.ToolCalls)+2)
			if content, replay := types.ReasoningForRequest(msg, reasoning); replay {
				if len(msg.SignedThinking) > 0 {
					for _, b := range msg.SignedThinking {
						blocks = append(blocks, contentBlock{Type: "thinking", Thinking: &b.Text, Signature: b.Signature})
					}
				} else {
					blocks = append(blocks, contentBlock{Type: "thinking", Thinking: &content, Signature: msg.ReasoningSignature})
				}
			}
			if msg.Content != "" {
				blocks = append(blocks, contentBlock{Type: "text", Text: msg.Content})
			}
			for _, tc := range msg.ToolCalls {
				blocks = append(blocks, contentBlock{
					Type:  "tool_use",
					ID:    tc.ID,
					Name:  tc.Function.Name,
					Input: json.RawMessage(tc.Function.Arguments),
				})
			}
			out = append(out, message{Role: msg.Role, Content: blocks})
			continue
		}
		if c.Vision && msg.Role == "user" && len(msg.Images) > 0 {
			if blocks := userImageBlocks(msg); blocks != nil {
				out = append(out, message{Role: msg.Role, Content: blocks})
				continue
			}
		}
		out = append(out, message{Role: msg.Role, Content: msg.Content})
	}
	return out, systemPrompt
}

// userImageBlocks builds the multimodal content blocks for one user message:
// the image blocks first (Anthropic convention), then the text block.
// Missing files are skipped with a log trail; when nothing loads the caller
// falls back to plain text.
func userImageBlocks(msg types.Message) []contentBlock {
	blocks := make([]contentBlock, 0, len(msg.Images)+1)
	loaded := 0
	for _, image := range msg.Images {
		data, mediaType, ok := types.LoadImage(image)
		if !ok {
			logger.Log("anthropic vision: skipped unreadable image %s", image.Path)
			continue
		}
		blocks = append(blocks, contentBlock{
			Type: "image",
			Source: &imageSource{
				Type:      "base64",
				MediaType: mediaType,
				Data:      base64.StdEncoding.EncodeToString(data),
			},
		})
		loaded++
	}
	if loaded == 0 {
		return nil
	}
	if msg.Content != "" {
		blocks = append(blocks, contentBlock{Type: "text", Text: msg.Content})
	}
	return blocks
}

func toResponse(ar *response) *types.Response {
	resp := &types.Response{ID: ar.ID}
	var text string
	var reasoning string
	var signed []types.SignedThinkingBlock
	var layout []types.ReplayBlock
	var toolCalls []types.ToolCall
	for _, block := range ar.Content {
		switch block.Type {
		case "redacted_thinking":
			layout = append(layout, types.ReplayBlock{Type: block.Type, Data: block.Data})
		case "text":
			layout = append(layout, types.ReplayBlock{Type: block.Type, TextBytes: len(block.Text)})
			text += block.Text
		case "thinking":
			if block.Thinking != nil {
				reasoning += *block.Thinking
			}
			if block.Signature != "" {
				layout = append(layout, types.ReplayBlock{Type: block.Type})
				b := types.SignedThinkingBlock{Signature: block.Signature}
				if block.Thinking != nil {
					b.Text = *block.Thinking
				}
				signed = append(signed, b)
			}
		case "tool_use":
			layout = append(layout, types.ReplayBlock{Type: block.Type, ToolCallID: block.ID})
			toolCalls = append(toolCalls, types.ToolCall{
				ID:   block.ID,
				Type: "function",
				Function: types.FunctionCall{
					Name:      block.Name,
					Arguments: string(block.Input),
				},
			})
		}
	}
	resp.Choices = []types.Choice{{
		FinishReason: ar.StopReason,
		Message: types.Message{Role: "assistant", Content: text, ReasoningContent: reasoning,
			ReasoningSignature: types.SingleThinkingSignature(signed, reasoning), SignedThinking: signed, ReplayBlocks: layout, ToolCalls: toolCalls},
	}}
	resp.Usage = normalizeUsage(ar.Usage)
	return resp
}

func normalizeUsage(usage wireUsage) types.StreamUsage {
	created := intValue(usage.CacheCreationInputTokens)
	read := intValue(usage.CacheReadInputTokens)
	cacheReported := usage.CacheCreationInputTokens != nil || usage.CacheReadInputTokens != nil
	miss := 0
	if cacheReported {
		miss = usage.InputTokens + created
	}
	return types.StreamUsage{
		PromptTokens:       usage.InputTokens + created + read,
		CompletionTokens:   usage.OutputTokens,
		TotalTokens:        usage.InputTokens + created + read + usage.OutputTokens,
		CacheHitTokens:     read,
		CacheMissTokens:    miss,
		CacheUsageReported: cacheReported,
	}
}

func intValue(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}

// --- public ---

func (c *Client) buildRequest(messages []types.Message, tools []types.ToolDef, stream bool) *request {
	reasoning := c.ReasoningSettings()
	msgs, sys := c.toMessages(messages, reasoning)
	req := &request{
		Model:       c.Model,
		MaxTokens:   c.GetMaxTokens(),
		Temperature: c.Temperature,
		System:      sys,
		Messages:    msgs,
		Tools:       toTools(tools),
		Stream:      stream,
	}
	if !reasoning.Disabled && reasoning.Effort != "" {
		req.OutputConfig = &outputConfig{Effort: reasoning.Effort}
		if reasoning.ThinkingMode != "" {
			req.Thinking = &thinkingConfig{Type: reasoning.ThinkingMode}
		}
	}
	return req
}

func (c *Client) headers() map[string]string {
	headers := map[string]string{
		"anthropic-version": "2023-06-01",
	}
	if c.APIKey != "" {
		headers["x-api-key"] = c.APIKey
		headers["Authorization"] = "Bearer " + c.APIKey
	}
	return headers
}

func (c *Client) RequestMeta() types.RequestMeta {
	reasoning := c.ReasoningSettings()
	return types.RequestMeta{Model: c.Model, Protocol: "anthropic", BaseURL: c.BaseURL,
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
	body := c.buildRequest(messages, tools, false)
	data, err := types.DoJSONRequest(ctx, c.endpoint("messages"), c.headers(), body)
	if err != nil {
		return nil, err
	}
	var ar response
	if err := json.Unmarshal(data, &ar); err != nil {
		return nil, err
	}
	return toResponse(&ar), nil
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

		body := c.buildRequest(messages, tools, true)
		meta := c.RequestMeta()
		if err := types.SendStreamToken(ctx, tokenCh, types.StreamToken{Request: &meta}); err != nil {
			errCh <- err
			return
		}
		resp, err := types.PostJSON(ctx, types.SharedHTTPStreamClient, c.endpoint("messages"), c.headers(), body)
		if err != nil {
			errCh <- err
			return
		}

		type activeBlock struct {
			data         string
			textBytes    int
			kind         string
			id           string
			name         string
			initial      json.RawMessage
			hasArguments bool
			thinking     strings.Builder
			signature    string
		}
		blocks := make(map[int]*activeBlock)
		var ordered []*activeBlock
		var decoder textutil.AssistantTextDecoder
		var lastText *activeBlock
		explicitBlocks := false
		stopReason := ""

		err = types.ReadSSE(ctx, resp, tokenCh, func(data string, tokenCh chan<- types.StreamToken) error {
			var event sseEvent
			raw := []byte(data)
			if err := json.Unmarshal(raw, &event); err != nil {
				if providerErr := types.StreamError(data); providerErr != nil {
					return providerErr
				}
				if strings.HasPrefix(strings.TrimSpace(data), "{") {
					return fmt.Errorf("%w: malformed Anthropic stream event", protocol.ErrIncompleteResponse)
				}
				// Keep-alives and non-event payloads are ignored, but leave a
				// diagnosis trail: a stream of only such payloads yields an
				// empty response with no other error.
				logger.Log("anthropic stream: ignored unparseable SSE payload (%d bytes)", len(data))
				return nil
			}
			if err := event.ResponseError(raw); err != nil {
				return err
			}

			// Legacy text-only streams can omit block events and their index.
			index := 0
			if event.Index != nil {
				index = *event.Index
				if index < 0 {
					return fmt.Errorf("%w: negative content block index", protocol.ErrIncompleteResponse)
				}
			} else if event.Type == "content_block_start" || event.Type == "content_block_stop" || (explicitBlocks && event.Type == "content_block_delta") {
				return fmt.Errorf("%w: %s requires a content block index", protocol.ErrIncompleteResponse, event.Type)
			}
			if stopReason != "" {
				switch event.Type {
				case "message_start", "content_block_start", "content_block_delta", "content_block_stop":
					return fmt.Errorf("%w: provider sent %s after stop_reason", protocol.ErrIncompleteResponse, event.Type)
				}
			}
			switch event.Type {
			case "message_stop":
				return types.ErrStreamDone
			case "message_start":
				usage := event.Message.Usage
				if usage.InputTokens > 0 || usage.CacheCreationInputTokens != nil || usage.CacheReadInputTokens != nil {
					u := normalizeUsage(usage)
					if err := types.SendStreamToken(ctx, tokenCh, types.StreamToken{Usage: &u}); err != nil {
						return err
					}
				}
			case "content_block_start":
				explicitBlocks = true
				var cb contentBlock
				if err := json.Unmarshal(event.ContentBlock, &cb); err != nil || cb.Type == "" {
					return fmt.Errorf("%w: malformed content block at index %d", protocol.ErrIncompleteResponse, index)
				}
				if blocks[index] != nil {
					return fmt.Errorf("%w: content block %d restarted before it ended", protocol.ErrIncompleteResponse, index)
				}
				blocks[index] = &activeBlock{kind: cb.Type, id: cb.ID, name: cb.Name, initial: cb.Input, data: cb.Data}
				ordered = append(ordered, blocks[index])
				if cb.Type == "text" && cb.Text != "" {
					lastText = blocks[index]
					lastText.textBytes = len(decoder.Decode(cb.Text))
					return types.SendStreamToken(ctx, tokenCh, types.StreamToken{Content: cb.Text})
				}
				if cb.Type == "thinking" {
					block := blocks[index]

					block.signature = cb.Signature
					if cb.Thinking != nil && *cb.Thinking != "" {
						block.thinking.WriteString(*cb.Thinking)
						if err := types.SendStreamToken(ctx, tokenCh, types.StreamToken{ReasoningContent: *cb.Thinking}); err != nil {
							return err
						}
					}
					if cb.Signature != "" {
						if err := types.SendStreamToken(ctx, tokenCh, types.StreamToken{ReasoningSignature: cb.Signature}); err != nil {
							return err
						}
					}
				}
			case "content_block_delta":
				var delta contentDelta
				if err := json.Unmarshal(event.Delta, &delta); err != nil || delta.Type == "" {
					return fmt.Errorf("%w: malformed content delta at index %d", protocol.ErrIncompleteResponse, index)
				}
				block := blocks[index]
				var token types.StreamToken
				var expectedKind string
				switch delta.Type {
				case "text_delta":
					expectedKind = "text"
					if delta.Text == nil {
						return fmt.Errorf("%w: text_delta requires a string", protocol.ErrIncompleteResponse)
					}
					token.Content = *delta.Text
				case "thinking_delta":
					expectedKind = "thinking"
					token.ReasoningContent = delta.Thinking
				case "signature_delta":
					expectedKind = "thinking"
					token.ReasoningSignature = delta.Signature
				case "input_json_delta":
					if delta.PartialJSON == nil {
						return fmt.Errorf("%w: tool argument fragment must be a string at index %d", protocol.ErrIncompleteResponse, index)
					}
					if block != nil && block.kind == "server_tool_use" {
						return nil
					}
					if block == nil || block.kind != "tool_use" {
						return fmt.Errorf("%w: tool arguments have no open tool block at index %d", protocol.ErrIncompleteResponse, index)
					}
					if !block.hasArguments && *delta.PartialJSON != "" && len(block.initial) != 0 {
						var initial map[string]json.RawMessage
						if err := json.Unmarshal(block.initial, &initial); err != nil || initial == nil || len(initial) != 0 {
							return fmt.Errorf("%w: tool block %d has both initial input and streamed arguments", protocol.ErrIncompleteResponse, index)
						}
					}
					if *delta.PartialJSON == "" {
						return nil
					}
					block.hasArguments = true
					token.ToolCallDelta = &types.ToolCallDelta{Index: index, ID: block.id, Name: block.name, Arguments: *delta.PartialJSON}
					return types.SendStreamToken(ctx, tokenCh, token)
				default:
					return nil
				}
				// Some compatible providers send bare text deltas without block events.
				if explicitBlocks && (block == nil || block.kind != expectedKind) {
					return fmt.Errorf("%w: %s has no open %s block at index %d", protocol.ErrIncompleteResponse, delta.Type, expectedKind, index)
				}
				if block != nil && token.Content != "" {
					lastText = block
					block.textBytes += len(decoder.Decode(token.Content))
				}
				if block != nil && block.kind == "thinking" {
					block.thinking.WriteString(token.ReasoningContent)
					if token.ReasoningSignature != "" {
						block.signature = token.ReasoningSignature
					}
				}
				return types.SendStreamToken(ctx, tokenCh, token)
			case "content_block_stop":
				acc := blocks[index]
				delete(blocks, index)
				if acc != nil && acc.kind == "tool_use" && !acc.hasArguments {
					input := string(acc.initial)
					if input == "" {
						input = "{}"
					}
					return types.SendStreamToken(ctx, tokenCh, types.StreamToken{ToolCallDelta: &types.ToolCallDelta{
						Index: index, ID: acc.id, Name: acc.name, Arguments: input,
					}})
				}
			case "message_delta":
				var delta struct {
					StopReason string `json:"stop_reason"`
				}
				if len(event.Delta) != 0 {
					if err := json.Unmarshal(event.Delta, &delta); err != nil {
						return fmt.Errorf("%w: malformed message delta", protocol.ErrIncompleteResponse)
					}
				}
				if delta.StopReason != "" {
					if stopReason != "" && stopReason != delta.StopReason {
						return fmt.Errorf("%w: provider changed stop_reason", protocol.ErrIncompleteResponse)
					}
					stopReason = delta.StopReason
				}
				token := types.StreamToken{FinishReason: delta.StopReason}
				if event.Usage != nil && event.Usage.OutputTokens > 0 {
					token.Usage = &types.StreamUsage{CompletionTokens: event.Usage.OutputTokens}
				}
				if token.FinishReason != "" || token.Usage != nil {
					return types.SendStreamToken(ctx, tokenCh, token)
				}
			}
			return nil
		})
		if err == nil && len(blocks) != 0 {
			err = fmt.Errorf("%w: response ended with an open content block", protocol.ErrIncompleteResponse)
		}
		if err == nil && len(ordered) != 0 {
			if lastText != nil {
				lastText.textBytes += len(decoder.Finish())
			}
			var signed []types.SignedThinkingBlock
			var layout []types.ReplayBlock
			for _, block := range ordered {
				slot := types.ReplayBlock{Type: block.kind}
				switch block.kind {
				case "text":
					slot.TextBytes = block.textBytes
				case "tool_use":
					slot.ToolCallID = block.id
				case "redacted_thinking":
					slot.Data = block.data
				case "thinking":
					if block.signature == "" {
						continue
					}
					signed = append(signed, types.SignedThinkingBlock{Text: block.thinking.String(), Signature: block.signature})
				default:
					continue
				}
				layout = append(layout, slot)
			}
			if len(layout) > 0 {
				err = types.SendStreamToken(ctx, tokenCh, types.StreamToken{SignedThinking: signed, ReplayBlocks: layout})
			}
		}
		if err != nil {
			errCh <- err
		}
	}()

	return tokenCh, errCh
}

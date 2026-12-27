package responses

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"nekocode/internal/url"
	"nekocode/provider/types"
)

type compactResponse struct {
	types.ErrorEnvelope
	ID     string           `json:"id"`
	Output []wireOutputItem `json:"output"`
	Usage  *wireUsage       `json:"usage,omitempty"`
}

func (c *Client) compactEndpoint() string {
	trimmed := strings.TrimRight(c.BaseURL, "/")
	if strings.HasSuffix(trimmed, "/responses/compact") {
		return trimmed
	}
	if strings.HasSuffix(trimmed, "/responses") {
		return url.JoinURLPath(trimmed, "compact")
	}
	return c.endpoint("responses/compact")
}

// Compact calls OpenAI's server-side /v1/responses/compact endpoint and returns
// the opaque encrypted compaction item along with reported token usage.
func (c *Client) Compact(ctx context.Context, messages []types.Message) (string, types.StreamUsage, error) {
	instructions, input := c.toInput(messages)
	body := map[string]any{
		"model": c.Model,
		"input": input,
	}
	if instructions != "" {
		body["instructions"] = instructions
	}
	data, err := types.DoJSONRequest(ctx, c.compactEndpoint(), c.headers(), body)
	if err != nil {
		return "", types.StreamUsage{}, err
	}
	var resp compactResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return "", types.StreamUsage{}, err
	}
	if err := resp.ResponseError(data); err != nil {
		return "", types.StreamUsage{}, err
	}
	encrypted := ""
	for _, item := range resp.Output {
		if item.Type == "compaction" && item.EncryptedContent != "" {
			encrypted = item.EncryptedContent
		}
	}
	if encrypted == "" {
		return "", normalizeUsage(resp.Usage), fmt.Errorf("responses/compact returned no compaction item")
	}
	return encrypted, normalizeUsage(resp.Usage), nil
}

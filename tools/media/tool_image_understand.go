package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	modelbudget "nekocode/agent/budget"
	"nekocode/agent/contextmgr/token"
	"nekocode/internal/calllog"
	"nekocode/internal/cleanup"
	"nekocode/internal/config"
	utilhttp "nekocode/internal/httpx"
	logger "nekocode/internal/logging"
	utilurl "nekocode/internal/url"
	providertypes "nekocode/provider/types"
	"nekocode/tools/core"
	"nekocode/tools/toolutil"
	"nekocode/tools/workspace"
)

const (
	maxImageUnderstandBytes = 20 << 20
	defaultFastImagePrompt  = "Briefly describe only task-relevant visible facts, text and errors. Do not include reasoning. For multiple images, identify results by image number."
	defaultAccuratePrompt   = "Read visible text and task-relevant details precisely. Answer concisely without reasoning. Mark uncertainty. For multiple images, identify results by image number."
	approvedImageDigestArg  = "_nekocode_approved_image_sha256"
	unavailableImageDigest  = "unavailable"
	defaultImageMaxTokens   = 1024
)

type imageUnderstandMode string

const (
	imageUnderstandModeFast     imageUnderstandMode = "fast"
	imageUnderstandModeAccurate imageUnderstandMode = "accurate"
)

type imageQuotaKey struct {
	endpoint, model, apiKey string
}

type ImageUnderstandTool struct {
	toolutil.SequentialSafeTool
	client     *http.Client
	models     []config.ImageUnderstandConfig
	cooldownMu sync.Mutex
	cooldowns  map[imageQuotaKey]time.Time
}

func NewImageUnderstandTool(models []config.ImageUnderstandConfig) *ImageUnderstandTool {
	return &ImageUnderstandTool{
		client: newImageUnderstandHTTPClient(),
		models: slices.Clone(models),
	}
}

// MatchesModels lets the catalog retain the client and quota cooldowns
// across settings edits that leave the model list unchanged.
func (t *ImageUnderstandTool) MatchesModels(models []config.ImageUnderstandConfig) bool {
	return slices.Equal(t.models, models)
}

func (t *ImageUnderstandTool) Name() string { return "image_understand" }

func (t *ImageUnderstandTool) Description() string {
	return "Inspect 1–4 local images. Use fast for ordinary screenshots and accurate for fine details. Check all requested visual criteria together. Supply a real crop or report uncertainty if needed. Reuse findings for unchanged images. Configured models (default first): " + strings.Join(t.modelNames(), ", ") + ". Use the model enum and never read application configuration to discover models. Changing mode does not switch models or reset a quota limit."
}

func (t *ImageUnderstandTool) Parameters() []core.Parameter {
	return []core.Parameter{
		{Name: "path", Type: "string", Description: "Local PNG, JPEG, WebP, or GIF. For shell-generated previews/crops, use a path inside $NEKOCODE_SCRATCH or the workspace (other shell-private /tmp paths are inaccessible). Provide either path or paths."},
		{Name: "paths", Type: "array", Items: &core.Schema{Type: "string"}, Description: "1–4 related local images in order. Combined source size must not exceed 20 MiB. Provide either path or paths."},
		{Name: "prompt", Type: "string", Required: false, Description: "Focused question or analysis instruction. A concise mode-specific prompt is used when omitted."},
		{Name: "mode", Type: "string", Required: false, Enum: []string{string(imageUnderstandModeFast), string(imageUnderstandModeAccurate)}, Description: "fast (default) scales down large PNG/JPEG images. accurate preserves the original for OCR and fine details. Both work with the same model."},
		{Name: "model", Type: "string", Required: false, Enum: t.modelNames(), Description: "Optional configured name. Defaults to the first model in either mode."},
		{Name: "max_tokens", Type: "integer", Description: "Output limit, 1–4096 tokens. Defaults to 1024; increase only for full OCR or detailed extraction."},
	}
}

// PermissionPlan exposes the local file and remote destination in the
// confirmation shown before this data leaves the workspace.
func (t *ImageUnderstandTool) PermissionPlan(args map[string]any, workspaceRoot string) *core.PermissionRequest {
	args[approvedImageDigestArg] = unavailableImageDigest
	paths, pathErr := toolutil.ImageUnderstandingPaths(args)
	var digests []string
	totalBytes := 0
	for i, path := range paths {
		if !filepath.IsAbs(path) && workspaceRoot != "" {
			path = filepath.Join(workspaceRoot, path)
		}
		path = filepath.Clean(path)
		paths[i] = path
		if data, _, err := readImageFile(path); err == nil {
			totalBytes += len(data)
			digests = append(digests, imageDigest(data))
		}
	}
	if pathErr == nil && len(digests) == len(paths) && totalBytes <= maxImageUnderstandBytes {
		args[approvedImageDigestArg] = imageDigest([]byte(strings.Join(digests, ":")))
	}
	cfg, resolveErr := t.resolveUnderstandModel(args)
	destination := "invalid configured endpoint"
	if resolveErr == nil {
		protocol := imageUnderstandProtocol(cfg)
		if resolved, endpointErr := imageUnderstandEndpoint(cfg.BaseURL, protocol); endpointErr == nil {
			destination = resolved
		}
	}
	if parsed, err := url.Parse(destination); err == nil && parsed.Host != "" {
		destination = parsed.Host
	}
	return &core.PermissionRequest{
		Reason:       fmt.Sprintf("send local images %s to %s", strings.Join(paths, ", "), destination),
		Capabilities: []string{core.CapNetOutbound},
		Scope:        "once",
		Details:      map[string]any{"workspace": workspaceRoot},
	}
}

func (t *ImageUnderstandTool) Execute(ctx context.Context, args map[string]any) (output core.ToolOutput, returnErr error) {
	started := time.Now()
	paths, err := toolutil.ImageUnderstandingPaths(args)
	if err != nil {
		return core.ToolOutput{}, err
	}
	maxTokens, err := imageUnderstandOutputTokens(args)
	if err != nil {
		return core.ToolOutput{}, err
	}
	mode, err := parseImageUnderstandMode(args)
	if err != nil {
		return core.ToolOutput{}, err
	}
	cfg, err := t.resolveUnderstandModel(args)
	if err != nil {
		return core.ToolOutput{}, err
	}
	if approved, planned := args[approvedImageDigestArg].(string); planned && approved == unavailableImageDigest {
		return core.ToolOutput{}, fmt.Errorf("image was unavailable during approval; choose a regular local file and approve it again")
	}
	images := make([]understandingImage, 0, len(paths))
	var digests []string
	sourceBytes, sentBytes := 0, 0
	for _, path := range paths {
		imageData, mediaType, err := readImageForUnderstanding(ctx, path)
		if err != nil {
			return core.ToolOutput{}, err
		}
		sourceBytes += len(imageData)
		if sourceBytes > maxImageUnderstandBytes {
			return core.ToolOutput{}, fmt.Errorf("combined images exceed 20 MiB limit")
		}
		digests = append(digests, imageDigest(imageData))
		imageData, mediaType, err = prepareImageForUnderstanding(imageData, mediaType, mode)
		if err != nil {
			return core.ToolOutput{}, err
		}
		sentBytes += len(imageData)
		images = append(images, understandingImage{data: imageData, mediaType: mediaType})
	}
	if approved, planned := args[approvedImageDigestArg].(string); planned && approved != imageDigest([]byte(strings.Join(digests, ":"))) {
		return core.ToolOutput{}, fmt.Errorf("image changed or became unavailable after approval; review and approve it again")
	}
	prompt := toolutil.OptStringArg(args, "prompt", defaultImagePrompt(mode))
	return t.sendImages(ctx, cfg, mode, images, prompt, maxTokens, sourceBytes, sentBytes, started)
}

func (t *ImageUnderstandTool) sendImages(ctx context.Context, cfg config.ImageUnderstandConfig, mode imageUnderstandMode, images []understandingImage, prompt string, maxTokens, sourceBytes, sentBytes int, started time.Time) (output core.ToolOutput, returnErr error) {
	protocol := imageUnderstandProtocol(cfg)
	endpoint, err := imageUnderstandEndpoint(cfg.BaseURL, protocol)
	if err != nil {
		return core.ToolOutput{}, fmt.Errorf("invalid image understand base URL: %w", err)
	}
	quota := imageQuotaKey{endpoint: endpoint, model: cfg.Model, apiKey: cfg.APIKey}
	t.cooldownMu.Lock()
	until := t.cooldowns[quota]
	t.cooldownMu.Unlock()
	if time.Now().Before(until) {
		return core.ToolOutput{}, fmt.Errorf("image model %q rate limited until %s; use another available model or report the unverified detail", cfg.Name, until.UTC().Format(time.RFC3339))
	}
	prepared := time.Since(started)
	var firstText time.Duration
	onText := func() {
		if firstText == 0 {
			firstText = time.Since(started)
		}
	}
	defer func() {
		logger.Log("image_understand: model=%s mode=%s images=%d source_bytes=%d sent_bytes=%d prepare=%s first_text=%s total=%s", cfg.Model, mode, len(images), sourceBytes, sentBytes, prepared, firstText, time.Since(started))
	}()

	inputTokens := 0
	if modelbudget.Tokens(ctx).Limit > 0 {
		inputTokens = token.EstimateString(prompt) + len(images)*token.EstimateImageTokens(providertypes.MessageImage{})
	}
	if err := modelbudget.AdmitWithInput(modelbudget.WithRole(ctx, modelbudget.Work, ""), inputTokens); err != nil {
		return core.ToolOutput{}, err
	}
	usage := &imageCallUsage{}
	ctx = context.WithValue(ctx, imageCallUsageKey{}, usage)
	modelStart := time.Now()
	defer func() {
		sessionID := calllog.SessionFromContext(ctx)
		if manager, ok := workspace.FromContext(ctx); ok && sessionID == "" {
			sessionID = manager.SessionID()
		}
		record := calllog.NewRecord(ctx, "image_understand", sessionID, modelStart)
		record.ToolCallID = core.ToolCallIDFromContext(ctx)
		record.UsageReported = &usage.reported
		record.SetOutcome(usage.usage, &providertypes.RequestMeta{Model: cfg.Model, Protocol: protocol, BaseURL: cfg.BaseURL}, returnErr)
		modelbudget.ChargeTokens(ctx, record.TotalTokens, *record.UsageReported, func() int {
			return inputTokens + token.EstimateString(output.Text)
		})
		writeImageCallRecord(record)
	}()
	defer func() {
		var limited *imageRateLimit
		if errors.As(returnErr, &limited) {
			t.cooldownMu.Lock()
			if t.cooldowns == nil {
				t.cooldowns = make(map[imageQuotaKey]time.Time)
			}
			if limited.until.After(t.cooldowns[quota]) {
				t.cooldowns[quota] = limited.until
			}
			t.cooldownMu.Unlock()
		}
	}()
	callOnce := func(limit int) (string, error) {
		switch protocol {
		case "openai":
			return t.executeOpenAIUnderstanding(ctx, cfg, endpoint, prompt, images, limit, onText)
		case "openai-responses":
			return t.executeOpenAIResponsesUnderstanding(ctx, cfg, endpoint, prompt, images, limit, onText)
		case "anthropic":
			toolText, toolErr := t.executeAnthropicUnderstanding(ctx, cfg, endpoint, prompt, images, limit)
			if toolErr == nil {
				onText()
			}
			return toolText, toolErr
		default:
			return "", fmt.Errorf("unsupported image understand protocol: %s", protocol)
		}
	}
	toolText, toolErr := callOnce(maxTokens)
	if errors.Is(toolErr, errEmptyImageResponse) && ctx.Err() == nil {
		retryLimit := maxTokens
		reasoningExhausted := usage.usage.ReasoningTokens > 0 && usage.usage.CompletionTokens >= maxTokens
		if reasoningExhausted {
			retryLimit = min(max(maxTokens*2, 4096), 8192)
		}
		logger.Log("image_understand: empty response from model=%s (completion=%d reasoning=%d), retrying once with max_tokens=%d",
			cfg.Model, usage.usage.CompletionTokens, usage.usage.ReasoningTokens, retryLimit)
		toolText, toolErr = callOnce(retryLimit)
		if errors.Is(toolErr, errEmptyImageResponse) && (reasoningExhausted || usage.usage.ReasoningTokens > 0) {
			toolErr = errEmptyImageReasoningExhausted
		}
	}
	return core.ToolOutput{Text: toolText}, toolErr
}

func parseImageUnderstandMode(args map[string]any) (imageUnderstandMode, error) {
	mode := imageUnderstandMode(strings.ToLower(strings.TrimSpace(toolutil.OptStringArg(args, "mode", string(imageUnderstandModeFast)))))
	switch mode {
	case imageUnderstandModeFast, imageUnderstandModeAccurate:
		return mode, nil
	default:
		return "", fmt.Errorf("unsupported image understand mode %q; use fast or accurate", mode)
	}
}

func defaultImagePrompt(mode imageUnderstandMode) string {
	if mode == imageUnderstandModeAccurate {
		return defaultAccuratePrompt
	}
	return defaultFastImagePrompt
}

func imageUnderstandOutputTokens(args map[string]any) (int, error) {
	n, err := toolutil.OptIntArg(args, "max_tokens", defaultImageMaxTokens)
	if err != nil || n < 1 || n > 4096 {
		return 0, fmt.Errorf("max_tokens must be an integer between 1 and 4096")
	}
	return n, nil
}

type understandingImage struct {
	data      []byte
	mediaType string
}

// Both image modes default to the first configured model.
// An explicit choice must resolve exactly. Never retry an image with a different provider.
func (t *ImageUnderstandTool) resolveUnderstandModel(args map[string]any) (config.ImageUnderstandConfig, error) {
	if len(t.models) == 0 {
		return config.ImageUnderstandConfig{}, fmt.Errorf("no image understanding models are available; report the configuration blocker to the user")
	}
	if _, supplied := args["model"]; !supplied {
		return t.models[0], nil
	}
	value, err := toolutil.StringArg(args, "model")
	if err != nil {
		return config.ImageUnderstandConfig{}, err
	}
	name := strings.TrimSpace(value)
	if name == "" {
		return config.ImageUnderstandConfig{}, fmt.Errorf("model must be a nonempty configured name; omit it to use the default")
	}
	for _, model := range t.models {
		if model.Name == name {
			return model, nil
		}
	}
	return config.ImageUnderstandConfig{}, fmt.Errorf("image understand model %q is not configured; choose from %v or omit model", name, t.modelNames())
}

func readImageForUnderstanding(ctx context.Context, path string) ([]byte, string, error) {
	manager, ok := workspace.FromContext(ctx)
	if !ok {
		return nil, "", fmt.Errorf("invalid image path: workspace manager is unavailable")
	}
	safePath, _, allowed, err := manager.CheckReadLexical(path)
	if err != nil {
		return nil, "", fmt.Errorf("invalid image path: %w", err)
	}
	if !allowed {
		return nil, "", fmt.Errorf("invalid image path: path is outside configured workspaces")
	}
	return readImageFile(safePath)
}

func readImageFile(path string) ([]byte, string, error) {
	file, err := openImageFile(path)
	if err != nil {
		return nil, "", fmt.Errorf("open image: %w", err)
	}
	defer cleanup.Close(file)
	info, err := file.Stat()
	if err != nil {
		return nil, "", fmt.Errorf("stat image: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, "", fmt.Errorf("image path is not a regular file")
	}
	if info.Size() > maxImageUnderstandBytes {
		return nil, "", fmt.Errorf("image exceeds 20 MiB limit")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxImageUnderstandBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("read image: %w", err)
	}
	if len(data) == 0 {
		return nil, "", fmt.Errorf("image file is empty")
	}
	if len(data) > maxImageUnderstandBytes {
		return nil, "", fmt.Errorf("image exceeds 20 MiB limit")
	}
	mediaType := http.DetectContentType(data)
	if mediaType == "application/octet-stream" && len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		mediaType = "image/webp"
	}
	switch mediaType {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
		return data, mediaType, nil
	default:
		return nil, "", fmt.Errorf("unsupported image type %q; use PNG, JPEG, WebP, or GIF", mediaType)
	}
}

func imageDigest(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func (t *ImageUnderstandTool) postJSON(ctx context.Context, endpoint string, headers map[string]string, body any, result any) error {
	resp, err := t.post(ctx, endpoint, headers, body)
	if err != nil {
		return err
	}
	defer cleanup.Close(resp.Body)
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(result)
}

func (t *ImageUnderstandTool) post(ctx context.Context, endpoint string, headers map[string]string, body any) (*http.Response, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	client := t.client
	if client == nil {
		client = newImageUnderstandHTTPClient()
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer cleanup.Close(resp.Body)
		failure := imageHTTPError(resp.StatusCode, resp.Body)
		if resp.StatusCode == http.StatusTooManyRequests {
			until := time.Now().Add(time.Minute)
			raw := strings.TrimSpace(resp.Header.Get("Retry-After"))
			if seconds, err := strconv.ParseUint(raw, 10, 31); err == nil {
				until = time.Now().Add(time.Duration(seconds) * time.Second)
			} else if date, err := http.ParseTime(raw); err == nil {
				until = date
			}
			failure = &imageRateLimit{cause: failure, until: until}
		}
		return nil, failure
	}
	return resp, nil
}

type imageRateLimit struct {
	cause error
	until time.Time
}

func (e *imageRateLimit) Unwrap() error { return e.cause }
func (e *imageRateLimit) Error() string {
	return fmt.Sprintf("%v; retry this model after %s or choose another available model", e.cause, e.until.UTC().Format(time.RFC3339))
}

// Provider messages may echo credentials or request contents. Expose only known
// error categories, keeping HTTP status usable even for unknown response shapes.
func imageHTTPError(status int, body io.Reader) error {
	const limit = 16 << 10
	diagnostic := "image model request failed"
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	var response struct {
		Error struct {
			Code string `json:"code"`
			Type string `json:"type"`
		} `json:"error"`
	}
	if err == nil && len(data) <= limit && json.Unmarshal(data, &response) == nil {
		for _, category := range []string{response.Error.Code, response.Error.Type} {
			switch category {
			case "invalid_request_error", "authentication_error", "permission_error",
				"not_found_error", "rate_limit_error", "api_error", "overloaded_error",
				"invalid_api_key", "model_not_found", "insufficient_quota",
				"context_length_exceeded", "unsupported_parameter", "invalid_image_format":
				return utilhttp.NewHTTPError(status, diagnostic+": "+category)
			}
		}
	}
	return utilhttp.NewHTTPError(status, diagnostic)
}

func newImageUnderstandHTTPClient() *http.Client {
	client := toolutil.NewToolHTTPClient(120 * time.Second)
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return client
}

func encodedImage(data []byte) string { return base64.StdEncoding.EncodeToString(data) }

func imageUnderstandProtocol(cfg config.ImageUnderstandConfig) string {
	protocol := strings.ToLower(strings.TrimSpace(cfg.Protocol))
	if protocol == "" {
		protocol = strings.ToLower(strings.TrimSpace(cfg.Provider))
		if protocol != "anthropic" {
			protocol = "openai"
		}
	}
	return protocol
}

func imageUnderstandEndpoint(baseURL, protocol string) (string, error) {
	var err error
	baseURL, err = utilhttp.NormalizeSecureURL(baseURL)
	if err != nil {
		return "", err
	}
	if baseURL == "" {
		if protocol == "anthropic" {
			baseURL = "https://api.anthropic.com/v1"
		} else {
			baseURL = "https://api.openai.com/v1"
		}
	}
	switch protocol {
	case "anthropic":
		return utilurl.JoinURLPathWithVersion(baseURL, "v1", "messages"), nil
	case "openai-responses":
		return utilurl.JoinURLPathWithVersion(baseURL, "v1", "responses"), nil
	default:
		return utilurl.JoinURLPathWithVersion(baseURL, "v1", "chat/completions"), nil
	}
}

func (t *ImageUnderstandTool) modelNames() []string {
	names := make([]string, 0, len(t.models))
	seen := map[string]bool{}
	for _, m := range t.models {
		if m.Name != "" && !seen[m.Name] {
			names = append(names, m.Name)
			seen[m.Name] = true
		}
	}
	return names
}

type imageCallUsageKey struct{}
type imageCallUsage struct {
	usage    providertypes.StreamUsage
	reported bool
}

func observeImageUsage(ctx context.Context, usage *providertypes.StreamUsage) {
	if usage == nil {
		return
	}
	if record, ok := ctx.Value(imageCallUsageKey{}).(*imageCallUsage); ok {
		record.reported = true
		normalized := *usage
		normalized.Normalize()
		record.usage.Merge(&normalized)
	}
}

var writeImageCallRecord = calllog.Write

package types

import (
	"context"
	"fmt"
	nethttp "net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"nekocode/internal/attachment"
	utilfs "nekocode/internal/fs"
	utilhttp "nekocode/internal/httpx"
	logger "nekocode/internal/logging"
	textutil "nekocode/internal/text"
	"nekocode/protocol"
	"nekocode/provider/reasoning"
)

var SharedHTTPClientTimeout = &nethttp.Client{
	Transport: utilhttp.SharedTransport,
	Timeout:   120 * time.Second,
}

// SharedHTTPStreamClient is used for streaming requests. The timeout is intentionally
// long (10 min) — streaming responses can take minutes of token generation.
var SharedHTTPStreamClient = &nethttp.Client{
	Transport: utilhttp.SharedTransport,
	Timeout:   10 * time.Minute,
}

// RoleIdentity identifies the host-selected actor and its resolved configuration.
// It is local session metadata and is never serialized into native model messages.
type RoleIdentity = protocol.RoleIdentity

type MessageActor struct {
	RoleIdentity
	RunID string `json:"run_id,omitempty"`
}

// SignedThinkingBlock keeps provider-issued text paired with its own signature.
type SignedThinkingBlock struct {
	Text      string `json:"text"`
	Signature string `json:"signature"`
}

// SingleThinkingSignature projects structured blocks onto the legacy message field.
func SingleThinkingSignature(blocks []SignedThinkingBlock, text string) string {
	if len(blocks) == 1 && blocks[0].Text == text {
		return blocks[0].Signature
	}
	return ""
}

// ReplayBlock describes the original Anthropic block order. Text and tool
// arguments are taken from the current message so later edits remain effective.
type ReplayBlock struct {
	Type       string `json:"type"`
	TextBytes  int    `json:"text_bytes,omitempty"`
	ToolCallID string `json:"tool_call_id,omitempty"`
	Data       string `json:"data,omitempty"`
}

// SplitText returns the text for this replay slot and the remaining content.
// A stale length can consume the remainder, but cannot split a UTF-8 character.
func (b ReplayBlock) SplitText(content string) (string, string) {
	n := b.TextBytes
	if n < 0 || n > len(content) || (n < len(content) && !utf8.RuneStart(content[n])) {
		n = len(content)
	}
	return content[:n], content[n:]
}

type Message struct {
	// ReviewPlanID links a runtime completion to its original user turn. Local metadata only.
	ReviewPlanID string       `json:"review_plan_id,omitempty"`
	Actor        MessageActor `json:"actor,omitzero"`
	// TaskUpdateSequence is a local delivery receipt, omitted from provider wire types.
	TaskUpdateSequence uint64 `json:"task_update_sequence,omitempty"`
	// ReadID links a local read result to its executor's in-memory evidence.
	// Restores/compaction invalidate it; providers and session JSON omit it.
	ReadID             string                `json:"-"`
	Role               string                `json:"role"`
	Content            string                `json:"content,omitempty"`
	ReasoningContent   string                `json:"reasoning_content,omitempty"`
	ReasoningSignature string                `json:"reasoning_signature,omitempty"`
	ReplayBlocks       []ReplayBlock         `json:"replay_blocks,omitempty"`
	SignedThinking     []SignedThinkingBlock `json:"signed_thinking,omitempty"`
	Name               string                `json:"name,omitempty"`
	ToolCalls          []ToolCall            `json:"tool_calls,omitempty"`
	ToolCallID         string                `json:"tool_call_id,omitempty"`
	IsError            bool                  `json:"is_error,omitempty"`
	Source             string                `json:"source,omitempty"` // internal routing metadata; provider wire structs omit it

	// SkillName identifies a selected skill, not proof of complete admission.
	// Like Source, it is persisted locally and omitted from provider wire types.
	SkillName     string        `json:"skill_name,omitempty"`
	SkillDelivery SkillDelivery `json:"skill_delivery,omitzero"`
	// ToolEvidence is transcript-only local metadata, never provider instructions.
	ToolEvidence protocol.ToolEvidence     `json:"tool_evidence,omitzero"`
	NonExecution protocol.ToolNonExecution `json:"non_execution,omitzero"`

	// DeferredContent is the bounded tool preview awaiting context capacity.
	// It preserves error/status text independently of the raw output file.
	DeferredContent string `json:"deferred_content,omitempty"`
	// ToolOutput is local recovery metadata, omitted from provider wire types.
	ToolOutput protocol.ToolOutputArtifact `json:"tool_output,omitzero"`

	// Images carries native image input for user messages when the active
	// model supports vision. Only local file references are persisted; the
	// base64 encoding happens at provider wire-build time. Providers with
	// Vision disabled strip this field at the wire boundary, leaving the
	// placeholder text (and image_attachments envelope) as the only image
	// trace, so switching models never breaks a conversation.
	Images []MessageImage `json:"images,omitempty"`
	// ToolImagePaths are host-supplied attachments for image_understand. They
	// survive resume and fork without becoming native provider content parts.
	ToolImagePaths []string `json:"tool_image_paths,omitempty"`
}

// Clone detaches mutable message fields at history and session boundaries.
func (m Message) Clone() Message {
	m.ReplayBlocks = slices.Clone(m.ReplayBlocks)
	m.SignedThinking = slices.Clone(m.SignedThinking)
	m.ToolCalls = slices.Clone(m.ToolCalls)
	m.Images = slices.Clone(m.Images)
	m.ToolImagePaths = slices.Clone(m.ToolImagePaths)
	m.ToolEvidence = m.ToolEvidence.Clone()
	return m
}

func CloneMessages(messages []Message) []Message {
	out := slices.Clone(messages)
	for i := range out {
		out[i] = out[i].Clone()
	}
	return out
}

// MessageImage references one image attached to a user message. Width and
// Height describe the stored file so token estimation never needs file IO.
type MessageImage struct {
	Path   string `json:"path"`
	MIME   string `json:"mime,omitempty"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

// DetectImageMIME falls back to header sniffing when a MessageImage carries
// no recorded MIME type (e.g. sessions written before metadata was tracked).
func DetectImageMIME(data []byte) string {
	switch {
	case len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp"
	case len(data) >= 3 && string(data[:3]) == "GIF":
		return "image/gif"
	case len(data) >= 2 && data[0] == 0xFF && data[1] == 0xD8:
		return "image/jpeg"
	default:
		return "image/png"
	}
}

// LoadImage reads one attachment's bytes and resolves its media type,
// preferring the recorded MIME and falling back to header sniffing. ok is
// false when the file cannot be read; callers skip such images with a log
// trail instead of failing the whole request.
func LoadImage(image MessageImage) (data []byte, mediaType string, ok bool) {
	data, err := utilfs.ReadRegularFile(context.Background(), image.Path, attachment.MaxImageBytes)
	if err != nil {
		return nil, "", false
	}
	if mediaType = image.MIME; mediaType == "" {
		mediaType = DetectImageMIME(data)
	}
	return data, mediaType, true
}

const (
	// MessageSourceSkillWorkflow marks explicit workflow delivery, not a user turn.
	MessageSourceSkillWorkflow = "skill-workflow"
	// MessageSourceContextData marks request-only memory/archive projections.
	// It is internal provenance, never a provider wire field or a new user turn.
	MessageSourceContextData = "context-data"
	// MessageSourceRoleHistory marks attributed, working-history data that
	// must survive compaction but never counts as a new user turn.
	MessageSourceRoleHistory = "role-history"
	// MessageSourceVolatileTail is kept for replaying sessions written by the
	// old layered context builder. New runtime context is appended as user
	// messages instead of transient system messages.
	MessageSourceVolatileTail = "volatile-tail"
	// MessageSourceRuntimeContext marks controller-generated tagged user
	// messages. Frontends hide these messages while providers retain them in
	// the append-only conversation prefix.
	MessageSourceRuntimeContext = "runtime-context"
	// MessageSourceHint marks transient controller guidance appended as its own
	// user message. Hint changes must not cause unrelated runtime state to be
	// emitted again.
	MessageSourceHint = "hint"
	// MessageSourceRuntimeEvent marks an immutable controller event that is
	// hidden by interaction surfaces but remains part of conversation history.
	MessageSourceRuntimeEvent = "runtime-event"
	// MessageSourceUserHistory marks verbatim chronological user requests
	// preserved across compaction without re-summarization.
	MessageSourceUserHistory = "user-history"
	// MessageSourceCompaction marks an opaque server-side compaction item
	// (e.g. OpenAI Responses /responses/compact encrypted_content). Providers
	// that do not understand it skip it at the wire boundary.
	MessageSourceCompaction = "compaction"
)

// IsPublicUserInput identifies original user text eligible for a role handoff
// or dialogue export. Host notices and task-local records also use role "user".
func (m Message) IsPublicUserInput() bool {
	return m.Role == "user" && m.Source == "user" && m.TaskUpdateSequence == 0 && m.SkillName == "" &&
		m.ToolOutput.Path == "" && m.ToolEvidence.Schema == 0 && m.NonExecution.Schema == 0 && m.SkillDelivery.Schema == 0
}

// IsConversationAssistant excludes internal messages from user-facing history.
func (m Message) IsConversationAssistant() bool {
	return m.Role == "assistant" && (m.Source == "" || m.Source == "assistant")
}

// PublicAssistantText returns the canonical response text, including text sent
// before a tool call. Provider reasoning and tool parameters are separate fields.
func (m Message) PublicAssistantText() string {
	if m.IsConversationAssistant() {
		// Older transcripts can contain a placeholder alongside a tool call.
		if len(m.ToolCalls) > 0 {
			var decoder textutil.AssistantTextDecoder
			content := decoder.Decode(m.Content) + decoder.Finish()
			if strings.TrimSpace(content) == "." {
				return ""
			}
		}
		return m.Content
	}
	return ""
}

// ToolCallHeader identifies the calls that own results on a later history page.
func (m Message) ToolCallHeader() Message {
	return Message{Role: m.Role, Actor: m.Actor, ToolCalls: m.ToolCalls}
}

// IsToolResultForRun checks the recorded owner when both sides have one.
// Call IDs can repeat between runs. Older messages may lack run IDs.
func (m Message) IsToolResultForRun(runID string) bool {
	return m.Role == "tool" && (runID == "" || m.Actor.RunID == "" || m.Actor.RunID == runID)
}

// ContinuesToolBatch reports which transcript records can lie between a tool
// call and its results without starting a new exchange.
func (m Message) ContinuesToolBatch() bool {
	return m.Role == "tool" || (m.Role == "user" && m.Source == MessageSourceRuntimeEvent)
}

// IsConversationUser distinguishes real user turns from internal data/guidance.
// The decision uses local provenance, never text or copied envelope markers.
func (m Message) IsConversationUser() bool {
	if m.Role != "user" {
		return false
	}
	switch m.Source {
	case "system", MessageSourceVolatileTail, MessageSourceRuntimeContext, MessageSourceHint, MessageSourceRuntimeEvent, MessageSourceContextData, MessageSourceSkillWorkflow, MessageSourceRoleHistory, MessageSourceUserHistory, MessageSourceCompaction:
		return false
	default:
		return true
	}
}

type ToolCall struct {
	Index    int          `json:"index"`
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type Choice struct {
	Message      Message `json:"message"`
	FinishReason string  `json:"finish_reason"`
}

// Usage is shared by streaming and non-streaming responses so cache and
// reasoning details are decoded consistently on both request paths.
type Usage = StreamUsage

type Response struct {
	ID      string   `json:"id"`
	Choices []Choice `json:"choices"`
	Usage   Usage    `json:"usage"`
}

type StreamToken struct {
	ReplayBlocks       []ReplayBlock
	SignedThinking     []SignedThinkingBlock
	Content            string
	ReasoningContent   string
	ReasoningSignature string
	ToolCallDelta      *ToolCallDelta
	Usage              *StreamUsage
	FinishReason       string
	// Refused marks provider refusal content even when the final reason is stop.
	Refused bool
	// Request is emitted once, as the first token of a stream: wire-level
	// facts about the request for the per-call evidence log.
	Request *RequestMeta
}

// StreamCompletionError classifies provider terminal signals shared by ordinary
// model calls and compaction. A refusal may arrive before the finish reason.
func StreamCompletionError(finishReason string, refused bool) error {
	if refused {
		return fmt.Errorf("%w: provider returned a refusal", protocol.ErrIncompleteResponse)
	}
	switch finishReason {
	case "length", "max_tokens", "model_context_window_exceeded":
		return protocol.ErrOutputTokenLimit
	case "content_filter", "refusal":
		return fmt.Errorf("%w: provider stopped generation (%s)", protocol.ErrIncompleteResponse, finishReason)
	}
	return nil
}

// RequestMeta describes the provider request a stream belongs to without
// retaining prompt or credential-bearing request bytes.
type RequestMeta struct {
	Model           string
	Protocol        string
	BaseURL         string
	RequestedEffort string
	EffectiveEffort string
}

type ToolCallDelta struct {
	Index     int
	ID        string
	Name      string
	Arguments string
}

type StreamUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	ReasoningTokens  int `json:"reasoning_tokens,omitempty"`
	CacheHitTokens   int
	CacheMissTokens  int
	// UsageReported distinguishes an explicit provider report of zero usage
	// from a failed request that returned no usage event.
	UsageReported bool `json:"-"`
	// CacheUsageReported distinguishes a real zero-hit/full-miss report from
	// providers that only return aggregate prompt tokens.
	CacheUsageReported bool `json:"-"`
	// SystemFingerprint identifies the serving cluster that produced this
	// response (e.g. DeepSeek's fp_*_kvcache_*). Comparing it across calls
	// shows whether cache misses correlate with landing on a different pool.
	SystemFingerprint string `json:"system_fingerprint,omitempty"`
	// OpenAI standard: prompt_tokens_details.cached_tokens.
	PromptTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details,omitempty"`
	// OpenAI-compatible reasoning models report the thinking subset of output
	// tokens here. ReasoningTokens remains zero when the provider omits it.
	CompletionTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details,omitempty"`
	// DeepSeek also reports flat fields (kept for backward compatibility):
	// prompt_cache_hit_tokens / prompt_cache_miss_tokens.
	FlatCacheHit  *int `json:"prompt_cache_hit_tokens,omitempty"`
	FlatCacheMiss *int `json:"prompt_cache_miss_tokens,omitempty"`
}

// HasTokens reports whether a provider supplied any billable usage.
func (u StreamUsage) HasTokens() bool {
	return u.PromptTokens > 0 || u.CompletionTokens > 0
}

// Merge folds a partial provider report into u. Streaming protocols may split
// prompt/cache usage and completion usage across different events.
func (u *StreamUsage) Merge(next *StreamUsage) {
	if next == nil {
		return
	}
	u.UsageReported = true
	if next.PromptTokens > 0 {
		u.PromptTokens = next.PromptTokens
	}
	if next.CompletionTokens > 0 {
		u.CompletionTokens = next.CompletionTokens
	}
	if next.ReasoningTokens > 0 {
		u.ReasoningTokens = next.ReasoningTokens
	}
	if next.CacheUsageReported {
		u.CacheUsageReported = true
		u.CacheHitTokens = next.CacheHitTokens
		u.CacheMissTokens = next.CacheMissTokens
	}
	if next.SystemFingerprint != "" {
		u.SystemFingerprint = next.SystemFingerprint
	}
	u.TotalTokens = u.PromptTokens + u.CompletionTokens
}

// Normalize extracts cache fields from protocol-specific usage formats.
// Provider-reported values win over derived ones: the OpenAI-standard
// nested field wins for hit, DeepSeek's flat fields fill any gap, and a
// reported miss is trusted over the prompt-hit arithmetic.
func (u *StreamUsage) Normalize() {
	reportedHit := u.CacheUsageReported || u.CacheHitTokens > 0 || u.CacheMissTokens > 0
	if u.PromptTokensDetails != nil {
		u.CacheHitTokens = u.PromptTokensDetails.CachedTokens
		reportedHit = true
	} else if u.FlatCacheHit != nil {
		u.CacheHitTokens = *u.FlatCacheHit
		reportedHit = true
	}
	switch {
	case u.FlatCacheMiss != nil:
		u.CacheMissTokens = *u.FlatCacheMiss
	case reportedHit && u.PromptTokens > 0:
		u.CacheMissTokens = max(0, u.PromptTokens-u.CacheHitTokens)
	}
	u.CacheUsageReported = reportedHit || u.FlatCacheMiss != nil
	if u.CompletionTokensDetails != nil {
		u.ReasoningTokens = u.CompletionTokensDetails.ReasoningTokens
	}
	u.PromptTokens = max(0, u.PromptTokens)
	u.CompletionTokens = max(0, u.CompletionTokens)
	u.TotalTokens = u.PromptTokens + u.CompletionTokens
	u.ReasoningTokens = max(0, u.ReasoningTokens)
	if u.CompletionTokens > 0 {
		u.ReasoningTokens = min(u.ReasoningTokens, u.CompletionTokens)
	}
}

type ToolDef struct {
	Type     string      `json:"type"`
	Function FunctionDef `json:"function"`
}

type FunctionDef struct {
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Parameters  Parameters `json:"parameters"`
}

type Parameters struct {
	Type       string              `json:"type"`
	Properties map[string]Property `json:"properties"`
	Required   []string            `json:"required,omitempty"`
}

type Property struct {
	Type        string              `json:"type"`
	Description string              `json:"description,omitempty"`
	Enum        []string            `json:"enum,omitempty"`
	Items       *Property           `json:"items,omitempty"`
	Properties  map[string]Property `json:"properties,omitempty"`
	Required    []string            `json:"required,omitempty"`
}

// ModelBaseURL resolves the endpoint used by a configured chat model. Tools
// referencing that model must use the same endpoint as its client.
func ModelBaseURL(protocol, configured string) string {
	if configured != "" {
		return configured
	}
	switch protocol {
	case "anthropic":
		return "https://api.anthropic.com/v1"
	case "openai-responses":
		return "https://api.openai.com/v1"
	default:
		return "https://api.deepseek.com/v1"
	}
}

// BaseClient holds common fields and setters shared by all LLM client implementations.
// Embed this in concrete clients to avoid duplicating struct fields and trivial methods.
type BaseClient struct {
	APIKey           string
	BaseURL          string
	Model            string
	MaxTokens        int
	MaxOutputCeiling int
	Temperature      float64
	// Vision enables native image input on the wire. Compaction/flash
	// clients keep it false so image-bearing history is always safe to send.
	Vision bool

	reasoning      ReasoningSettings
	reasoningMu    sync.RWMutex // protects reasoning configuration mutated by subagent setup
	maxTokensMu    sync.RWMutex // protects MaxTokens (merge/summarize mutates concurrently)
	visionStripKey *atomic.Uint64
}

// RequestOptions override defaults for one call. Pointer fields distinguish
// unset values from explicit false; providers snapshot them before streaming.
type RequestOptions struct {
	MaxTokens       *int
	DisableThinking *bool
}

// ForRequest constructs a fresh client configuration, never copies mutexes.
// Endpoint, model, temperature and vision are initialization-only defaults.
func (c *BaseClient) ForRequest(options RequestOptions) BaseClient {
	maxTokens, settings := c.GetMaxTokens(), c.ReasoningSettings()
	if options.MaxTokens != nil {
		maxTokens = *options.MaxTokens
	}
	if options.DisableThinking != nil {
		settings.Disabled = *options.DisableThinking
	}
	c.maxTokensMu.Lock()
	if c.visionStripKey == nil {
		c.visionStripKey = new(atomic.Uint64)
	}
	stripKey := c.visionStripKey
	c.maxTokensMu.Unlock()
	return BaseClient{APIKey: c.APIKey, BaseURL: c.BaseURL, Model: c.Model, MaxTokens: maxTokens,
		MaxOutputCeiling: c.GetMaxOutputCeiling(), Temperature: c.Temperature, Vision: c.Vision,
		reasoning: settings, visionStripKey: stripKey}
}

// LogVisionStripped records an aggregated log line when images are stripped
// from a non-vision model request, deduplicating repeated calls with the same
// image/message counts on the same client.
func (c *BaseClient) LogVisionStripped(protocol string, images, messages int) {
	if images <= 0 || messages <= 0 {
		return
	}
	key := uint64(messages)<<32 | uint64(images)
	if c.visionStripKey != nil && c.visionStripKey.Swap(key) == key {
		return
	}
	logger.Log("%s vision: model %s is not vision-capable, %d image(s) across %d message(s) stripped from request", protocol, c.Model, images, messages)
}

// VisionEnabled reports whether images contribute to native request input.
func (b *BaseClient) VisionEnabled() bool { return b.Vision }

// SetVision toggles native image input for this client.
func (b *BaseClient) SetVision(vision bool) {
	b.Vision = vision
}

type ReasoningSettings = reasoning.Settings

// ReplayTurnStart returns the index of the latest conversation user message in
// messages, or 0 when no conversation user turn boundary exists.
// Under ReplayToolCalls, reasoning_content is only required within the active
// turn starting at ReplayTurnStart; earlier completed turns omit it.
func ReplayTurnStart(messages []Message) int {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].IsConversationUser() {
			return i
		}
	}
	return 0
}

// ReasoningForRequest returns the provider-issued reasoning and whether its
// wire field/block must be present for the active model contract. A required
// tool-call field may intentionally contain an empty string.
func ReasoningForRequest(message Message, settings ReasoningSettings) (string, bool) {
	return ReasoningForRequestInTurn(message, settings, true)
}

// ReasoningForRequestInTurn applies the reasoning replay contract for message,
// restricting ReplayToolCalls to assistant tool-call turns within the active
// user turn so completed earlier turns do not keep re-uploading or re-counting
// discarded reasoning_content.
func ReasoningForRequestInTurn(message Message, settings ReasoningSettings, inActiveTurn bool) (string, bool) {
	if message.Role != "assistant" {
		return "", false
	}
	switch settings.Replay {
	case reasoning.ReplayToolCalls:
		return message.ReasoningContent, inActiveTurn && len(message.ToolCalls) > 0
	case reasoning.ReplaySigned, reasoning.ReplaySignedText:
		if len(message.SignedThinking) == 1 {
			return message.SignedThinking[0].Text, true
		}
		if len(message.SignedThinking) > 1 {
			var text strings.Builder
			for _, block := range message.SignedThinking {
				text.WriteString(block.Text)
			}
			return text.String(), true
		}
		return message.ReasoningContent, message.ReasoningSignature != "" && len(message.ReplayBlocks) == 0
	default:
		return "", false
	}
}

// ProjectReasoning returns the model-visible conversation projection while
// leaving the durable session messages unchanged.
func ProjectReasoning(messages []Message, settings ReasoningSettings) []Message {
	turnStart := ReplayTurnStart(messages)
	var projected []Message
	for i, message := range messages {
		content, replay := ReasoningForRequestInTurn(message, settings, i >= turnStart)
		if !replay {
			content = ""
		}
		// Scalar replay still needs the signature provenance to select the
		// eligible text when the adapter serializes this projection.
		keepBlocks := (settings.Replay == reasoning.ReplaySigned || settings.Replay == reasoning.ReplaySignedText) && message.Role == "assistant"
		dropBlocks := !keepBlocks && (message.ReasoningSignature != "" || len(message.SignedThinking) != 0 || len(message.ReplayBlocks) != 0)
		if message.ReasoningContent == content && !dropBlocks {
			if projected != nil {
				projected = append(projected, message)
			}
			continue
		}
		if projected == nil {
			projected = append([]Message(nil), messages[:i]...)
		}
		message.ReasoningContent = content
		if dropBlocks {
			message.ReasoningSignature = ""
			message.SignedThinking = nil
			message.ReplayBlocks = nil
		}
		projected = append(projected, message)
	}
	if projected == nil {
		return messages
	}
	return projected
}

func (c *BaseClient) SetMaxTokens(n int) {
	c.maxTokensMu.Lock()
	c.MaxTokens = n
	c.maxTokensMu.Unlock()
}
func (c *BaseClient) GetMaxTokens() int {
	c.maxTokensMu.RLock()
	defer c.maxTokensMu.RUnlock()
	return c.MaxTokens
}
func (c *BaseClient) SetMaxOutputCeiling(n int) {
	c.maxTokensMu.Lock()
	c.MaxOutputCeiling = n
	c.maxTokensMu.Unlock()
}
func (c *BaseClient) GetMaxOutputCeiling() int {
	c.maxTokensMu.RLock()
	defer c.maxTokensMu.RUnlock()
	return c.MaxOutputCeiling
}
func (c *BaseClient) SetDisableThinking(d bool) {
	c.reasoningMu.Lock()
	c.reasoning.Disabled = d
	c.reasoningMu.Unlock()
}
func (c *BaseClient) GetDisableThinking() bool {
	return c.ReasoningSettings().Disabled
}
func (c *BaseClient) SetReasoningSettings(settings ReasoningSettings) {
	c.reasoningMu.Lock()
	c.reasoning = settings
	c.reasoningMu.Unlock()
}
func (c *BaseClient) ReasoningSettings() ReasoningSettings {
	c.reasoningMu.RLock()
	defer c.reasoningMu.RUnlock()
	settings := c.reasoning
	settings.Disabled = settings.Disabled || settings.Effort == "none"
	return settings
}

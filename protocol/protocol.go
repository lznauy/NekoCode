// Package protocol defines the transport- and UI-neutral contract shared by
// the bot foundation and runtime adapters.
package protocol

import (
	"context"
	"encoding/json"
	"fmt"
)

// RunHost is the bot-facing boundary for streaming output and requesting
// interaction during one run. Confirm and Ask are serialized so interaction
// surfaces only need to present one pending request at a time.
type RunHost interface {
	Text(delta string)
	Reason(delta string)
	Step(event StepEvent)
	Phase(phase string)
	Todos(items []TodoItem)
	Confirm(request ConfirmRequest) ConfirmReply
	Ask(request QuestionRequest) QuestionReply
}

// RunTextResetter is an optional RunHost extension. A runner calls it when
// text it already streamed for the current turn turned out to be
// provider-injected (for example the prefix of a retried stream) and must not
// be committed as part of the answer.
type RunTextResetter interface {
	ResetText()
}

type PhaseFunc func(string)

const (
	PhaseReady     = "Ready"
	PhaseWaiting   = "Waiting"
	PhaseThinking  = "Thinking"
	PhaseReasoning = "Reasoning"
	PhaseRunning   = "Running"
)

type StepAction string

// ToolDecision is trusted permission metadata carried separately from a
// tool's display preview so tool-controlled text cannot forge a verdict.
type ToolDecision string

const (
	ToolDecisionJevSafe           ToolDecision = "jev_safe"
	ToolDecisionJevDangerous      ToolDecision = "jev_dangerous"
	ToolDecisionJevFailed         ToolDecision = "jev_failed"
	ToolDecisionJevURLSafe        ToolDecision = "jev_url_safe"
	ToolDecisionJevURLUnavailable ToolDecision = "jev_url_unavailable"
	ToolDecisionJevURLRisky       ToolDecision = "jev_url_risky"
)

const (
	StepActionChat            StepAction = "chat"
	StepActionRunSummary      StepAction = "run_summary"
	StepActionSubAgentText    StepAction = "subagent_text"
	StepActionSubAgentReason  StepAction = "subagent_reasoning"
	StepActionSubAgentMessage StepAction = "subagent_message"
	StepActionSubAgentReset   StepAction = "subagent_reset"
	StepActionThink           StepAction = "think"
	StepActionToolStart       StepAction = "tool_start"
	StepActionToolBlocked     StepAction = "tool_blocked"
	StepActionToolPreview     StepAction = "tool_preview"
	StepActionExecuteTool     StepAction = "execute_tool"
	StepActionSubAgentStart   StepAction = "sub_agent_start"
	StepActionSubAgentEnd     StepAction = "sub_agent_end"
	StepActionSubAgentUpdate  StepAction = "sub_agent_update"
)

type TokenBudget struct {
	Limit     int64  `json:"limit"`
	Used      int64  `json:"used"`
	Estimated int64  `json:"estimated,omitempty"`
	Overage   int64  `json:"overage,omitempty"`
	Source    string `json:"source"`
}

type TodoSummary struct {
	Open       int  `json:"open,omitempty"`
	Blocked    int  `json:"blocked,omitempty"`
	Cancelled  int  `json:"cancelled,omitempty"`
	SyncFailed bool `json:"sync_failed,omitempty"`
}

// DeliverySummary records observations, not a claim of functional correctness
// or transport acknowledgement. Test counts exclude batches at or before the
// last observed file change. Zero counts mean no qualifying evidence.
type DeliverySummary struct {
	Finalized        bool `json:"finalized"`
	AnswerAvailable  bool `json:"answer_available"`
	Partial          bool `json:"partial,omitempty"`
	ChangedToolCalls int  `json:"changed_tool_calls,omitempty"`
	PassedTests      int  `json:"passed_tests,omitempty"`
	FailedTests      int  `json:"failed_tests,omitempty"`
	Reserved         bool `json:"reserved,omitempty"`
	Recovery         bool `json:"recovery,omitempty"`
}

type RunSummary struct {
	Delivery    DeliverySummary `json:"delivery,omitzero"`
	Todos       TodoSummary     `json:"todos,omitzero"`
	TokenBudget TokenBudget     `json:"token_budget,omitzero"`
	StepCount   int             `json:"step_count"`
	StopReason  string          `json:"stop_reason"`
}

type SubAgentOutput struct {
	ID         string `json:"subagent_id"`
	Kind       string `json:"kind"`
	Text       string `json:"text"`
	Reasoning  string `json:"reasoning,omitempty"`
	AttemptID  string `json:"attempt_id,omitempty"`
	AttemptSeq int    `json:"attempt_seq,omitempty"`
	MessageSeq int    `json:"message_seq,omitempty"`
}

type StepEvent struct {
	// Original position among start and blocked events in the current tool
	// batch. Only synchronous observers need this boundary.
	ToolBatchIndex     int          `json:"-"`
	GoalProgress       bool         `json:"goal_progress,omitempty"`
	Evidence           ToolEvidence // Executor-delivery snapshot; final admission belongs to transcript.
	NonExecution       ToolNonExecution
	Summary            *RunSummary
	Compaction         *CompactionEvent
	Action             StepAction
	CallID             string
	ToolName           string
	ToolArgs           string
	ToolInput          json.RawMessage
	Output             string
	Decision           ToolDecision
	IsError            bool
	SubAgentID         string
	SubAgentProfile    string
	SubAgentSkills     []string
	SubAgentColor      int
	SubAgentStatus     string
	SubAgentIsolation  string
	SubAgentPhase      string
	SubAgentPrompt     string
	SubAgentAttemptID  string
	SubAgentAttemptSeq int
	SubAgentMessageSeq int
	SubAgentReasoning  string
}

// CompactionEvent is a display-only projection of one summary operation.
// Terminal events include full content to recover any missed deltas.
type CompactionEvent struct {
	ID             string            `json:"id"`
	Status         CompactionStatus  `json:"status"`
	Trigger        CompactionTrigger `json:"trigger"`
	Delta          string            `json:"delta,omitempty"`
	Summary        string            `json:"summary,omitempty"`
	Error          string            `json:"error,omitempty"`
	Warning        string            `json:"warning,omitempty"`
	BeforeTokens   int               `json:"beforeTokens"`
	AfterTokens    int               `json:"afterTokens"`
	BeforeMessages int               `json:"beforeMessages"`
	AfterMessages  int               `json:"afterMessages"`
	ElapsedMs      int64             `json:"elapsedMs"`
}

type CompactionStatus string

const (
	CompactionStarted   CompactionStatus = "started"
	CompactionDelta     CompactionStatus = "delta"
	CompactionCompleted CompactionStatus = "completed"
	CompactionFailed    CompactionStatus = "failed"
)

func (s CompactionStatus) Valid() bool {
	return s == CompactionStarted || s == CompactionDelta || s == CompactionCompleted || s == CompactionFailed
}

type CompactionTrigger string

const (
	CompactionAuto   CompactionTrigger = "auto"
	CompactionManual CompactionTrigger = "manual"
)

func (t CompactionTrigger) Valid() bool {
	return t == CompactionAuto || t == CompactionManual
}

const StepActionCompaction StepAction = "compaction"

type CommandAction string

const (
	CommandIgnored  CommandAction = "ignored"
	CommandHandled  CommandAction = "handled"
	CommandContinue CommandAction = "continue"
)

type CommandResult struct {
	Action     CommandAction
	Output     string
	AgentInput string
}

// LocalCommandResult classifies the outcome of ExecuteLocalCommand: commands
// that neither read nor mutate conversation context run immediately, even
// while a task is in progress; everything else goes through the run path.
type LocalCommandResult int

const (
	// LocalCommandNotCommand: input is not a registered command.
	LocalCommandNotCommand LocalCommandResult = iota
	// LocalCommandExecuted: a during-task-safe command ran immediately.
	LocalCommandExecuted
	// LocalCommandRequiresIdle: input is a command but needs the run path,
	// and therefore an idle runtime.
	LocalCommandRequiresIdle
)

// CommandMenu is a transport-neutral, dynamically generated command picker.
// Each item contains the complete input to place in the command line.
type CommandMenu struct {
	// BrowseRoot identifies a read-only browser. Items navigate to another page
	// when Value is set, or display information when Value is empty.
	BrowseRoot string `json:"browse_root,omitempty"`
	// Pending reports that background work may change these choices shortly.
	Pending bool              `json:"pending,omitempty"`
	Title   string            `json:"title"`
	Empty   string            `json:"empty,omitempty"`
	Items   []CommandMenuItem `json:"items"`
}

type CommandMenuItem struct {
	// Actions are submit buttons displayed on one row. Value and Submit
	// retain the first action for clients that only support a single choice.
	Actions     []CommandMenuAction `json:"actions,omitempty"`
	Tag         string              `json:"tag,omitempty"`
	Key         string              `json:"key,omitempty"`
	Value       string              `json:"value"`
	Label       string              `json:"label"`
	Description string              `json:"description,omitempty"`
	Submit      bool                `json:"submit,omitempty"`
	// Current marks the item as already active, so UIs can highlight it and
	// refuse to re-select it.
	Current bool `json:"current,omitempty"`
	// RefreshMenu asks interactive clients to reopen this menu after the
	// selected local action completes (for example, after enabling a server).
	RefreshMenu string `json:"refresh_menu,omitempty"`
}

type CommandMenuAction struct {
	Label       string `json:"label"`
	Value       string `json:"value"`
	Current     bool   `json:"current,omitempty"`
	RefreshMenu string `json:"refresh_menu,omitempty"`
}

func (a CommandMenuAction) Item() CommandMenuItem {
	return CommandMenuItem{Label: a.Label, Value: a.Value, Submit: true, Current: a.Current, RefreshMenu: a.RefreshMenu}
}

// TodoUpdate selects a saved plan, replaces its list, or patches named steps.
type TodoUpdate struct {
	Sequential     *bool // Set by todo_create; fixed for the lifetime of a plan.
	Patch          bool
	PlanID         string
	Items          []TodoItem
	SelectOnly     bool
	OptionalResult bool // Ordinary chats allow completing steps without a result note.
}
type TodoPlan struct {
	Sequential bool       `json:"sequential,omitempty"`
	ID         string     `json:"plan_id"`
	Items      []TodoItem `json:"todos"`
}
type TodoUpdateFunc func(TodoUpdate) (TodoPlan, error)

type TodoFunc func([]TodoItem)

func CountCompleted(items []TodoItem) int {
	n := 0
	for _, item := range items {
		if item.Status == "completed" {
			n++
		}
	}
	return n
}

type ConfirmKind string

const ConfirmKindPermission ConfirmKind = "permission"

type ApprovalScope string

const (
	ApprovalScopeOnce    ApprovalScope = "once"
	ApprovalScopeProject ApprovalScope = "project"
)

// ApprovalContext contains the security facts behind a confirmation. Keeping
// these facts separate from tool Args gives policy enforcement and every UI a
// single typed contract; Args remains the original tool invocation only.
type ApprovalContext struct {
	Options           []ApprovalOption       `json:"options,omitempty"`
	Source            string                 `json:"source,omitempty"`
	Rule              string                 `json:"rule,omitempty"`
	RememberRules     []ApprovalRememberRule `json:"remember_rules,omitempty"`
	ApprovedRules     []ApprovalRememberRule `json:"approved_rules,omitempty"`
	RememberWorkspace string                 `json:"remember_workspace,omitempty"`
	Risk              string                 `json:"risk,omitempty"`
	Reason            string                 `json:"reason,omitempty"`
	Structures        []string               `json:"structures,omitempty"`
	Capabilities      []string               `json:"capabilities,omitempty"`
	Scope             ApprovalScope          `json:"scope,omitempty"`
	Workspace         string                 `json:"workspace,omitempty"`
	WorkspaceTarget   string                 `json:"workspace_target,omitempty"` // "file" or "directory" for workspace grants
	Sandbox           string                 `json:"sandbox,omitempty"`
	OutboundDomains   []string               `json:"outbound_domains"`
	DeniedDomains     []string               `json:"denied_domains,omitempty"`
	WritePaths        []string               `json:"write_paths,omitempty"`
	Combined          bool                   `json:"combined,omitempty"`
}

// ApprovalRememberRule previews the same rule that the executor will persist.
// Lifetime mirrors permission.Rule: empty/persistent grants are written to the
// trusted user authority storage; session grants (exact statements of dynamic shell
// units) are kept in memory for the current session only.
type ApprovalRememberRule struct {
	Tool      string `json:"tool"`
	Specifier string `json:"specifier,omitempty"`
	Literal   string `json:"literal,omitempty"`
	Lifetime  string `json:"lifetime,omitempty"`
}

// Session reports whether approving this rule only lasts for the session.
func (r ApprovalRememberRule) Session() bool { return r.Lifetime == "session" }

// ApprovalOption is a backend-derived decision, shared by every interaction surface.
// Scope describes the authority granted by the option.
type ApprovalOption struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Allowed  bool   `json:"allowed"`
	Remember bool   `json:"remember"`
	Scope    string `json:"scope"`
}

// DecisionOptions exposes the choices issued with this approval. A malformed
// request can always be rejected.
func (c *ApprovalContext) DecisionOptions() []ApprovalOption {
	if c == nil || len(c.Options) == 0 {
		return []ApprovalOption{{ID: "reject", Label: "审批请求缺少选项，拒绝", Scope: "once"}}
	}
	return c.Options
}

// WithDecisionOptions snapshots the permissions offered by the backend.
func (c *ApprovalContext) WithDecisionOptions(toolName string) *ApprovalContext {
	c = c.Clone()
	if c == nil {
		c = &ApprovalContext{Scope: ApprovalScopeOnce}
	}
	once := ApprovalOption{ID: "once", Label: "仅本次允许", Allowed: true, Scope: "once"}
	if toolName == "workspace" {
		once.Label = "本次会话允许"
		once.Scope = "session"
	}
	options := []ApprovalOption{once}
	if c.CanRemember() {
		persistent, session := len(c.Capabilities) > 0 || toolName == "workspace", false
		var reusable []ApprovalRememberRule
		for _, rule := range c.RememberRules {
			if rule.Session() {
				session = true
			} else {
				persistent = true
				reusable = append(reusable, rule)
			}
		}
		scope, label := "project", "始终允许"
		if len(reusable) > 0 {
			summary := fmt.Sprintf("%d 条规则", len(reusable))
			if len(reusable) == 1 {
				summary = reusable[0].Tool + "(" + reusable[0].Specifier + ")"
			}
			label += "（记住 " + summary + "）"
		}
		if session && persistent {
			scope, label = "mixed", label+"，并在本会话允许精确脚本"
		} else if session {
			scope, label = "session", "本次会话允许"
		}
		options = append(options, ApprovalOption{ID: "remember", Label: label, Allowed: true, Remember: true, Scope: scope})
	}
	c.Options = append(options, ApprovalOption{ID: "reject", Label: "拒绝", Scope: "once"})
	return c
}

func (c *ApprovalContext) CanRemember() bool {
	return c != nil && c.Scope == ApprovalScopeProject
}

func (c *ApprovalContext) Clone() *ApprovalContext {
	if c == nil {
		return nil
	}
	clone := *c
	clone.Options = append([]ApprovalOption(nil), c.Options...)
	clone.RememberRules = append([]ApprovalRememberRule(nil), c.RememberRules...)
	clone.ApprovedRules = append([]ApprovalRememberRule(nil), c.ApprovedRules...)
	clone.Structures = append([]string(nil), c.Structures...)
	clone.Capabilities = append([]string(nil), c.Capabilities...)
	clone.WritePaths = append([]string(nil), c.WritePaths...)
	if c.OutboundDomains != nil {
		clone.OutboundDomains = append([]string{}, c.OutboundDomains...)
	}
	if c.DeniedDomains != nil {
		clone.DeniedDomains = append([]string{}, c.DeniedDomains...)
	}
	return &clone
}

type ConfirmRequest struct {
	// Done closes when the originating tool call can no longer use an approval.
	Done     <-chan struct{} `json:"-"`
	ToolName string
	Args     map[string]any
	Kind     ConfirmKind
	Approval *ApprovalContext
	// CallID identifies the tool call this request belongs to, when known.
	// It lets interaction surfaces attach the approval to the right tool.
	CallID     string
	SubAgentID string
}

type ConfirmReply struct {
	// Cancelled marks an interrupted/unavailable approval, not an explicit user
	// rejection. It is internal lifecycle metadata, never a client decision.
	Cancelled bool `json:"-"`
	Allowed   bool
	Remember  bool
}

func AllowOnce() ConfirmReply       { return ConfirmReply{Allowed: true} }
func AllowRemembered() ConfirmReply { return ConfirmReply{Allowed: true, Remember: true} }
func Deny() ConfirmReply            { return ConfirmReply{} }

func NewApprovalRequest(toolName string, args map[string]any, kind ConfirmKind, approval *ApprovalContext) ConfirmRequest {
	return ConfirmRequest{ToolName: toolName, Args: args, Kind: kind, Approval: approval.WithDecisionOptions(toolName)}
}

type ConfirmFunc func(ConfirmRequest) ConfirmReply

type QuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type QuestionItem struct {
	Header   string           `json:"header,omitempty"`
	Question string           `json:"question"`
	Options  []QuestionOption `json:"options"`
	Multiple bool             `json:"multiple,omitempty"`
	Custom   bool             `json:"custom,omitempty"`
}

type QuestionReply struct {
	Answers  [][]string `json:"answers,omitempty"`
	Rejected bool       `json:"rejected,omitempty"`
}

type QuestionRequest struct {
	// Done closes when the originating tool call can no longer use an answer.
	Done       <-chan struct{} `json:"-"`
	SubAgentID string
	Questions  []QuestionItem
}

func NewQuestionRequest(questions []QuestionItem) QuestionRequest {
	return QuestionRequest{
		Questions: questions,
	}
}

type QuestionFunc func(QuestionRequest) QuestionReply

// ContextSegment describes one visible part of the active context window.
type ContextSegment struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Tokens int    `json:"tokens"`
	Tone   string `json:"tone"`
}

// ContextSnapshot is the structured composition of the active context window.
// It is a wire type: the headless protocol exposes it through
// context.snapshot and the context_updated event.
type ContextSnapshot struct {
	Budget              int              `json:"budget"`
	Used                int              `json:"used"`
	Free                int              `json:"free"`
	PercentUsed         float64          `json:"percentUsed"`
	SystemPrompt        int              `json:"systemPrompt"`
	ToolDefTokens       int              `json:"toolDefTokens"`
	TodoText            int              `json:"todoText"`
	SkillList           int              `json:"skillList"`
	MessageTokens       int              `json:"messageTokens"`
	ToolDefCount        int              `json:"toolDefCount"`
	MessageCount        int              `json:"messageCount"`
	UserMessages        int              `json:"userMessages"`
	AssistantMsgs       int              `json:"assistantMsgs"`
	ToolResults         int              `json:"toolResults"`
	Archived            int              `json:"archived"`
	CompactCount        int              `json:"compactCount"`
	CompactionThreshold int              `json:"compactionThreshold"`
	TrimCount           int              `json:"trimCount"`
	CacheHitTokens      int              `json:"cacheHitTokens"`
	CacheMissTokens     int              `json:"cacheMissTokens"`
	CacheHitRatio       float64          `json:"cacheHitRatio"`
	SubCount            int              `json:"subCount"`
	SubTokens           int              `json:"subTokens"`
	SubCacheHit         int              `json:"subCacheHit"`
	SubCacheMiss        int              `json:"subCacheMiss"`
	Segments            []ContextSegment `json:"segments"`
}

// Metrics is the bot's operational measurement snapshot.
type Metrics struct {
	PromptTokens      int    `json:"promptTokens"`
	CompletionTokens  int    `json:"completionTokens"`
	TurnPrompt        int    `json:"turnPrompt"`
	TurnCompletion    int    `json:"turnCompletion"`
	TurnTotal         int    `json:"turnTotal"`
	TurnInput         int    `json:"turnInput"`
	TurnCached        int    `json:"turnCached"`
	TurnNew           int    `json:"turnNew"`
	TurnOutput        int    `json:"turnOutput"`
	TurnReasoning     int    `json:"turnReasoning,omitempty"`
	TurnCacheReported bool   `json:"turnCacheReported"`
	ContextTokens     int    `json:"contextTokens"`
	ContextBudget     int    `json:"contextBudget"`
	CompactCount      int    `json:"compactCount"`
	Duration          string `json:"duration"`
}

// HasTurnUsage reports whether the snapshot contains an actual LLM request.
// Command-only runs intentionally carry no turn usage.
func (m Metrics) HasTurnUsage() bool { return m.TurnInput > 0 || m.TurnOutput > 0 }

// WorkspaceChanges is a privacy-safe summary of the current Git worktree.
type WorkspaceChanges struct {
	Added     int  `json:"added"`
	Deleted   int  `json:"deleted"`
	Untracked int  `json:"untracked"`
	Available bool `json:"available"`
}

// CheckpointInfo is a transport-neutral summary of a rewind point.
type CheckpointInfo struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

// FileDeliverer is implemented by connectors that can push a local file to
// their paired chats (e.g. telegram sendDocument, feishu file messages).
// It is the delivery sink behind the deliver_file tool.
type FileDeliverer interface {
	// DeliverFile sends a local file to the connector's paired chats.
	DeliverFile(ctx context.Context, path string) error
}

// SubagentOutputPageBytes is the maximum source span of one tool output page.
const SubagentOutputPageBytes = 64 << 10

// MaxRecordReferences bounds both retained receipts and their source versions.
const MaxRecordReferences = 4

// ToolOutputArtifact references framework-preserved tool output. Incomplete
// means the producer stopped before its full result was captured.
type ToolOutputArtifact struct {
	HasReadSources bool   `json:"has_read_sources,omitempty"`
	RecordLabel    string `json:"record_label,omitempty"`
	// SavedRecord identifies an explicitly saved record accompanying a compose receipt.
	SavedRecord bool   `json:"saved_record,omitempty"`
	FullDiff    bool   `json:"full_diff,omitempty"`
	Path        string `json:"path,omitempty"`
	Incomplete  bool   `json:"incomplete,omitempty"`
}

// SubagentTextPreview bounds task-list metadata without splitting UTF-8.
// Full task inputs and results remain in the durable child transcript.
func SubagentTextPreview(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(text) <= limit {
		return text
	}
	for limit > 0 && text[limit]&0xc0 == 0x80 {
		limit--
	}
	return text[:limit]
}

// Package permission provides a unified, declarative permission rule engine
// for all tools — inspired by Claude Code's `allow`/`ask`/`deny` model.
//
// Rules follow the shape  Tool(specifier)  where the specifier is matched by
// a tool-specific SpecifierMatcher (shell parses command globs, edit matches
// gitignore path patterns, web_fetch matches domains, ...). The engine itself
// is tool-agnostic: it only knows Effect (deny/ask/allow) and the evaluation
// order deny → ask → allow, first match wins.
//
// Sandbox (OS isolation) is a separate, shell-only layer; this permission
// layer is the universal "can the tool run at all / should we prompt" gate
// that applies to every tool call before execution.

package permission

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"nekocode/protocol"
	"nekocode/tools/core"
	"nekocode/tools/netpolicy"
)

// Effect is the outcome of a permission rule.
type Effect int

const (
	EffectDeny  Effect = iota // block the call outright
	EffectAsk                 // prompt the user; remember on approval
	EffectAllow               // run without prompting
)

func (e Effect) String() string {
	switch e {
	case EffectDeny:
		return "deny"
	case EffectAsk:
		return "ask"
	case EffectAllow:
		return "allow"
	}
	return "unknown"
}

// RuleLifetime decides how long a remembered grant survives. Rules that can
// be generalized to a reusable prefix are persistent; grants for one-off
// commands (dynamic shell structures, exact statements) live only for the
// current session and never reach the permissions file.
type RuleLifetime string

const (
	// LifetimePersistent rules are written to the trusted permission store.
	LifetimePersistent RuleLifetime = "persistent"
	// LifetimeSession rules are held in memory by the executor and dropped
	// when the session ends.
	LifetimeSession RuleLifetime = "session"
)

// Persistent reports whether the rule may be written to the permissions file.
// The zero value is persistent so declared and builtin rules keep their
// existing semantics.
func (r Rule) Persistent() bool {
	return r.Lifetime != LifetimeSession
}

// Rule is a single permission rule: "tool(specifier)" with an effect.
// An empty specifier matches every call of the tool (bare "Tool" form).
type Rule struct {
	MCPBinding string       `json:"mcp_binding,omitempty"` // host fingerprint for remembered method approvals
	Tool       string       `json:"tool"`
	Specifier  string       `json:"specifier,omitempty"` // raw specifier text (e.g. "npm run *", "/src/**", "domain:github.com")
	Literal    string       `json:"literal,omitempty"`   // exact call text; never persisted (session-scoped only)
	Effect     Effect       `json:"effect"`
	Source     string       `json:"source,omitempty"`    // "builtin" | "user" | "project" | "remembered" | "session"
	Lifetime   RuleLifetime `json:"lifetime,omitempty"`  // empty → persistent
	Workspace  string       `json:"workspace,omitempty"` // required project root for remembered rules
	CreatedAt  time.Time    `json:"createdAt,omitempty"` // set when persisted
}

// SpecifierMatcher decodes a rule's specifier and decides whether a concrete
// tool call matches it. Each tool registers one matcher; the engine looks it
// up by tool name. The call descriptor is tool-specific (command string for
// shell, path for edit, domain for web_fetch, ...).
type SpecifierMatcher interface {
	// Match reports whether the call (described by callInfo) matches the rule
	// specifier. callInfo keys are tool-defined (e.g. {"command":"rm -rf /"}).
	Match(specifier string, callInfo map[string]any) (bool, error)
}

// LiteralMatcher is implemented by matchers that can compare an exact,
// non-pattern call identity. Remembered dynamic shell approvals use this path
// so they can never be broadened into command-prefix wildcards.
type LiteralMatcher interface {
	MatchLiteral(literal string, callInfo map[string]any) bool
}

// EffectAwareMatcher is an optional SpecifierMatcher extension for matchers
// whose matching semantics depend on the rule's effect. The engine probes
// for it in ruleApplies; matchers that don't implement it get plain Match
// for every effect. (Bash implements it: allow rules must cover every
// subcommand of a compound command, deny/ask rules fire on any matching
// subcommand.)
type EffectAwareMatcher interface {
	SpecifierMatcher
	MatchForEffect(specifier string, callInfo map[string]any, effect Effect) (bool, error)
}

// JudgeVerdict is an authorization result, independent of display text.
type JudgeVerdict uint8

const (
	JudgeNotRun JudgeVerdict = iota
	JudgeSafe
	JudgeDangerous
	JudgeFailed
)

// CallAssessment is tool-specific risk metadata produced by a matcher before
// the engine finalizes its decision. It lets the engine remain the sole
// allow/ask/deny authority while still supporting structured command analysis.
type CallAssessment struct {
	Verdict JudgeVerdict
	Reason  string
	Signals []string
}

func (a CallAssessment) RequiresApproval() bool { return len(a.Signals) > 0 }

// CallAssessor is implemented by matchers that can identify risks not safely
// expressible as a flat rule specifier, such as indirect shell execution.
type CallAssessor interface {
	Assess(callInfo map[string]any) CallAssessment
}

// Engine evaluates permission rules for tool calls.
type Engine struct {
	matchers           map[string]SpecifierMatcher
	rules              []Rule // ordered; evaluation is deny→ask→allow within the matched tool
	sandboxRules       []SandboxRule
	denyReadAllowSpecs []string
	// autoJudge can allow shell commands after deny and explicit user ask
	// checks. A failed or dangerous verdict retains normal rule evaluation.
	autoJudge        func(ctx context.Context, command string) (allow bool, decided bool)
	autoJudgeEnabled func() bool
}

// SetAutoJudge registers the optional safety judge for shell calls.
// decided=false retains normal rule evaluation.
// ctx is the calling tool's context, so a slow remote judge honors
// cancellation instead of outliving the call it is deciding for.
func (e *Engine) SetAutoJudge(fn func(ctx context.Context, command string) (allow bool, decided bool)) {
	e.autoJudge = fn
}

// SetAutoJudgeEnabled distinguishes an inactive judge from a failed judgment.
// Without a predicate, a registered judge is considered active.
func (e *Engine) SetAutoJudgeEnabled(fn func() bool) { e.autoJudgeEnabled = fn }

// NewEngine creates an engine with the given matchers (tool name → matcher).
func NewEngine(matchers map[string]SpecifierMatcher) *Engine {
	return &Engine{matchers: matchers}
}

// SetRules replaces the engine's rule set. Rules are kept in source order;
// Evaluate applies the deny→ask→allow precedence across them.
func (e *Engine) SetRules(rules []Rule) {
	e.rules = rules
}

// Rules returns a copy of the engine's current rule set. Callers that layer
// extra grants on top of a rebuilt engine (for example session-scoped
// approvals) use it so SetRules never silently drops existing rules.
func (e *Engine) Rules() []Rule {
	out := make([]Rule, len(e.rules))
	copy(out, e.rules)
	return out
}

// SetSandboxRules replaces the sandbox profile rule set. Sandbox rules never
// decide allow/ask/deny; callers use them only to attach an explicit sandbox
// request to a matching shell command before normal permission evaluation.
func (e *Engine) SetSandboxRules(rules []SandboxRule) {
	e.sandboxRules = rules
}

// SetDenyReadAllowSpecs registers allow_read path exceptions for rules derived
// from global sandbox deny_read entries (sourceSandboxDenyRead). Explicit user
// permissions.deny rules are never bypassed by these exceptions.
func (e *Engine) SetDenyReadAllowSpecs(specs []string) {
	e.denyReadAllowSpecs = slices.Clone(specs)
}

// SandboxFor returns the most specific sandbox profile matching a tool call,
// intersected with the domain ceilings and unioned with the deny restrictions
// (denied_domains, deny_read) of every matching subcommand. AllowRead and
// AllowGitConfig are preserved across all whole-call matching rules so a more
// specific builtin rule (e.g. shell(git pull *)) never silently drops a user's
// broader shell allow_read or allow_git_config setting.
func (e *Engine) SandboxFor(toolName string, callInfo map[string]any) (SandboxProfile, bool) {
	var best SandboxRule
	bestScore := -1
	var domains []string
	var deniedDomains []string
	var denyRead []string
	var allowRead []string
	var allowGitConfig bool
	var upstreamProxy string
	upstreamProxyScore := -1
	for _, sr := range e.sandboxRules {
		matches := e.ruleApplies(sr.Rule, toolName, callInfo)
		hasRestriction := sr.Profile.OutboundDomains != nil || len(sr.Profile.DeniedDomains) > 0 || len(sr.Profile.DenyRead) > 0
		if hasRestriction {
			// A restriction must survive unrelated commands in a chain. Reuse
			// deny's any-subcommand semantics only for restrictions; other
			// profile fields retain their original matching semantics.
			restrictionRule := sr.Rule
			restrictionRule.Effect = EffectDeny
			// Keep whole-call matches too, including exact compound rules.
			if matches || e.ruleApplies(restrictionRule, toolName, callInfo) {
				if sr.Profile.OutboundDomains != nil {
					domains = netpolicy.Intersect(domains, sr.Profile.OutboundDomains)
				}
				if len(sr.Profile.DeniedDomains) > 0 {
					deniedDomains = netpolicy.Union(deniedDomains, sr.Profile.DeniedDomains)
				}
				for _, p := range sr.Profile.DenyRead {
					if !slices.Contains(denyRead, p) {
						denyRead = append(denyRead, p)
					}
				}
			}
		}
		if !matches {
			continue
		}
		for _, p := range sr.Profile.AllowRead {
			if !slices.Contains(allowRead, p) {
				allowRead = append(allowRead, p)
			}
		}
		if sr.Profile.AllowGitConfig {
			allowGitConfig = true
		}
		score := sandboxRuleSpecificity(sr.Rule)
		if sr.Profile.UpstreamProxy != "" && score > upstreamProxyScore {
			upstreamProxy = sr.Profile.UpstreamProxy
			upstreamProxyScore = score
		}
		if score > bestScore {
			best = sr
			bestScore = score
		}
	}
	if bestScore >= 0 {
		best.Profile.OutboundDomains = domains
		best.Profile.DeniedDomains = deniedDomains
		best.Profile.DenyRead = denyRead
		best.Profile.AllowRead = allowRead
		best.Profile.AllowGitConfig = allowGitConfig
		best.Profile.UpstreamProxy = upstreamProxy
		return best.Profile, true
	}
	if domains != nil || len(deniedDomains) > 0 || len(denyRead) > 0 {
		return SandboxProfile{
			OutboundDomains: domains,
			DeniedDomains:   deniedDomains,
			DenyRead:        denyRead,
		}, true
	}
	return SandboxProfile{}, false
}

// sandboxRuleSpecificity ranks competing sandbox rules so the most specific
// one wins: specifier length dominates (longer ≈ more specific), tool-name
// length breaks ties. The ×2 weight is an unmeasured heuristic.
func sandboxRuleSpecificity(r Rule) int {
	return len(strings.TrimSpace(r.Specifier))*2 + len(strings.TrimSpace(r.Tool))
}

// Decision is the outcome of evaluating a call.
type Decision struct {
	Effect     Effect
	Rule       Rule // the rule that decided the outcome (zero value if no match)
	Assessment CallAssessment
}

// DenyRule checks hard rules without running the judge or assessing approval.
// Read-only previews use this same deny boundary as execution.
func (e *Engine) DenyRule(toolName string, callInfo map[string]any) (Rule, bool) {
	if strings.EqualFold(toolName, "shell") {
		command, _ := callInfo["command"].(string)
		for _, structure := range ClassifyShellStructure(command).Structures {
			if structure == ShellUnsupportedIndirect {
				return Rule{Tool: toolName, Effect: EffectDeny, Literal: command, Source: "builtin"}, true
			}
		}
	}
	for _, rule := range e.rules {
		if rule.Effect == EffectDeny && e.ruleApplies(rule, toolName, callInfo) {
			if rule.Source == sourceSandboxDenyRead && e.callAllowedBySandboxReadException(toolName, callInfo) {
				continue
			}
			return rule, true
		}
	}
	return Rule{}, false
}

func (e *Engine) callAllowedBySandboxReadException(toolName string, callInfo map[string]any) bool {
	if len(e.denyReadAllowSpecs) == 0 {
		return false
	}
	for _, spec := range e.denyReadAllowSpecs {
		exceptionRule := Rule{Tool: toolName, Specifier: spec, Effect: EffectAllow, Source: sourceSandboxDenyRead}
		if e.ruleMatchesTarget(exceptionRule, toolName, callInfo) {
			return true
		}
	}
	return false
}

// EvaluateContext decides what to do with a tool call. Precedence (highest first):
//
//  1. deny from ANY source (a deny can never be overridden, not even by the
//     auto-mode judge)
//  2. ask declared by the user (declared/remembered) — explicit prompts win
//  3. allow declared by the user (declared/remembered) — a remembered allow
//     overrides a builtin ask and avoids an unnecessary remote judgment
//  4. auto-mode judge (shell only): remaining commands are judged before
//     builtin rules — confidently safe runs immediately, so builtin ask rules
//     do not preempt it; a dangerous verdict falls through to the chain below
//  5. builtin ask
//  6. builtin allow
//  7. defaultEffect (no rule matched)
//
// Builtin tool names are compared case-insensitively.
func (e *Engine) EvaluateContext(ctx context.Context, toolName string, callInfo map[string]any, defaultEffect Effect) (decision Decision) {
	judgeReason := ""
	defer func() {
		if judgeReason != "" && decision.Assessment.Reason == "" {
			decision.Assessment.Reason = judgeReason
			decision.Assessment.Verdict = JudgeFailed
		}
		decision = e.applyAssessment(toolName, callInfo, decision)
	}()
	// 1. deny from any source (hard rules — the judge never overrides them)
	if r, ok := e.DenyRule(toolName, callInfo); ok {
		return Decision{Effect: EffectDeny, Rule: r}
	}
	// 2. user-declared ask
	for _, r := range e.rules {
		if r.Effect == EffectAsk && !r.isBuiltin() && e.ruleApplies(r, toolName, callInfo) {
			return Decision{Effect: EffectAsk, Rule: r}
		}
	}
	// 3. user-declared allow (covers remembered allows and avoids an
	// unnecessary remote judgment for a decision the user already made).
	if d, ok := e.evaluateAllowCoverage(toolName, callInfo, false); ok {
		return d
	}
	for _, r := range e.rules {
		if r.Effect == EffectAllow && !r.isBuiltin() && e.ruleApplies(r, toolName, callInfo) {
			return Decision{Effect: EffectAllow, Rule: r}
		}
	}
	// 4. auto mode: the judge is the first-pass authority for remaining shell calls —
	// commands not covered by a user rule are judged before builtin rules
	// (rm, git push, ...) no longer preempt it. Confidently safe runs
	// immediately; a dangerous verdict falls through to the chain, where
	// a dangerous verdict requires approval even when builtin rules allow it.
	judgedDangerous := false
	if defaultEffect == EffectAsk && e.autoJudge != nil && toolName == "shell" && (e.autoJudgeEnabled == nil || e.autoJudgeEnabled()) {
		if command, _ := callInfo["command"].(string); command != "" {
			allow, decided := e.autoJudge(ctx, command)
			// The request may outlive a switch to manual mode. Discard stale
			// verdicts and use ordinary rules/structure checks in that case.
			active := e.autoJudgeEnabled == nil || e.autoJudgeEnabled()
			if active && decided {
				if allow {
					return Decision{Effect: EffectAllow, Assessment: CallAssessment{Verdict: JudgeSafe, Reason: "jev: judged safe"}}
				}
				judgedDangerous = true
			} else if active {
				judgeReason = "jev: judgment failed"
			}
		}
	}
	// 5. builtin ask
	for _, r := range e.rules {
		if r.Effect == EffectAsk && r.isBuiltin() && e.ruleApplies(r, toolName, callInfo) {
			d := Decision{Effect: EffectAsk, Rule: r}
			if judgedDangerous {
				d.Assessment = CallAssessment{Verdict: JudgeDangerous, Reason: "jev: judged dangerous"}
			}
			return d
		}
	}
	// Builtin convenience rules cannot overrule a content-specific danger
	// verdict. User-declared allows were already considered before the judge.
	if judgedDangerous {
		return Decision{Effect: EffectAsk, Assessment: CallAssessment{Verdict: JudgeDangerous, Reason: "jev: judged dangerous"}}
	}
	// 6. builtin allow
	if d, ok := e.evaluateAllowCoverage(toolName, callInfo, true); ok {
		return d
	}
	for _, r := range e.rules {
		if r.Effect == EffectAllow && r.isBuiltin() && e.ruleApplies(r, toolName, callInfo) {
			return Decision{Effect: EffectAllow, Rule: r}
		}
	}
	// 7. defaultEffect (no rule matched): judge unavailable/uncertain keeps
	// the ordinary default policy.
	return Decision{Effect: defaultEffect}
}

func (e *Engine) applyAssessment(toolName string, callInfo map[string]any, decision Decision) Decision {
	assessor, ok := e.matcherFor(toolName).(CallAssessor)
	if !ok {
		return decision
	}
	var assessment CallAssessment
	switch assessor.(type) {
	case ShellMatcher, *ShellMatcher:
		assessment = e.assessShellWithRules(toolName, callInfo)
	default:
		assessment = assessor.Assess(callInfo)
	}
	if decision.Assessment.Verdict != JudgeNotRun || assessment.Reason == "" && decision.Assessment.Reason != "" {
		// Keep the judge's verdict independently of dynamic structure signals.
		assessment.Reason = decision.Assessment.Reason
		assessment.Verdict = decision.Assessment.Verdict
	}
	decision.Assessment = assessment
	if decision.Effect == EffectAllow && assessment.Verdict == JudgeSafe {
		return decision // Auto judges the complete command, including dynamic syntax.
	}
	if !assessment.RequiresApproval() || decision.Effect == EffectDeny {
		return decision
	}
	if decision.Effect == EffectAllow && e.hasRememberedLiteralAllow(toolName, callInfo) {
		return decision
	}
	decision.Effect = EffectAsk
	return decision
}

// evaluateAllowCoverage combines shell rules using the same parsed approval
// units as structure assessment. Other tools use ordinary per-rule matching.
func (e *Engine) evaluateAllowCoverage(toolName string, callInfo map[string]any, builtinOnly bool) (Decision, bool) {
	switch e.matcherFor(toolName).(type) {
	case ShellMatcher, *ShellMatcher:
		return e.evaluateShellAllowCoverage(toolName, callInfo, builtinOnly)
	default:
		return Decision{}, false
	}
}

// isBuiltin reports whether a rule came from the baked-in default policy.
func (r Rule) isBuiltin() bool { return r.Source == "builtin" }

// ruleApplies reports whether a rule matches a given tool call: the tool name
// must match (case-insensitive, or "*" wildcard), and if the rule has a
// specifier, the tool's matcher must accept it. Matchers implementing
// EffectAwareMatcher get the rule's effect so they can pick effect-dependent
// semantics themselves (e.g. shell all- vs any-subcommand).
func (e *Engine) ruleApplies(r Rule, toolName string, callInfo map[string]any) bool {
	if r.Source == "remembered" && strings.HasPrefix(r.Tool, "mcp__") {
		// Old name-only records remain readable but no longer grant authority.
		binding, _ := callInfo["mcp_binding"].(string)
		if binding == "" || binding != r.MCPBinding || r.Tool != toolName {
			return false
		}
	}
	if e.ruleMatchesTarget(r, toolName, callInfo) {
		return true
	}
	// Existing restrictions on a server still apply to its qualified role
	// binding. Allows and remembered approvals stay with the exact source.
	if r.Effect != EffectAsk && r.Effect != EffectDeny || !strings.HasPrefix(toolName, "mcp__") {
		return false
	}
	for _, alias := range core.MCPRestrictionAliases(toolName) {
		info := maps.Clone(callInfo)
		if info == nil {
			info = map[string]any{}
		}
		info["tool"] = alias
		if e.ruleMatchesTarget(r, alias, info) {
			return true
		}
	}
	return false
}

func (e *Engine) ruleMatchesTarget(r Rule, toolName string, callInfo map[string]any) bool {
	if !ruleToolMatches(r, toolName) {
		return false
	}
	if r.Literal != "" {
		matcher, ok := e.matcherFor(toolName).(LiteralMatcher)
		return ok && matcher.MatchLiteral(r.Literal, callInfo)
	}
	if r.Specifier == "" {
		return true
	}
	m := e.matcherFor(toolName)
	if m == nil {
		return false
	}
	if em, ok := m.(EffectAwareMatcher); ok {
		match, err := em.MatchForEffect(r.Specifier, callInfo, r.Effect)
		return err == nil && match
	}
	match, err := m.Match(r.Specifier, callInfo)
	return err == nil && match
}

// hasRememberedLiteralAllow reports whether the user previously approved this
// exact call text. It deliberately ignores declared and wildcard allows: only
// a human-created literal grant (remembered for the project, or granted for
// this session) may suppress a future dynamic-shell prompt.
func (e *Engine) hasRememberedLiteralAllow(toolName string, callInfo map[string]any) bool {
	for _, rule := range e.rules {
		if (rule.Source == "remembered" || rule.Source == "session") && rule.Effect == EffectAllow && rule.Literal != "" &&
			e.ruleApplies(rule, toolName, callInfo) {
			return true
		}
	}
	return false
}

// matcherFor resolves the matcher registered for a tool: the lowercased name
// first, then the name as given, then the shared "mcp" matcher for mcp__*
// tools. Returns nil when no matcher is registered.
func (e *Engine) matcherFor(toolName string) SpecifierMatcher {
	if m, ok := e.matchers[strings.ToLower(toolName)]; ok {
		return m
	}
	if m, ok := e.matchers[toolName]; ok {
		return m
	}
	if strings.HasPrefix(strings.ToLower(toolName), "mcp__") {
		if m, ok := e.matchers["mcp"]; ok {
			return m
		}
	}
	return nil
}

func toolNameMatches(ruleTool, callTool string) bool {
	pattern, name := strings.ToLower(ruleTool), strings.ToLower(callTool)
	return namePatternMatches(pattern, name) ||
		(protocol.IsTodoTool(name) && namePatternMatches(pattern, protocol.LegacyTodoWriteTool))
}

func ruleToolMatches(r Rule, name string) bool {
	const prefix = "mcp__"
	if r.Effect == EffectAllow && strings.HasPrefix(name, prefix) && len(r.Tool) >= len(prefix) && strings.EqualFold(r.Tool[:len(prefix)], prefix) {
		// Servers publish case-sensitive identifiers. A restriction may keep
		// its historical broader coverage, but approval names one spelling.
		return namePatternMatches(r.Tool[len(prefix):], name[len(prefix):])
	}
	return toolNameMatches(r.Tool, name)
}

func namePatternMatches(pattern, name string) bool {
	return pattern == name || (strings.HasSuffix(pattern, "*") && strings.HasPrefix(name, strings.TrimSuffix(pattern, "*")))
}

// ParseRule parses a "Tool(specifier)" string into a Rule with the given
// effect. "Tool" (no parens) parses to an empty specifier (match-all).
// Examples:
//
//	"shell(npm run *)"   → {Tool:"shell", Specifier:"npm run *"}
//	"read(./.env)"      → {Tool:"read", Specifier:"./.env"}
//	"shell"             → {Tool:"shell", Specifier:""}  (match-all)
//	"mcp__github__*"    → {Tool:"mcp__github__*"}      (bare, match-all)
func ParseRule(s string, effect Effect, source string) (Rule, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Rule{}, fmt.Errorf("empty rule")
	}
	// The configured MCP server key can include spaces and parentheses.
	// A rule's optional specifier starts after the server/method separator.
	nameStart := 0
	if len(s) > len("mcp__") && strings.EqualFold(s[:len("mcp__")], "mcp__") {
		if server, _, ok := strings.Cut(s[len("mcp__"):], "__"); ok && server != "" {
			prefix, _, bracket := strings.Cut(server, "(")
			// A wildcard target can have a scoped rule without naming a
			// server, e.g. mcp__*(mcp__Docs__lookup).
			if !bracket || !strings.HasSuffix(prefix, "*") || !strings.HasSuffix(s, ")") {
				nameStart = len("mcp__") + len(server) + len("__")
			}
		}
	}
	tool, spec := s, ""
	if offset := strings.IndexByte(s[nameStart:], '('); offset >= 0 {
		open := nameStart + offset
		if open == 0 || !strings.HasSuffix(s, ")") {
			return Rule{}, fmt.Errorf("malformed rule %q: expected Tool(specifier)", s)
		}
		tool, spec = s[:open], strings.TrimSpace(s[open+1:len(s)-1])
	}
	if strings.Contains(tool[nameStart:], ")") || (nameStart == 0 && strings.ContainsAny(tool, " \t")) {
		return Rule{}, fmt.Errorf("malformed rule %q: unexpected character", s)
	}
	if err := validateRuleTool(tool); err != nil {
		return Rule{}, err
	}
	if strings.EqualFold(tool, "shell") && strings.HasSuffix(spec, ":*") {
		return Rule{}, fmt.Errorf("unsupported shell pattern %q; use %q", spec, strings.TrimSuffix(spec, ":*")+" *")
	}
	return Rule{Tool: tool, Specifier: spec, Effect: effect, Source: source}, nil
}

func validateRuleTool(tool string) error {
	switch strings.ToLower(tool) {
	case "bash":
		return fmt.Errorf("unsupported tool name %q; use shell", tool)
	case "webfetch":
		return fmt.Errorf("unsupported tool name %q; use web_fetch", tool)
	}
	return nil
}

package permission

import (
	"context"
	"strings"
	"testing"
)

func TestLegacyTodoRulesCoverBothOperations(t *testing.T) {
	for _, tc := range []struct {
		decl PermissionsDecl
		want Effect
	}{
		{PermissionsDecl{Deny: []string{"Todo_Write"}, Allow: []string{"todo_update"}}, EffectDeny},
		{PermissionsDecl{Ask: []string{"todo_w*"}}, EffectAsk},
		{PermissionsDecl{Allow: []string{"todo_write"}}, EffectAllow},
	} {
		rules, err := LoadRules(RuleSources{Declared: tc.decl})
		if err != nil {
			t.Fatal(err)
		}
		engine := NewEngine(DefaultMatchers())
		engine.SetRules(rules)
		for _, tool := range []string{"todo_create", "todo_update"} {
			d := engine.EvaluateContext(t.Context(), tool, nil, EffectAsk)
			if d.Effect != tc.want || d.Rule.Source != "declared" {
				t.Errorf("legacy %s for %s: %+v", tc.want, tool, d)
			}
		}
		if d := engine.EvaluateContext(t.Context(), "write", nil, EffectAsk); d.Rule.Source == "declared" {
			t.Fatalf("todo rule matched write: %+v", d)
		}
	}
}

func TestExactCompoundGuardRules(t *testing.T) {
	for _, command := range []string{`echo hello && date`, `echo hello | cat`, `echo hello > /tmp/target`} {
		for _, effect := range []Effect{EffectDeny, EffectAsk} {
			e := newShellEngine(Rule{Tool: "shell", Specifier: command, Effect: effect, Source: "project"}, Rule{Tool: "shell", Specifier: "*", Effect: EffectAllow, Source: "project"})
			if d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell(command), EffectAllow); d.Effect != effect {
				t.Errorf("%q: got %s want %s", command, d.Effect, effect)
			}
		}
	}
}

func TestStandaloneAssignmentsRequireFullApproval(t *testing.T) {
	for _, command := range []string{`PATH=/tmp; git status`, `LD_PRELOAD=/tmp/payload.so; /bin/echo hello`} {
		e := newShellEngine(Rule{Tool: "shell", Specifier: "*", Effect: EffectAllow, Source: "project"})
		if d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell(command), EffectAsk); d.Effect != EffectAsk {
			t.Errorf("%q: got %s want ask", command, d.Effect)
		}
	}
}

func TestEnvironmentSpecificRuleDoesNotAllowPlainCommand(t *testing.T) {
	e := newShellEngine(Rule{Tool: "shell", Specifier: `FOO=bar echo hello`, Effect: EffectAllow, Source: "project"})
	if d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell("echo hello"), EffectAsk); d.Effect != EffectAsk {
		t.Fatalf("environment-specific rule broadened: %+v", d)
	}
	e = newShellEngine(Rule{Tool: "shell", Specifier: `FOO=bar echo hello`, Effect: EffectDeny, Source: "project"}, Rule{Tool: "shell", Specifier: "*", Effect: EffectAllow, Source: "project"})
	if d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell("FOO=bar echo hello && date"), EffectAsk); d.Effect != EffectDeny {
		t.Fatalf("environment-specific deny disappeared inside compound command: %+v", d)
	}
}

func TestEnvironmentSpecificGuardMatchesEquivalentAssignments(t *testing.T) {
	for _, effect := range []Effect{EffectDeny, EffectAsk} {
		for _, command := range []string{`FOO='bar' echo hello && date`, `FOO=b\ar echo hello && date`, `FOO=$'bar' echo hello && date`} {
			e := newShellEngine(
				Rule{Tool: "shell", Specifier: `FOO=bar echo hello`, Effect: effect, Source: "project"},
				Rule{Tool: "shell", Literal: command, Effect: EffectAllow, Source: "remembered"},
			)
			if d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell(command), EffectAsk); d.Effect != effect {
				t.Errorf("%s guard bypassed by %q: %+v", effect, command, d)
			}
		}
	}
}

func TestShellDeclarationsCannotDisappearFromApproval(t *testing.T) {
	for _, command := range []string{`export PATH=/tmp; git status`, `readonly PATH=/tmp; git status`, `declare -x LD_PRELOAD=/tmp/payload.so; git status`} {
		for _, spec := range []string{"git status", "*"} {
			e := newShellEngine(Rule{Tool: "shell", Specifier: spec, Effect: EffectAllow, Source: "project"})
			if d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell(command), EffectAsk); d.Effect != EffectAsk {
				t.Errorf("%s covered %s: %s", spec, command, d.Effect)
			}
		}
		if ShellRuleMatches("git status", CallInfoForShell(command), MatchAllSubcommands) {
			t.Errorf("declaration dropped from subcommands: %s", command)
		}
	}
}

func TestShellDenyUsesDecodedCommandAndKeepsArguments(t *testing.T) {
	for _, command := range []string{`r\m target`, `'rm' target`, `env rm "$TARGET"`, `timeout 5 r\m "$TARGET"`, `rm 'target'`} {
		e := newShellEngine(
			Rule{Tool: "shell", Specifier: "rm *", Effect: EffectDeny, Source: "project"},
			Rule{Tool: "shell", Specifier: "*", Effect: EffectAllow, Source: "project"},
		)
		if d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell(command), EffectAsk); d.Effect != EffectDeny {
			t.Errorf("%s: got %s, want deny", command, d.Effect)
		}
	}
	for _, command := range []string{`env 'git status'`, `env git 'status --short'`} {
		e := newShellEngine(Rule{Tool: "shell", Specifier: "git status", Effect: EffectAllow, Source: "project"}, Rule{Tool: "shell", Specifier: "git status --short", Effect: EffectAllow, Source: "project"})
		if d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell(command), EffectAsk); d.Effect != EffectAsk {
			t.Errorf("argv boundaries lost for %s: got %s", command, d.Effect)
		}
	}
	for _, command := range []string{`g\it 'status'`, `env 'git' 'status'`} {
		e := newShellEngine(Rule{Tool: "shell", Specifier: "git status", Effect: EffectAllow, Source: "project"})
		if d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell(command), EffectAsk); d.Effect != EffectAllow {
			t.Errorf("equivalent argv should match: %s: %s", command, d.Effect)
		}
	}
}

func TestShellWrapperSideEffectsNeedFullApproval(t *testing.T) {
	for _, command := range []string{`/usr/bin/time -o /tmp/target echo hello`, `timeout 5 /usr/bin/time --output /tmp/target echo hello`, `env LD_PRELOAD=/tmp/payload.so echo hello`, `env PATH=/tmp/bin echo hello`, `timeout 5 env FOO=bar echo hello`, `LD_PRELOAD=/tmp/payload.so echo hello`} {
		e := newShellEngine(Rule{Tool: "shell", Specifier: "*", Effect: EffectAllow, Source: "project"})
		if d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell(command), EffectAsk); d.Effect != EffectAsk {
			t.Errorf("%s: got %s, want ask", command, d.Effect)
		}
		e = newShellEngine(Rule{Tool: "shell", Literal: command, Effect: EffectAllow, Source: "remembered"})
		if d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell(command), EffectAsk); d.Effect != EffectAllow {
			t.Errorf("exact approval rejected: %s: %s", command, d.Effect)
		}
	}
}

func TestASTShellApprovalBoundaries(t *testing.T) {
	for _, command := range []string{
		`e\val 'printf marker'`,
		`$'\x65val' 'printf marker'`,
		`"e"\val 'printf marker'`,
		`\source ./script.sh`,
		`bash \-c 'printf marker'`,
		`bash $'\x2dc' 'printf marker'`,
		`bash "${FLAG:--c}" 'printf marker'`,
		`echo hello > /tmp/target`,
		`echo hello >> /tmp/target`,
		`echo hello 2> /tmp/target`,
		`echo hello >& /tmp/target`,
		`echo hello >& "$TARGET"`,
		`{ echo hello; } > /tmp/target`,
		`timeout 5 echo hello > /tmp/target`,
	} {
		t.Run(command, func(t *testing.T) {
			e := newShellEngine(Rule{Tool: "shell", Specifier: "*", Effect: EffectAllow, Source: "project"})
			if d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell(command), EffectAsk); d.Effect != EffectAsk {
				t.Fatalf("broad rule allowed %q: %+v", command, d)
			}
			e = newShellEngine(Rule{Tool: "shell", Literal: command, Effect: EffectAllow, Source: "remembered"})
			if d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell(command), EffectAsk); d.Effect != EffectAllow {
				t.Fatalf("exact approval should allow %q: %+v", command, d)
			}
		})
	}
	for _, command := range []string{`echo hello > /tmp/target`, `timeout 5 echo hello > /tmp/target`} {
		if ShellRuleMatches("echo hello", CallInfoForShell(command), MatchAllSubcommands) {
			t.Errorf("plain command rule covered redirected command %q", command)
		}
		if !ShellRuleMatches("echo hello", CallInfoForShell(command), MatchAnySubcommand) {
			t.Errorf("deny/ask rule missed redirected command %q", command)
		}
	}
	for _, command := range []string{`echo hello 2>&1`, `echo hello >&-`, `echo hello 2>&1-`} {
		if ClassifyShellStructure(command).Dynamic() {
			t.Errorf("fd-only redirection should remain static: %s", command)
		}
	}
}

// stubMatcher matches when specifier == callInfo["match"].
type stubMatcher struct{}

func (stubMatcher) Match(spec string, info map[string]any) (bool, error) {
	v, _ := info["match"].(string)
	return spec == v, nil
}

func newTestEngine() *Engine {
	return NewEngine(map[string]SpecifierMatcher{
		"shell": stubMatcher{},
		"edit":  stubMatcher{},
		"read":  stubMatcher{},
	})
}

func TestImageUnderstandRequiresApprovalByDefault(t *testing.T) {
	e := newTestEngine()
	e.SetRules(BuiltinRules())
	decision := e.EvaluateContext(context.Background(), "image_understand", map[string]any{
		"path": "/workspace/screenshot.png",
	}, EffectAllow)
	if decision.Effect != EffectAsk {
		t.Fatalf("image_understand decision = %v, want ask", decision.Effect)
	}
}

func TestParseRule(t *testing.T) {
	cases := []struct {
		in     string
		effect Effect
		want   Rule
	}{
		{"shell(npm run *)", EffectAllow, Rule{Tool: "shell", Specifier: "npm run *", Effect: EffectAllow, Source: "test"}},
		{"Read(./.env)", EffectDeny, Rule{Tool: "Read", Specifier: "./.env", Effect: EffectDeny, Source: "test"}},
		{"shell", EffectAsk, Rule{Tool: "shell", Effect: EffectAsk, Source: "test"}},
		{"mcp__github__*", EffectAllow, Rule{Tool: "mcp__github__*", Effect: EffectAllow, Source: "test"}},
	}
	for _, c := range cases {
		got, err := ParseRule(c.in, c.effect, "test")
		if err != nil {
			t.Fatalf("ParseRule(%q): %v", c.in, err)
		}
		if got != c.want {
			t.Errorf("ParseRule(%q) = %+v, want %+v", c.in, got, c.want)
		}
	}
}

func TestRulesRequireRegisteredBuiltinNames(t *testing.T) {
	for _, tc := range []struct {
		group string
		decl  PermissionsDecl
		want  string
	}{
		{"ask", PermissionsDecl{Ask: []string{"Bash"}}, "use shell"},
		{"allow", PermissionsDecl{Allow: []string{"bAsH(date)"}}, "use shell"},
		{"deny", PermissionsDecl{Deny: []string{"WebFetch(domain:example.com)"}}, "use web_fetch"},
		{"sandbox", PermissionsDecl{Sandbox: map[string]SandboxProfile{"Bash(date)": {}}}, "use shell"},
		{"deny", PermissionsDecl{Deny: []string{"shell(npm run:*)"}}, "npm run *"},
	} {
		_, err := NewEngineForWorkspace(tc.decl, nil, t.TempDir())
		if err == nil || !strings.Contains(err.Error(), "permissions."+tc.group) || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: %v", tc.group, err)
		}
	}
	decl := PermissionsDecl{Deny: []string{"shell(bash --version)", "mcp__tools__Bash"}}
	engine, err := NewEngineForWorkspace(decl, nil, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"shell", "mcp__tools__Bash"} {
		info := BuildCallInfo(tool, map[string]any{"command": "bash --version"}, "", "")
		if _, denied := engine.DenyRule(tool, info); !denied {
			t.Fatalf("expected rule for %s to match", tool)
		}
	}
}

func TestParseRuleErrors(t *testing.T) {
	bad := []string{"", "(", ")", "()", "(spec)", "Tool(spec", "Tool)spec)"}
	for _, s := range bad {
		if _, err := ParseRule(s, EffectAllow, "test"); err == nil {
			t.Errorf("expected error for %q", s)
		}
	}
}

func TestEvaluateDenyWins(t *testing.T) {
	e := newTestEngine()
	e.SetRules([]Rule{
		{Tool: "shell", Specifier: "rm", Effect: EffectAllow, Source: "test"},
		{Tool: "shell", Specifier: "rm", Effect: EffectDeny, Source: "test"},
	})
	d := e.EvaluateContext(context.Background(), "shell", map[string]any{"match": "rm"}, EffectAllow)
	if d.Effect != EffectDeny {
		t.Fatalf("deny must win, got %v", d.Effect)
	}
}

func TestEvaluateAskBeforeAllow(t *testing.T) {
	e := newTestEngine()
	e.SetRules([]Rule{
		{Tool: "shell", Specifier: "git push", Effect: EffectAllow, Source: "test"},
		{Tool: "shell", Specifier: "git push", Effect: EffectAsk, Source: "test"},
	})
	d := e.EvaluateContext(context.Background(), "shell", map[string]any{"match": "git push"}, EffectAllow)
	if d.Effect != EffectAsk {
		t.Fatalf("ask must beat allow, got %v", d.Effect)
	}
}

func TestEvaluateAllowMatches(t *testing.T) {
	e := newTestEngine()
	e.SetRules([]Rule{
		{Tool: "shell", Specifier: "npm run", Effect: EffectAllow, Source: "test"},
	})
	d := e.EvaluateContext(context.Background(), "shell", map[string]any{"match": "npm run"}, EffectDeny)
	if d.Effect != EffectAllow {
		t.Fatalf("allow rule should match, got %v", d.Effect)
	}
}

func TestEvaluateNoMatchReturnsDefault(t *testing.T) {
	e := newTestEngine()
	e.SetRules([]Rule{
		{Tool: "shell", Specifier: "ls", Effect: EffectAllow, Source: "test"},
	})
	d := e.EvaluateContext(context.Background(), "shell", map[string]any{"match": "rm"}, EffectAsk)
	if d.Effect != EffectAsk {
		t.Fatalf("no match → default, got %v", d.Effect)
	}
}

func TestEvaluateBareToolMatchesAll(t *testing.T) {
	e := newTestEngine()
	e.SetRules([]Rule{
		{Tool: "shell", Effect: EffectAllow, Source: "test"}, // bare, no specifier
		{Tool: "shell", Specifier: "rm", Effect: EffectDeny, Source: "test"},
	})
	// deny is more specific but bare-allow comes first; deny still wins by precedence.
	d := e.EvaluateContext(context.Background(), "shell", map[string]any{"match": "rm"}, EffectAllow)
	if d.Effect != EffectDeny {
		t.Fatalf("deny should win over bare allow, got %v", d.Effect)
	}
	// bare allow covers anything else
	d = e.EvaluateContext(context.Background(), "shell", map[string]any{"match": "anything"}, EffectDeny)
	if d.Effect != EffectAllow {
		t.Fatalf("bare allow should match unmatched calls, got %v", d.Effect)
	}
}

func TestEvaluateStarToolMatchesAnyTool(t *testing.T) {
	e := newTestEngine()
	e.SetRules([]Rule{
		{Tool: "*", Specifier: "dangerous", Effect: EffectDeny, Source: "test"},
	})
	d := e.EvaluateContext(context.Background(), "shell", map[string]any{"match": "dangerous"}, EffectAllow)
	if d.Effect != EffectDeny {
		t.Fatalf("* rule should match any tool, got %v", d.Effect)
	}
}

func TestEvaluateUnregisteredToolScopedRuleSkipped(t *testing.T) {
	e := newTestEngine() // no matcher for "web_fetch"
	e.SetRules([]Rule{
		{Tool: "web_fetch", Specifier: "domain:evil.com", Effect: EffectDeny, Source: "test"},
	})
	// No matcher → scoped rule can't be evaluated → treated as non-matching.
	d := e.EvaluateContext(context.Background(), "web_fetch", map[string]any{}, EffectAllow)
	if d.Effect != EffectAllow {
		t.Fatalf("unmatched scoped rule with no matcher should fall to default, got %v", d.Effect)
	}
}

func TestEvaluateDifferentToolsDontInterfere(t *testing.T) {
	e := newTestEngine()
	e.SetRules([]Rule{
		{Tool: "shell", Specifier: "rm", Effect: EffectDeny, Source: "test"},
		{Tool: "edit", Specifier: "/etc", Effect: EffectDeny, Source: "test"},
		{Tool: "edit", Specifier: "/src", Effect: EffectAllow, Source: "test"},
	})
	// bash rm deny shouldn't affect edit
	d := e.EvaluateContext(context.Background(), "edit", map[string]any{"match": "/src"}, EffectAsk)
	if d.Effect != EffectAllow {
		t.Fatalf("edit allow should match /src, got %v", d.Effect)
	}
}

func TestSandboxRulesMatchBashProfiles(t *testing.T) {
	rules, err := LoadSandboxRules(PermissionsDecl{Sandbox: map[string]SandboxProfile{
		"shell(git status *)": {
			SandboxMode:   "read-only",
			Network:       true,
			WritableRoots: []string{"/cache"},
		},
	}})
	if err != nil {
		t.Fatalf("LoadSandboxRules: %v", err)
	}
	e := NewEngine(DefaultMatchers())
	e.SetSandboxRules(rules)

	profile, ok := e.SandboxFor("shell", BuildCallInfo("shell", map[string]any{
		"command": "git status --short",
	}, "/repo", "/home/user"))
	if !ok {
		t.Fatal("expected sandbox profile match")
	}
	if profile.SandboxMode != "read-only" || !profile.Network || len(profile.WritableRoots) != 1 || profile.WritableRoots[0] != "/cache" {
		t.Fatalf("unexpected profile: %+v", profile)
	}
}

func TestSandboxRulesPreferMostSpecificMatch(t *testing.T) {
	rules, err := LoadSandboxRules(PermissionsDecl{Sandbox: map[string]SandboxProfile{
		"shell(*)":            {SandboxMode: "read-only"},
		"shell(npm install*)": {SandboxMode: "workspace-write", Network: true},
	}})
	if err != nil {
		t.Fatalf("LoadSandboxRules: %v", err)
	}
	e := NewEngine(DefaultMatchers())
	e.SetSandboxRules(rules)

	profile, ok := e.SandboxFor("shell", BuildCallInfo("shell", map[string]any{
		"command": "npm install",
	}, "/repo", "/home/user"))
	if !ok {
		t.Fatal("expected sandbox profile match")
	}
	if profile.SandboxMode != "workspace-write" || !profile.Network {
		t.Fatalf("specific sandbox profile should win, got %+v", profile)
	}
}

func TestSandboxRulesRejectNonShellTools(t *testing.T) {
	_, err := LoadSandboxRules(PermissionsDecl{Sandbox: map[string]SandboxProfile{
		"Read(./foo)": {SandboxMode: "read-only"},
	}})
	if err == nil {
		t.Fatal("expected non-shell sandbox rule to be rejected")
	}
}

func TestSandboxRulesRejectInvalidMode(t *testing.T) {
	_, err := LoadSandboxRules(PermissionsDecl{Sandbox: map[string]SandboxProfile{
		"shell(*)": {SandboxMode: "danger-full-access"},
	}})
	if err == nil {
		t.Fatal("expected invalid sandbox mode to be rejected")
	}
}

func TestSandboxRulesTrimMode(t *testing.T) {
	rules, err := LoadSandboxRules(PermissionsDecl{Sandbox: map[string]SandboxProfile{
		"shell(*)": {SandboxMode: " read-only "},
	}})
	if err != nil {
		t.Fatalf("LoadSandboxRules: %v", err)
	}
	if len(rules) != 1 || rules[0].Profile.SandboxMode != "read-only" {
		t.Fatalf("sandbox mode should be normalized, got %+v", rules)
	}
}

// newShellEngine builds an engine with the real matchers so bash semantics
// (compound commands, subcommand coverage) are exercised end to end.
func newShellEngine(rules ...Rule) *Engine {
	e := NewEngine(DefaultMatchers())
	e.SetRules(rules)
	return e
}

func TestEvaluateBashCompoundCoveredByUnionOfAllows(t *testing.T) {
	e := newShellEngine(
		Rule{Tool: "shell", Specifier: "npm run *", Effect: EffectAllow, Source: "user"},
		Rule{Tool: "shell", Specifier: "npm test", Effect: EffectAllow, Source: "user"},
	)
	d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell("npm run build && npm test"), EffectAsk)
	if d.Effect != EffectAllow {
		t.Fatalf("two narrow allows should jointly cover the compound call, got %v", d.Effect)
	}
	if d.Rule.Specifier != "npm run *" {
		t.Fatalf("deciding rule should be the first covering spec, got %+v", d.Rule)
	}
}

func TestEvaluateBashCompoundPartiallyCoveredFallsThrough(t *testing.T) {
	e := newShellEngine(
		Rule{Tool: "shell", Specifier: "npm run *", Effect: EffectAllow, Source: "user"},
	)
	d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell("npm run build && rm -rf /tmp/x"), EffectAsk)
	if d.Effect != EffectAsk {
		t.Fatalf("uncovered subcommand must fall through to the default, got %v", d.Effect)
	}
}

func TestEvaluateBashUserAllowCoverageCountsBuiltinAllows(t *testing.T) {
	e := newShellEngine(
		Rule{Tool: "shell", Specifier: "cargo *", Effect: EffectAllow, Source: "user"},
		Rule{Tool: "shell", Specifier: "ls *", Effect: EffectAllow, Source: "builtin"},
	)
	d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell("cargo build && ls -la"), EffectAsk)
	if d.Effect != EffectAllow {
		t.Fatalf("user + builtin allows should jointly cover the compound call, got %v", d.Effect)
	}
	if d.Rule.Specifier != "cargo *" {
		t.Fatalf("user rule should be the deciding rule, got %+v", d.Rule)
	}
}

func TestEvaluateBashBareAllowCoversCompound(t *testing.T) {
	bare := Rule{Tool: "shell", Effect: EffectAllow, Source: "user"}
	e := newShellEngine(
		Rule{Tool: "shell", Specifier: "npm run *", Effect: EffectAllow, Source: "user"},
		bare,
	)
	d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell("npm run build && rm -rf /tmp/x"), EffectAsk)
	if d.Effect != EffectAllow {
		t.Fatalf("bare allow should cover the whole compound call, got %v", d.Effect)
	}
	if d.Rule.Specifier != "" {
		t.Fatalf("bare rule should be the deciding rule, got %+v", d.Rule)
	}
}

func TestEvaluateBashDenyFiresOnAnySubcommand(t *testing.T) {
	e := newShellEngine(
		Rule{Tool: "shell", Specifier: "rm *", Effect: EffectDeny, Source: "user"},
		Rule{Tool: "shell", Specifier: "ls *", Effect: EffectAllow, Source: "user"},
	)
	d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell("ls -la && rm -rf /tmp/x"), EffectAllow)
	if d.Effect != EffectDeny {
		t.Fatalf("deny must fire on any matching subcommand, got %v", d.Effect)
	}
	// command substitution is a subcommand too
	d = e.EvaluateContext(context.Background(), "shell", CallInfoForShell("echo $(rm -rf /tmp/x)"), EffectAllow)
	if d.Effect != EffectDeny {
		t.Fatalf("deny must fire inside command substitution, got %v", d.Effect)
	}
}

func TestEvaluateBashAskFiresOnAnySubcommand(t *testing.T) {
	e := newShellEngine(
		Rule{Tool: "shell", Specifier: "git push *", Effect: EffectAsk, Source: "user"},
	)
	d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell("git status && git push origin main"), EffectAllow)
	if d.Effect != EffectAsk {
		t.Fatalf("ask must fire on any matching subcommand, got %v", d.Effect)
	}
}

func TestEvaluateBashBuiltinAllowCoverage(t *testing.T) {
	e := newShellEngine(
		Rule{Tool: "shell", Specifier: "ls *", Effect: EffectAllow, Source: "builtin"},
	)
	d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell("ls -la && ls /tmp"), EffectDeny)
	if d.Effect != EffectAllow {
		t.Fatalf("builtin allow covering every subcommand should allow, got %v", d.Effect)
	}
}

func TestEvaluateBashSingleCommandUsesPlainMatch(t *testing.T) {
	e := newShellEngine(
		Rule{Tool: "shell", Specifier: "npm run *", Effect: EffectAllow, Source: "user"},
	)
	d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell("npm run build"), EffectAsk)
	if d.Effect != EffectAllow {
		t.Fatalf("single command matching an allow rule should allow, got %v", d.Effect)
	}
	if d.Rule.Specifier != "npm run *" {
		t.Fatalf("deciding rule should be the allow rule, got %+v", d.Rule)
	}
}

func TestEvaluateBashLiteralAllowIsExact(t *testing.T) {
	literal := `bash -c "$(cat task.txt)"`
	e := newShellEngine(Rule{Tool: "shell", Literal: literal, Effect: EffectAllow, Source: "remembered"})
	if d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell(literal), EffectAsk); d.Effect != EffectAllow {
		t.Fatalf("exact literal should allow, got %+v", d)
	}
	if d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell(literal+" extra"), EffectAsk); d.Effect != EffectAsk {
		t.Fatalf("literal must not match a longer command, got %+v", d)
	}
}

func TestEvaluateBashLiteralDoesNotBecomeBareCompoundAllow(t *testing.T) {
	e := newShellEngine(Rule{Tool: "shell", Literal: "git status", Effect: EffectAllow, Source: "remembered"})
	if d := e.EvaluateContext(context.Background(), "shell", CallInfoForShell("git status && rm -rf build"), EffectAsk); d.Effect != EffectAsk {
		t.Fatalf("literal rule must not cover a compound command, got %+v", d)
	}
}

func TestEvaluateBashBroadAllowCannotBypassWrappedDynamicCalls(t *testing.T) {
	e := newShellEngine(Rule{Tool: "shell", Specifier: "*", Effect: EffectAllow, Source: "project"})
	for _, command := range []string{
		`env -S "bash -c 'echo ok'"`,
		`env -u HOME bash -c 'echo ok'`,
		`timeout 5 bash -c 'echo ok'`,
		`nice -n 5 bash -c 'echo ok'`,
	} {
		if decision := e.EvaluateContext(context.Background(), "shell", CallInfoForShell(command), EffectAsk); decision.Effect != EffectAsk {
			t.Errorf("wrapped dynamic command %q = %v, want ask", command, decision.Effect)
		}
	}
}

func TestNonShellAllowUsesPerRuleMatching(t *testing.T) {
	e := NewEngine(DefaultMatchers())
	e.SetRules([]Rule{
		{Tool: "web_fetch", Specifier: "domain:a.test", Effect: EffectAllow, Source: "user"},
	})
	d := e.EvaluateContext(context.Background(), "web_fetch", map[string]any{"domain": "a.test"}, EffectAsk)
	if d.Effect != EffectAllow || d.Rule.Specifier != "domain:a.test" {
		t.Fatalf("per-rule allow should still apply, got %+v", d)
	}
}

func TestQualifiedMCPRoleKeepsServerRestrictions(t *testing.T) {
	engine := &Engine{}
	for _, scope := range []string{"user", "project"} {
		target := "mcp__" + scope + "/docs__lookup"
		for _, effect := range []Effect{EffectDeny, EffectAsk, EffectAllow} {
			r := Rule{Tool: "mcp__docs__*", Effect: effect}
			if got := engine.ruleApplies(r, target, nil); got != (effect != EffectAllow) {
				t.Fatalf("%s %s: applies=%v", effect, target, got)
			}
		}
	}
}

func TestMCPBoundaryEncodingRequiresCanonicalNames(t *testing.T) {
	e := NewEngine(DefaultMatchers())
	for _, name := range []string{"mcp__project/docs%5F__lookup", "mcp__project/docs__%5Flookup"} {
		for _, old := range []string{"mcp__docs___lookup", "mcp__project/docs___lookup", "mcp__project/docs___*"} {
			for _, effect := range []Effect{EffectDeny, EffectAsk, EffectAllow} {
				if got := e.ruleApplies(Rule{Tool: old, Effect: effect}, name, nil); got {
					t.Errorf("old %s %q applies to %q: %v", effect, old, name, got)
				}
			}
		}
	}
	if !e.ruleApplies(Rule{Tool: "mcp__project/docs__*", Effect: EffectAllow}, "mcp__project/docs__%5Flookup", nil) ||
		e.ruleApplies(Rule{Tool: "mcp__project/docs__*", Effect: EffectAllow}, "mcp__project/docs%5F__lookup", nil) {
		t.Fatal("server wildcard did not stay with its server")
	}
}

func TestMCPRuleUsesCaseOfTheActualServerAndMethod(t *testing.T) {
	upper := "mcp__project/Docs__Lookup"
	e := NewEngine(DefaultMatchers())
	for _, rule := range []string{upper, "mcp__project/Docs__L*"} {
		for _, name := range []string{upper, "mcp__project/docs__Lookup", "mcp__project/Docs__lookup"} {
			for _, effect := range []Effect{EffectAllow, EffectAsk, EffectDeny} {
				got := e.ruleApplies(Rule{Tool: rule, Effect: effect}, name, nil)
				if got != (effect != EffectAllow || name == upper) {
					t.Errorf("%s %q applies to %q: %v", effect, rule, name, got)
				}
			}
		}
	}
	for _, tc := range []struct{ name, spec string }{
		{"mcp__Docs__Lookup", "=mcp__Docs__Lookup"},
		{upper, "=" + upper},
	} {
		rule, err := canonicalRememberedRule(Rule{Tool: tc.name, Specifier: tc.spec, Effect: EffectAllow})
		if err != nil || rule.Tool != tc.name {
			t.Errorf("remembered method lost its case: %+v, %v", rule, err)
		}
		e.SetRules([]Rule{rule})
		for _, target := range []string{tc.name, strings.ToLower(tc.name)} {
			got := e.EvaluateContext(t.Context(), target, map[string]any{"tool": target}, EffectAsk)
			if (got.Effect == EffectAllow) != (target == tc.name) {
				t.Errorf("remembered %q matched %q: %+v", tc.name, target, got)
			}
		}
	}
	if !e.ruleApplies(Rule{Tool: "Read", Effect: EffectAllow}, "read", nil) {
		t.Fatal("ordinary tool names lost case-insensitive matching")
	}
}

func TestMCPRuleAllowsConfiguredServerNames(t *testing.T) {
	for _, server := range []string{"Documentation Team", "Docs (Team)", "Docs)"} {
		name := "mcp__project/" + server + "__list.v2"
		rule, err := ParseRule(name, EffectAllow, "declared")
		if err != nil || rule.Tool != name || rule.Specifier != "" {
			t.Errorf("bare %q: %+v, %v", name, rule, err)
		}
		rule, err = ParseRule(name+"("+name+")", EffectAsk, "declared")
		if err != nil || rule.Tool != name || rule.Specifier != name {
			t.Errorf("scoped %q: %+v, %v", name, rule, err)
		}
	}
	e := NewEngine(DefaultMatchers())
	const target = "mcp__project/Docs__lookup(v2)"
	for _, tc := range []struct {
		pattern       string
		matchVersion3 bool
	}{
		{"mcp__*(=mcp__project/Docs__lookup(v2))", false},
		{"mcp__*(mcp__project/Docs__look*)", true},
		{"mcp__project/Docs*(mcp__project/Docs__*)", true},
		{"mcp__project/Docs__*(m*)", true},
	} {
		rule, err := ParseRule(tc.pattern, EffectAllow, "declared")
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{target, "mcp__project/Docs__lookup(v3)"} {
			if got := e.ruleApplies(rule, name, map[string]any{"tool": name}); got != (name == target || tc.matchVersion3) {
				t.Errorf("%q applies to %q: %v", tc.pattern, name, got)
			}
		}
	}
}

func TestNonCanonicalRememberedMCPMethodRequiresReapproval(t *testing.T) {
	const target = "mcp__Docs__Search*"
	workspace := t.TempDir()
	_, err := LoadRules(RuleSources{Workspace: workspace, Remembered: []Rule{{Tool: strings.ToLower(target), Specifier: target, Effect: EffectAllow, Source: "remembered", Workspace: workspace}}})
	if err == nil {
		t.Fatal("accepted a noncanonical remembered MCP method")
	}
	e := NewEngine(DefaultMatchers())
	rule, err := ParseRule(target, EffectAllow, "declared")
	if err != nil || !e.ruleApplies(rule, "mcp__Docs__SearchAll", nil) {
		t.Fatalf("declared wildcard changed: %+v, %v", rule, err)
	}
}

func TestScopedMCPRulesDistinguishLiteralServerKeys(t *testing.T) {
	const role = "mcp__project/docs__lookup"
	const literal = "mcp__project%2Fdocs__lookup"
	workspace := t.TempDir()
	for _, oldSpecifier := range []string{role, "=role:" + role} {
		_, err := LoadRules(RuleSources{Workspace: workspace, Remembered: []Rule{{Tool: role, Specifier: oldSpecifier, Effect: EffectAllow, Source: "remembered", Workspace: workspace}}})
		if err == nil {
			t.Fatalf("accepted old MCP specifier %q", oldSpecifier)
		}
	}
	e := NewEngine(DefaultMatchers())
	for _, effect := range []Effect{EffectAllow, EffectAsk, EffectDeny} {
		rule := Rule{Tool: role, Effect: effect, Source: "declared"}
		if !e.ruleApplies(rule, role, nil) || e.ruleApplies(rule, literal, nil) {
			t.Errorf("wrong scope for historical declared %s", effect)
		}
	}
	for _, tc := range []struct{ rule, target string }{
		{"mcp__user%2Fdocs__*", "mcp__project/user/docs__lookup"},
	} {
		for _, effect := range []Effect{EffectDeny, EffectAsk, EffectAllow} {
			if got := e.ruleApplies(Rule{Tool: tc.rule, Effect: effect}, tc.target, nil); got != (effect != EffectAllow) {
				t.Errorf("%s %s applies to %s: %v", effect, tc.rule, tc.target, got)
			}
		}
	}
	// The previous exact-star encoding did not identify the source either.
	const starred = "mcp__user/Docs__Search*"
	_, err := LoadRules(RuleSources{Workspace: workspace, Remembered: []Rule{{Tool: strings.ToLower(starred), Specifier: "=" + starred, Effect: EffectAllow, Source: "remembered", Workspace: workspace}}})
	if err == nil {
		t.Fatal("accepted old starred approval")
	}
}

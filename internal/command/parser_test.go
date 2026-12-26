package command

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"nekocode/internal/config"
	"nekocode/internal/i18n"
	"nekocode/protocol"
)

func TestParserParse(t *testing.T) {
	p := NewParser()
	for _, name := range []string{"help", "plan", "stats"} {
		p.RegisterInfo(name, "", func(context.Context, string) string { return "" })
	}

	tests := []struct {
		input      string
		wantPrefix string
		wantName   string
		wantArgs   string
	}{
		{"/help", "/", "help", ""},
		{"/plan  do  something\nnext ", "/", "plan", "do  something\nnext"},
		{"not a command", "", "", ""},
		{"/STATS", "/", "stats", ""},
		{"$review fix this", "$", "review", "fix this"},
	}
	for _, tt := range tests {
		cmd := p.Parse(tt.input)
		if cmd.prefix != tt.wantPrefix {
			t.Errorf("Parse(%q).Prefix = %q, want %q", tt.input, cmd.prefix, tt.wantPrefix)
		}
		if cmd.name != tt.wantName {
			t.Errorf("Parse(%q).Name = %q, want %q", tt.input, cmd.name, tt.wantName)
		}
		if cmd.args != tt.wantArgs {
			t.Errorf("Parse(%q) argument text = %q, want %q", tt.input, cmd.args, tt.wantArgs)
		}
	}
}

func TestParserMenuIsOptionalAndDynamic(t *testing.T) {
	p := NewParser()
	p.RegisterInfo("model", "", func(context.Context, string) string { return "" })
	p.RegisterMenu("model", func(_ context.Context, args string) (protocol.CommandMenu, bool) {
		if args != "" {
			return protocol.CommandMenu{}, false
		}
		return protocol.CommandMenu{Title: "Models", Items: []protocol.CommandMenuItem{{Value: "/model fast"}}}, true
	})

	menu, ok := p.Menu(context.Background(), "/model")
	if !ok || menu.Title != "Models" || len(menu.Items) != 1 {
		t.Fatalf("model menu = %+v, %v", menu, ok)
	}
	if _, ok := p.Menu(context.Background(), "/model fast"); ok {
		t.Fatal("model menu remained open after a model argument")
	}
	if _, ok := p.Menu(context.Background(), "/help"); ok {
		t.Fatal("help should not expose a command menu")
	}
}

func TestRootMenuNeverAutoSubmitsCommands(t *testing.T) {
	p := NewParser()
	p.RegisterInfo("new", "", func(context.Context, string) string { return "" })
	p.RegisterInfo("model", "", func(context.Context, string) string { return "" })
	p.RegisterMenu("model", func(context.Context, string) (protocol.CommandMenu, bool) {
		return protocol.CommandMenu{}, true
	})
	for _, item := range p.RootMenu(SlashPrefix).Items {
		if item.Submit {
			t.Fatalf("root item %q auto-submits", item.Value)
		}
	}
}

func TestParserExecute(t *testing.T) {
	h := New(Deps{})
	h.RegisterInfo("test", "", func(context.Context, string) string { return "ok" })
	for _, tc := range []struct {
		input  string
		action protocol.CommandAction
		output string
	}{
		{"/unknown", protocol.CommandIgnored, ""},
		{"", protocol.CommandIgnored, ""},
		{"/test", protocol.CommandHandled, "ok"},
		{"/plan inspect", protocol.CommandContinue, ""},
		{"/plan", protocol.CommandHandled, "Usage: /plan <task>"},
		{"$unknown", protocol.CommandHandled, "Unknown command: $unknown. Type /help for available commands."},
	} {
		got, err := h.Execute(t.Context(), h.Parse(tc.input))
		if err != nil || got.Action != tc.action || got.Output != tc.output {
			t.Errorf("%q: got %+v, err=%v", tc.input, got, err)
		}
	}
}

func TestParsedCommandKeepsItsAdmissionPolicyAndHandler(t *testing.T) {
	p := NewParser()
	p.RegisterLocalInfo("test", "", func(context.Context, string) string { return "local" })
	before := p.Parse("/test")
	p.RegisterInfo("test", "", func(context.Context, string) string { return "foreground" })
	after := p.Parse("/test")
	if !before.Local() || after.Local() || commandText(t, t.Context(), before) != "local" || commandText(t, t.Context(), after) != "foreground" {
		t.Fatal("a registration change mixed a handler with a different admission policy")
	}
}

func TestCommandResourceRequirements(t *testing.T) {
	h := New(Deps{})
	h.RegisterSkills([]string{"Help"}, nil)
	h.RegisterLocalInfo("mcp", "", func(context.Context, string) string { return "" })
	for _, tc := range []struct {
		input           string
		exclusive, role bool
	}{
		{"/help", false, false},
		{"$help", true, true},
		{"/compact", true, true},
		{"/mode plan", true, false},
		{"/mcp", false, false},
		{"/mcp --if-match=1 login docs", false, false},
		{"/mcp --if-match=1 enable docs", true, false},
		{"/mcp disable docs", true, false},
	} {
		cmd := h.Parse(tc.input)
		if !cmd.Registered() || cmd.RequiresExclusiveAccess() != tc.exclusive || cmd.NeedsRoleHistory() != tc.role {
			t.Errorf("%s: known=%v exclusive=%v role=%v", tc.input, cmd.Registered(), cmd.RequiresExclusiveAccess(), cmd.NeedsRoleHistory())
		}
	}
}

func TestParserExecuteHonorsCancellation(t *testing.T) {
	p := NewParser()
	p.RegisterInfo("test", "", func(context.Context, string) string {
		t.Fatal("handler ran after command context was cancelled")
		return ""
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if msg := commandText(t, ctx, p.Parse("/test")); msg != "Command cancelled: context canceled" {
		t.Fatalf("unexpected cancellation result: %q", msg)
	}
}

func TestParserCommands(t *testing.T) {
	p := NewParser()
	p.RegisterInfo("a", "", func(context.Context, string) string { return "" })
	p.replaceSkills([]string{"b"}, nil)
	names := p.Commands()
	want := []string{"$b", "/a"}
	if len(names) != len(want) {
		t.Fatalf("expected %d commands, got %d: %v", len(want), len(names), names)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("Commands()[%d] = %q, want %q (all: %v)", i, names[i], want[i], names)
		}
	}
}

func TestModelCommandDelegatesEvenWhenAlreadySelected(t *testing.T) {
	switched := ""
	p := New(Deps{
		CurrentModel: func() config.ModelConfig {
			return config.ModelConfig{Name: "flash", Provider: "glm", Model: "glm-5.3-flash"}
		},
		SelectableModels: func() ([]config.ModelConfig, string) {
			return []config.ModelConfig{{Name: "flash"}, {Name: "pro"}}, "flash"
		},
		SwitchModel: func(name string) error {
			switched = name
			return nil
		},
	})

	out := commandText(t, t.Context(), p.Parse("/model"))
	if !strings.Contains(out, "Available:\n  flash\n  pro\n") {
		t.Fatalf("model list = %q", out)
	}
	menu, ok := p.Menu(t.Context(), "/model")
	if !ok || len(menu.Items) != 2 || !menu.Items[0].Current || menu.Items[1].Current || menu.Items[1].Value != "/model pro" {
		t.Fatalf("model menu = %+v, %v", menu, ok)
	}
	out = commandText(t, protocol.WithCommandStatusDisplay(context.Background()), p.Parse("/model flash"))
	if switched != "flash" || out != "" {
		t.Fatalf("reselect active model: output=%q", out)
	}

	out = commandText(t, protocol.WithCommandStatusDisplay(context.Background()), p.Parse("/model pro"))
	if switched != "pro" || out != "" {
		t.Fatalf("switch model: output=%q switched=%q", out, switched)
	}
}

func TestModelMenuIncludesEffortActionsAndSwitchesTogether(t *testing.T) {
	models := []config.ModelConfig{
		{Name: "claude", Provider: "anthropic", Model: "claude-sonnet-4-6", ReasoningEffort: "high"},
		{Name: "plain", Provider: "custom", Model: "plain-chat"},
		{Name: "my model", Provider: "deepseek", Model: "deepseek-v4-flash", ReasoningEffort: ""},
	}
	activeIdx := 0
	var switched []string
	var efforts []string
	p := New(Deps{
		CurrentModel: func() config.ModelConfig { return models[activeIdx] },
		SelectableModels: func() ([]config.ModelConfig, string) {
			return models, models[activeIdx].Name
		},
		SwitchModel: func(name string) error {
			for i, m := range models {
				if m.Name == name {
					activeIdx = i
					switched = append(switched, name)
					return nil
				}
			}
			return fmt.Errorf("model %q not found", name)
		},
		SetReasoningEffort: func(effort string) error {
			models[activeIdx].ReasoningEffort = effort
			efforts = append(efforts, effort)
			return nil
		},
	})

	menu, ok := p.Menu(i18n.WithLanguage(t.Context(), i18n.Chinese), "/model")
	if !ok || len(menu.Items) != 3 {
		t.Fatalf("model menu = %+v, %v", menu, ok)
	}
	if len(menu.Items[0].Actions) < 4 {
		t.Fatalf("reasoning-capable model missing effort actions: %+v", menu.Items[0].Actions)
	}
	foundHigh := false
	for _, act := range menu.Items[0].Actions {
		if act.Value == "/model claude high" && act.Label == "高" && act.Current {
			foundHigh = true
		}
	}
	if !foundHigh {
		t.Fatalf("active effort action not marked current: %+v", menu.Items[0].Actions)
	}
	if len(menu.Items[1].Actions) != 0 {
		t.Fatalf("auto-only model should not expose effort actions: %+v", menu.Items[1].Actions)
	}
	if len(menu.Items[2].Actions) < 2 || !menu.Items[2].Actions[0].Current || menu.Items[2].Actions[0].Label != "自动" {
		t.Fatalf("default effort should select Auto: %+v", menu.Items[2].Actions)
	}

	// Invalid effort must fail before mutating the active model.
	out := commandText(t, t.Context(), p.Parse("/model my model extreme"))
	if !strings.HasPrefix(out, "Usage: /model my model [") || len(switched) != 0 {
		t.Fatalf("invalid effort mutated state: out=%q switched=%v", out, switched)
	}

	// Valid model with spaces + effort switches both together.
	out = commandText(t, t.Context(), p.Parse("/model my model high"))
	if !strings.Contains(out, "deepseek/deepseek-v4-flash") || !strings.Contains(out, "Effort: high") {
		t.Fatalf("combined switch output = %q", out)
	}
	if len(switched) != 1 || switched[0] != "my model" || len(efforts) != 1 || efforts[0] != "high" {
		t.Fatalf("switched=%v efforts=%v", switched, efforts)
	}
}

func TestReasoningEffortCommand(t *testing.T) {
	current := ""
	p := New(Deps{
		CurrentModel: func() config.ModelConfig {
			return config.ModelConfig{Provider: "deepseek", Model: "deepseek-v4-flash", ReasoningEffort: current}
		},
		SetReasoningEffort: func(effort string) error {
			current = effort
			return nil
		},
	})

	out := commandText(t, protocol.WithCommandStatusDisplay(context.Background()), p.Parse("/effort high"))
	if out != "" || current != "high" {
		t.Fatalf("set effort: output=%q current=%q", out, current)
	}
	out = commandText(t, protocol.WithCommandStatusDisplay(context.Background()), p.Parse("/effort auto"))
	if out != "" || current != "" {
		t.Fatalf("reset effort: output=%q current=%q", out, current)
	}
	out = commandText(t, protocol.WithCommandStatusDisplay(context.Background()), p.Parse("/effort"))
	if out != "Effort: Auto" {
		t.Fatalf("query effort: output=%q", out)
	}
	out = commandText(t, protocol.WithCommandStatusDisplay(context.Background()), p.Parse("/effort extreme"))
	if !strings.HasPrefix(out, "Usage: /effort") || current != "" {
		t.Fatalf("invalid effort: output=%q current=%q", out, current)
	}
}

func TestAbsolutePathFallsThroughCommandRouting(t *testing.T) {
	p := NewParser()
	for _, input := range []string{"/tmp", "/tmp/example.py", "/tmp/path with spaces/file", "/不存在 查一下", "/clear", "/help/file"} {
		if result, err := p.Parse(input).Execute(t.Context()); err != nil || result.Action != protocol.CommandIgnored {
			t.Errorf("path handled as command: %q", input)
		}
	}
}

func TestCommandAdmissionFollowsRegistrationAndExactSubcommand(t *testing.T) {
	p := NewParser()
	reply := func(context.Context, string) string { return "" }
	for _, name := range []string{" WorkTree ", "model", "goal", "a2a", "custom"} {
		p.RegisterInfo(name, "", reply)
	}
	p.RegisterLocalInfo("help", "", reply)
	p.replaceSkills([]string{"Model"}, func(string, string) (protocol.CommandResult, error) { return Handled("") })
	for _, tc := range []struct {
		input                           string
		registered, local, writer, save bool
	}{
		{"/worktree diff example", true, true, false, false},
		{"/WORKTREE verify example", true, true, false, false},
		{"/worktree DIFF example", true, false, true, false},
		{"/worktree apply example", true, false, true, false},
		{"/worktree list --all", true, false, false, false},
		{"/a2a enable writer", true, true, false, false},
		{"/goal", true, true, false, false},
		{"/goal pause", true, false, true, false},
		{"/model", true, false, false, false},
		{"/model next", true, false, true, false},
		{"$model", true, false, true, true},
		{"/help", true, true, false, false},
		{"/custom", true, false, true, true},
		{"$unregistered", false, false, false, false},
		{"/sessions", false, false, true, false},
		{"/worktree/path", false, false, true, false},
		{"ordinary input", false, false, true, false},
	} {
		cmd := p.Parse(tc.input)
		if cmd.Registered() != tc.registered || cmd.Local() != tc.local ||
			p.SubmissionNeedsWriter(tc.input) != tc.writer || cmd.SavesHistory() != tc.save ||
			p.IsSlashCommand(tc.input) != (tc.registered && strings.HasPrefix(tc.input, "/")) {
			t.Errorf("%s: registered=%v local=%v writer=%v save=%v slash=%v", tc.input,
				cmd.Registered(), cmd.Local(), p.SubmissionNeedsWriter(tc.input), cmd.SavesHistory(), p.IsSlashCommand(tc.input))
		}
	}
}

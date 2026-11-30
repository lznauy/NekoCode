package core

import (
	"context"
	"strings"
	"testing"

	"nekocode/bot/policy"
	"nekocode/bot/policy/builtin"
	"nekocode/bot/policy/contract"
	"nekocode/protocol"
)

func TestHooksCommandReadsCurrentRegistrations(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	menu, ok := b.CommandMenu(t.Context(), "/hooks")
	if !ok || len(menu.Items) != len(contract.Points())+1 || !strings.Contains(menu.Title, "已注册 2 · 激活 2") {
		t.Fatalf("default menu = %+v", menu)
	}
	execute := func(input string) string {
		t.Helper()
		text, result := b.ExecuteLocalCommand(t.Context(), input)
		if result != protocol.LocalCommandExecuted {
			t.Fatalf("%q is not a local command", input)
		}
		return text
	}
	for _, item := range menu.Items {
		detail, ok := b.CommandMenu(t.Context(), item.Value)
		if item.Submit || !ok || detail.BrowseRoot != "/hooks" || execute(item.Value) == "" {
			t.Fatalf("unusable menu item %+v", item)
		}
	}
	if text := execute("/hooks active"); !strings.Contains(text, builtin.ReadBeforeWrite) || !strings.Contains(text, "garbled_circuit_breaker") {
		t.Fatal(text)
	}
	if text := execute("/hooks FileChanged"); !strings.Contains(text, "尚未注册") {
		t.Fatal(text)
	}
	if text := execute("/hooks unknown"); !strings.Contains(text, "用法") {
		t.Fatal(text)
	}
	started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	if err := b.policy.Register(policy.Hook{Name: "once", Point: policy.SessionStart, Run: func(context.Context, policy.State) (*policy.Result, error) {
		close(started)
		<-release
		return nil, nil
	}}); err != nil {
		t.Fatal(err)
	}
	go func() { defer close(done); b.policy.StartRun(t.Context(), "hello") }()
	<-started
	during := execute("/hooks SessionStart")
	close(release)
	<-done
	if !strings.Contains(during, "执行中") || !strings.Contains(execute("/hooks sessionstart"), "本作用域已执行") || strings.Contains(execute("/hooks active"), "once") {
		t.Fatalf("incorrect once state: %s", during)
	}
	if summary := execute("/hooks"); !strings.Contains(summary, "已注册 3 · 激活 2") || !strings.Contains(summary, "PostToolUseFailure") {
		t.Fatal(summary)
	}
	b.policy.SetSessionID("next")
	if !strings.Contains(execute("/hooks active"), "once") {
		t.Fatal("one-shot hook did not reactivate for new session")
	}
}

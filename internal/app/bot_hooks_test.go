package app

import (
	"context"
	"strings"
	"testing"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/agent/policy/builtin"
	"nekocode/agent/policy/contract"
	"nekocode/internal/i18n"
	"nekocode/protocol"
	"nekocode/provider/types"
)

func TestHooksCommandReadsCurrentRegistrations(t *testing.T) {
	t.Chdir(t.TempDir())
	b := newPersistTestBot(t)
	menu, ok := b.CommandMenu(t.Context(), "/hooks")
	if !ok || len(menu.Items) != len(contract.Points())+1 || !strings.Contains(menu.Title, "已注册 2 · 激活 2") {
		t.Fatalf("default menu = %+v", menu)
	}
	english := i18n.WithLanguage(t.Context(), i18n.English)
	translated, ok := b.CommandMenu(english, "/hooks")
	if !ok || !strings.Contains(translated.Title, "2 registered · 2 active") || !strings.Contains(translated.Items[1].Description, "First run in the session") {
		t.Fatalf("English hooks menu = %+v", translated)
	}
	detail, ok := b.CommandMenu(english, "/hooks SessionStart")
	if !ok || detail.Title != "SessionStart · First run in the session" {
		t.Fatalf("English hook detail = %+v", detail)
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

func TestCompactionPolicyAndHostUseSameAttempt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, end := range []protocol.CompactionStatus{protocol.CompactionCompleted, protocol.CompactionFailed} {
		t.Run(string(end), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			b := &Bot{cwd: t.TempDir()}
			b.initSessionState(ctxmgr.Config{Summarizer: func([]types.Message, string) (string, error) {
				if end == protocol.CompactionFailed {
					cancel()
				}
				return "<summary>Previous work.</summary>", nil
			}})
			// The active policy and host are bound after creating the manager.
			b.policy = policy.New()
			var phases []string
			for _, point := range []policy.HookPoint{policy.PreCompact, policy.PostCompact} {
				err := b.policy.Register(policy.Hook{Name: string(point), Point: point, Run: func(ctx context.Context, s policy.State) (*policy.Result, error) {
					if ctx.Err() != nil {
						t.Errorf("policy skipped cleanup after cancellation: %v", ctx.Err())
					}
					phases = append(phases, string(point)+" "+s.Facts().Tool.Args["status"].(string))
					return nil, nil
				}})
				if err != nil {
					t.Fatal(err)
				}
			}
			host := &subagentDemoHost{}
			if err := b.operations.acquire(ctx, foregroundOperation); err != nil {
				t.Fatal(err)
			}
			defer b.operations.release()
			b.operations.bindHost(ctx, host)
			m := b.sessions.ctxMgr
			for range 8 {
				m.Add("user", "question")
				m.Add("assistant", "answer")
			}
			applied, err := m.Summarize(ctx)
			if applied != (end == protocol.CompactionCompleted) || (err != nil) != (end == protocol.CompactionFailed) {
				t.Fatalf("applied=%v err=%v", applied, err)
			}
			if len(phases) != 2 || phases[0] != "pre_compact started" || phases[1] != "post_compact "+string(end) {
				t.Fatalf("policy phases: %v", phases)
			}
			if len(host.events) != 2 {
				t.Fatalf("host events: %v", host.events)
			}
			start, finish := host.events[0].Compaction, host.events[1].Compaction
			if start == nil || finish == nil || start.Status != protocol.CompactionStarted || finish.Status != end || start.ID == "" || start.ID != finish.ID {
				t.Fatalf("host start=%+v finish=%+v", start, finish)
			}
		})
	}
}

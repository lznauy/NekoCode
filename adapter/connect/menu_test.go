package connect

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nekocode/internal/testutil"
	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

type menuRuntime struct{}

func TestOrdinaryInputStaysInReceivingSession(t *testing.T) {
	for _, text := range []string{"message", ""} {
		rt := &switchingInputRuntime{current: "first"}
		input := NewCommandMenus().HandleText(t.Context(), rt, "chat", text)
		_, start, err := input.PrepareInput(t.Context(), rt, text)
		if err != nil || start == nil {
			t.Fatalf("prepare %q: %v", text, err)
		}
		rt.current = "second"
		if _, err := start(controlruntime.Input{Text: text}); err == nil {
			t.Fatalf("input %q followed the session switch", text)
		}
	}
}

type switchingInputRuntime struct {
	menuRuntime
	current string
}

func (r *switchingInputRuntime) CurrentSessionID() string { return r.current }
func (r *switchingInputRuntime) StartConnectorRun(_ context.Context, session string, _ controlruntime.Input) (controlruntime.RunID, error) {
	if session != r.current {
		return "", errors.New("session changed")
	}
	return "run", nil
}

func TestPreparedInputHonorsCancellationBeforeAdmission(t *testing.T) {
	rt := controlruntime.New(controlruntime.RunnerFunc(func(context.Context, string, controlruntime.RunHost) (string, error) {
		return "", nil
	}), controlruntime.ServiceGroups{})
	defer testutil.Cleanup(t, rt.Close)
	ctx, cancel := context.WithCancel(t.Context())
	_, start, err := (MenuResult{session: rt.CurrentSessionID()}).PrepareInput(ctx, rt, "draft")
	cancel()
	if err != nil || start == nil {
		t.Fatalf("prepare: %v", err)
	}
	if id, err := start(controlruntime.Input{Text: "draft"}); !errors.Is(err, context.Canceled) || id != "" {
		t.Fatalf("cancelled admission returned id %q, err %v", id, err)
	}
}

type staticMenuRuntime struct {
	menuRuntime
	menu protocol.CommandMenu
}

func (r staticMenuRuntime) CommandMenuIfCurrent(context.Context, string, string) (protocol.CommandMenu, bool) {
	return r.menu, true
}

func openTestMenu(t *testing.T, m *CommandMenus, scope string, menu protocol.CommandMenu) *MenuPrompt {
	t.Helper()
	return m.HandleText(t.Context(), staticMenuRuntime{menu: menu}, scope, "/").Prompt
}

func TestInlineMenuActionsShareRowAndSubmitTheirOwnCommand(t *testing.T) {
	menus := NewCommandMenus()
	prompt := openTestMenu(t, menus, "chat", protocol.CommandMenu{Items: []protocol.CommandMenuItem{
		{Label: "reviewer", Tag: "已启用", Actions: []protocol.CommandMenuAction{{Label: "检查", Value: "/a2a check reviewer"}, {Label: "停用", Value: "/a2a disable reviewer"}}},
		{Label: "writer", Tag: "已停用", Actions: []protocol.CommandMenuAction{{Label: "启用", Value: "/a2a enable writer"}}},
	}})
	rows := prompt.Rows()
	if len(rows) != 2 || len(rows[0]) != 2 || len(rows[1]) != 1 ||
		!strings.Contains(FormatMenu(prompt), "1. 检查 · reviewer · 已启用    2. 停用\n\n3. 启用 · writer · 已停用") {
		t.Fatalf("rows: %s", FormatMenu(prompt))
	}
	if result := menus.Select(t.Context(), menuRuntime{}, "other", rows[0][1].Token); result.Command != "" {
		t.Fatal("another chat selected an action")
	}
	if result := menus.HandleText(t.Context(), menuRuntime{}, "chat", "2"); result.Command != "/a2a disable reviewer" {
		t.Fatalf("number selected %+v", result)
	}
	if result := menus.Select(t.Context(), menuRuntime{}, "chat", rows[0][0].Token); result.Command != "" {
		t.Fatal("menu remained active after submission")
	}
}

func (menuRuntime) StartConnectorRun(context.Context, string, controlruntime.Input) (controlruntime.RunID, error) {
	return "", nil
}
func (menuRuntime) CurrentSessionID() string                              { return "session" }
func (menuRuntime) CancelRun(context.Context, controlruntime.RunID) error { return nil }
func (menuRuntime) DecideApproval(context.Context, string, controlruntime.ApprovalDecision) error {
	return nil
}
func (menuRuntime) AnswerQuestion(context.Context, string, protocol.QuestionReply) error { return nil }
func (menuRuntime) Events(context.Context, controlruntime.EventFilter) (<-chan controlruntime.Event, error) {
	return make(chan controlruntime.Event), nil
}
func (menuRuntime) ReportConnectorStatus(controlruntime.ConnectorStatusPayload) {}
func (menuRuntime) ExecuteInteractiveCommandIfCurrent(context.Context, string, string) (string, controlruntime.LocalCommandResult, error) {
	return "", controlruntime.LocalCommandNotCommand, nil
}
func (menuRuntime) CommandMenuIfCurrent(_ context.Context, _, input string) (protocol.CommandMenu, bool) {
	switch input {
	case "/":
		return protocol.CommandMenu{Title: "Commands", Items: []protocol.CommandMenuItem{
			{Value: "/model", Label: "/model"},
			{Value: "/new", Label: "/new", Submit: true},
		}}, true
	case "/model":
		return protocol.CommandMenu{Title: "Models", Items: []protocol.CommandMenuItem{
			{Value: "/model fast", Label: "fast", Submit: true},
		}}, true
	default:
		return protocol.CommandMenu{}, false
	}
}

func TestCommandMenusResolveNestedAndNumericChoices(t *testing.T) {
	menus := NewCommandMenus()
	rt := menuRuntime{}
	root := menus.HandleText(context.Background(), rt, "chat-1", "/help")
	if root.Prompt == nil || len(root.Prompt.Choices) != 2 {
		t.Fatalf("root = %+v", root)
	}
	if invalid := menus.HandleText(context.Background(), rt, "chat-1", "99"); !invalid.Handled || invalid.Message == "" {
		t.Fatalf("invalid numeric selection = %+v", invalid)
	}

	nested := menus.Select(context.Background(), rt, "chat-1", root.Prompt.Choices[0].Token)
	if nested.Prompt == nil || nested.Prompt.Title != "Models" {
		t.Fatalf("nested = %+v", nested)
	}

	selected := menus.HandleText(context.Background(), rt, "chat-1", "1")
	if selected.Command != "/model fast" {
		t.Fatalf("numeric selection = %+v", selected)
	}
	replayed := menus.Select(context.Background(), rt, "chat-1", nested.Prompt.Choices[0].Token)
	if replayed.Message == "" || replayed.Command != "" {
		t.Fatalf("consumed command token replay = %+v", replayed)
	}
}

func TestCommandMenusRejectCrossConversationToken(t *testing.T) {
	menus := NewCommandMenus()
	root := menus.HandleText(context.Background(), menuRuntime{}, "chat-1", "/")
	got := menus.Select(context.Background(), menuRuntime{}, "chat-2", root.Prompt.Choices[1].Token)
	if got.Message == "" || !got.Handled {
		t.Fatalf("cross-conversation selection = %+v", got)
	}
}

func TestConnectorCommandMenusExposeOnlyRealFiniteActions(t *testing.T) {
	tests := []struct {
		platform string
		actions  []struct {
			name   string
			submit bool
		}
	}{
		{platform: "telegram", actions: []struct {
			name   string
			submit bool
		}{{"connect", true}, {"add", false}, {"token", false}, {"profiles", true}, {"list", true}, {"use", false}, {"pair", false}, {"unpair", false}, {"remove", false}, {"delete", false}, {"reset", true}, {"status", true}, {"disconnect", true}, {"stop", true}}},
		{platform: "feishu", actions: []struct {
			name   string
			submit bool
		}{{"connect", true}, {"add", false}, {"pair", true}, {"unpair", true}, {"reset", true}, {"status", true}, {"disconnect", true}, {"stop", true}}},
		{platform: "wecom", actions: []struct {
			name   string
			submit bool
		}{{"connect", true}, {"add", false}, {"pair", true}, {"unpair", true}, {"reset", true}, {"start", true}, {"status", true}, {"disconnect", true}, {"stop", true}}},
		{platform: "qqbot", actions: []struct {
			name   string
			submit bool
		}{{"add", false}, {"reset", true}, {"sandbox", false}, {"start", true}, {"stop", true}, {"disconnect", true}, {"status", true}}},
	}
	for _, test := range tests {
		t.Run(test.platform, func(t *testing.T) {
			menu, ok := ConnectorCommandMenu(test.platform, nil, []string{"personal"})
			if !ok || len(menu.Items) != len(test.actions) {
				t.Fatalf("menu = %+v, ok=%v", menu, ok)
			}
			for i, want := range test.actions {
				item := menu.Items[i]
				if item.Label != want.name || item.Value != "/im connect "+test.platform+" "+want.name || item.Submit != want.submit {
					t.Errorf("item %d = %+v, want %s submit=%v", i, item, want.name, want.submit)
				}
			}
		})
	}
}

func TestConnectorCommandMenusResolveProfilesAndSandbox(t *testing.T) {
	for _, action := range []string{"use", "pair", "unpair", "remove", "delete"} {
		menu, ok := ConnectorCommandMenu("telegram", []string{action}, []string{"work", "personal"})
		if !ok || len(menu.Items) != 2 {
			t.Fatalf("%s menu = %+v, ok=%v", action, menu, ok)
		}
		for i, name := range []string{"personal", "work"} {
			item := menu.Items[i]
			if item.Value != "/im connect telegram "+action+" "+name || item.Label != name || !item.Submit {
				t.Errorf("%s item %d = %+v", action, i, item)
			}
		}
	}
	menu, ok := ConnectorCommandMenu("telegram", []string{"use"}, nil)
	if !ok || len(menu.Items) != 0 || menu.Empty == "" {
		t.Fatalf("empty profile menu = %+v, ok=%v", menu, ok)
	}
	menu, ok = ConnectorCommandMenu("qqbot", []string{"sandbox"}, nil)
	if !ok || len(menu.Items) != 2 || menu.Items[0].Value != "/im connect qqbot sandbox on" || menu.Items[1].Value != "/im connect qqbot sandbox off" || !menu.Items[0].Submit || !menu.Items[1].Submit {
		t.Fatalf("sandbox menu = %+v, ok=%v", menu, ok)
	}
}

func TestConnectorCommandMenusDoNotCaptureDirectArguments(t *testing.T) {
	for _, args := range [][]string{{"add"}, {"status"}, {"add", "123:secret"}, {"token", "personal", "123:secret"}, {"use", "personal"}} {
		if menu, ok := ConnectorCommandMenu("telegram", args, []string{"personal"}); ok {
			t.Fatalf("direct args %q returned menu %+v", args, menu)
		}
	}
}

func TestFormatMenuIncludesDescriptionsAndFallbackHint(t *testing.T) {
	text := FormatMenu(&MenuPrompt{Title: "Models", Choices: []MenuChoice{{Label: "fast", Description: "low latency"}}})
	if text != "Models\n\n1. fast — low latency\n\n回复序号进行选择。" {
		t.Fatalf("FormatMenu() = %q", text)
	}
}

func TestCommandMenusPaginateLargeRemoteMenus(t *testing.T) {
	menus := NewCommandMenus()
	items := make([]protocol.CommandMenuItem, 10)
	for i := range items {
		items[i] = protocol.CommandMenuItem{Value: "/pick " + string(rune('a'+i)), Label: string(rune('A' + i)), Submit: true}
	}
	first := openTestMenu(t, menus, "chat-1", protocol.CommandMenu{Title: "Choices", Items: items})
	if len(first.Choices) != menuPageSize+1 || first.Choices[len(first.Choices)-1].Label != "Next →" {
		t.Fatalf("first page = %+v", first)
	}
	second := menus.Select(context.Background(), menuRuntime{}, "chat-1", first.Choices[len(first.Choices)-1].Token)
	if second.Prompt == nil || second.Prompt.Title != "Choices · 2/2" {
		t.Fatalf("second page = %+v", second)
	}
	selected := menus.HandleText(context.Background(), menuRuntime{}, "chat-1", "1")
	if selected.Command != "/pick i" {
		t.Fatalf("second-page numeric selection = %+v", selected)
	}
}

func TestA2APaginationExpiresButtonsOnReplacedChatCards(t *testing.T) {
	items := make([]protocol.CommandMenuItem, menuPageSize+1)
	for i := range items {
		agent := "agent" + strconv.Itoa(i+1)
		items[i] = protocol.CommandMenuItem{Label: agent, Actions: []protocol.CommandMenuAction{
			{Label: "检查", Value: "/a2a check " + agent},
			{Label: "停用", Value: "/a2a disable " + agent},
		}}
	}
	menus := NewCommandMenus()
	rt := staticMenuRuntime{menu: protocol.CommandMenu{Title: "A2A", Items: items}}
	selectButton := func(choice MenuChoice) MenuResult {
		return menus.Select(t.Context(), rt, "chat", choice.Token)
	}
	first := menus.HandleText(t.Context(), rt, "chat", "/a2a").Prompt
	// A numeric reply opens the next page in a new chat message; the buttons
	// in the previous message can still be clicked.
	second := menus.HandleText(t.Context(), rt, "chat", strconv.Itoa(len(first.Choices))).Prompt
	if second == nil || !strings.Contains(second.Title, "2/2") {
		t.Fatalf("numeric pagination: %+v", second)
	}
	for _, old := range []MenuChoice{first.Choices[1], first.Choices[len(first.Choices)-1]} {
		if result := selectButton(old); !result.Handled || result.Message == "" || result.Prompt != nil || result.Command != "" {
			t.Fatalf("old %q button accepted after pagination: %+v", old.Label, result)
		}
	}
	back := selectButton(second.Choices[len(second.Choices)-1]).Prompt
	if back == nil || !strings.Contains(back.Title, "1/2") {
		t.Fatalf("back: %+v", back)
	}
	if result := selectButton(first.Choices[1]); result.Command != "" || result.Message == "" {
		t.Fatalf("revisiting a page reactivated an old message: %+v", result)
	}
	if result := menus.HandleText(t.Context(), rt, "chat", "2"); result.Command != "/a2a disable agent1" {
		t.Fatalf("current selection: %+v", result)
	}
}

func TestMenuTokensExpireAcrossReplacementClearAndConnectorRestart(t *testing.T) {
	rt := menuRuntime{}
	menus := NewCommandMenus()
	show := func(m *CommandMenus) string {
		return m.HandleText(t.Context(), rt, "room", "/").Prompt.Choices[1].Token
	}
	expired := func(m *CommandMenus, token string) {
		t.Helper()
		if got := m.Select(t.Context(), rt, "room", token); got.Command != "" || got.Message == "" {
			t.Fatalf("old menu still selects a command: %+v", got)
		}
	}
	first := show(menus)
	second := show(menus)
	expired(menus, first)
	if handled := menus.HandleText(t.Context(), rt, "room", "/stop"); handled.Handled {
		t.Fatalf("intercepted direct command: %+v", handled)
	}
	expired(menus, second)
	token := show(menus)
	menus.Clear()
	expired(menus, token)
	restarted := NewCommandMenus()
	current := show(restarted)
	expired(restarted, first)
	if got := restarted.Select(t.Context(), rt, "room", current); got.Command != "/new" {
		t.Fatalf("current selection: %+v", got)
	}
}

type delayedMenuRuntime struct {
	menuRuntime
	requested chan struct{}
	release   chan struct{}
	waitFor   string
}

func (r *delayedMenuRuntime) CommandMenuIfCurrent(ctx context.Context, id, input string) (protocol.CommandMenu, bool) {
	if input == "/model" || input == r.waitFor {
		close(r.requested)
		select {
		case <-r.release:
		case <-ctx.Done():
			return protocol.CommandMenu{}, false
		}
	}
	if input == "/a2a" {
		return protocol.CommandMenu{Title: "A2A", Items: []protocol.CommandMenuItem{{Value: "/a2a disable latest", Submit: true}}}, true
	}
	return r.menuRuntime.CommandMenuIfCurrent(ctx, id, input)
}

func TestOlderChatMenuQueriesCannotReplaceTheCurrentSelection(t *testing.T) {
	for _, openVia := range []string{"text", "callback"} {
		for _, change := range []string{"new menu", "clear", "direct command"} {
			t.Run(openVia+"/"+change, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				m := NewCommandMenus()
				rt := &delayedMenuRuntime{requested: make(chan struct{}), release: make(chan struct{})}
				start := func() MenuResult { return m.HandleText(ctx, rt, "chat", "/model") }
				if openVia == "callback" {
					previous := m.HandleText(ctx, rt, "chat", "/").Prompt
					start = func() MenuResult { return m.Select(ctx, rt, "chat", previous.Choices[0].Token) }
				}
				previous := make(chan MenuResult, 1)
				go func() { previous <- start() }()
				select {
				case <-rt.requested:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				switch change {
				case "new menu":
					if r := m.HandleText(ctx, rt, "chat", "/a2a"); r.Prompt == nil || r.Prompt.Title != "A2A" {
						t.Fatal(r)
					}
				case "clear":
					m.Clear()
				case "direct command":
					if r := m.HandleText(ctx, rt, "chat", "/stop"); r.Handled {
						t.Fatal(r)
					}
				}
				close(rt.release)
				select {
				case r := <-previous:
					if !r.Handled || r.Prompt != nil || r.Command != "" {
						t.Fatalf("late result: %+v", r)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				got := m.HandleText(ctx, rt, "chat", "1")
				if change == "new menu" {
					if got.Command != "/a2a disable latest" {
						t.Fatalf("new numeric menu lost: %+v", got)
					}
				} else if got.Handled || got.Command != "" {
					t.Fatalf("superseded numeric menu restored: %+v", got)
				}
			})
		}
	}
}

func TestMenuPageBoundsUseItemCount(t *testing.T) {
	m := NewCommandMenus()
	items := make([]protocol.CommandMenuItem, menuPageSize+1)
	first := openTestMenu(t, m, "chat", protocol.CommandMenu{Items: items})
	token := first.Choices[menuPageSize].Token
	id := strings.Split(token, ":")[1]
	for _, page := range []int{2, math.MaxInt/menuPageSize + 1, math.MaxInt} {
		if r := m.Select(t.Context(), menuRuntime{}, "chat", "cmdp:"+id+":"+strconv.Itoa(page)); r.Prompt != nil || r.Message == "" || !r.Handled {
			t.Fatalf("page %d: %+v", page, r)
		}
	}
	if r := m.Select(t.Context(), menuRuntime{}, "chat", token); r.Prompt == nil {
		t.Fatal("valid next page lost")
	}
}

func TestLaterMenuKeepsTypedCommandUnlessConnectorWasCleared(t *testing.T) {
	for _, disconnect := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		m := NewCommandMenus()
		rt := &delayedMenuRuntime{requested: make(chan struct{}), release: make(chan struct{}), waitFor: "/stop"}
		done := make(chan MenuResult, 1)
		go func() { done <- m.HandleText(ctx, rt, "chat", "/stop") }()
		select {
		case <-rt.requested:
		case <-ctx.Done():
			cancel()
			t.Fatal(ctx.Err())
		}
		if disconnect {
			m.Clear()
		}
		m.HandleText(ctx, rt, "chat", "/a2a")
		close(rt.release)
		got := <-done
		cancel()
		if got.Handled != disconnect || got.Prompt != nil || got.Command != "" {
			t.Fatalf("disconnect %t: %+v", disconnect, got)
		}
		if next := m.HandleText(t.Context(), rt, "chat", "1"); next.Command != "/a2a disable latest" {
			t.Fatalf("latest menu was lost: %+v", next)
		}
	}
}

func TestCommandMenuExpiresWhenAnotherClientSwitchesSession(t *testing.T) {
	for _, tc := range []struct{ menu, command string }{
		{"/mode", "/mode plan"},
		{"/a2a", "/a2a disable agent"},
	} {
		t.Run(tc.menu[1:], func(t *testing.T) {
			testMenuSessionSwitch(t, tc.menu, tc.command)
		})
	}
}

func testMenuSessionSwitch(t *testing.T, menu, command string) {
	var session atomic.Value
	var localCalls atomic.Int32
	commands := make(chan string, 1)
	session.Store("first")
	rt := controlruntime.New(controlruntime.RunnerFunc(func(context.Context, string, controlruntime.RunHost) (string, error) { return "", nil }), controlruntime.ServiceGroups{
		Sessions: controlruntime.SessionsServices{
			CurrentSessionID: func() string { return session.Load().(string) },
			ResumeSession:    func(id string) error { session.Store(id); return nil },
			ListSessions:     func() []controlruntime.SessionMeta { return nil },
			SessionMessages:  func() []controlruntime.DisplayMessage { return nil },
		},
		Commands: controlruntime.CommandsServices{
			ExecuteLocalCommand: func(context.Context, string) (string, controlruntime.LocalCommandResult) {
				localCalls.Add(1)
				return "", controlruntime.LocalCommandRequiresIdle
			},
			ExecuteCommand: func(_ context.Context, text string, _ controlruntime.RunHost) (controlruntime.CommandResult, error) {
				commands <- session.Load().(string) + " " + text
				return controlruntime.CommandResult{Action: controlruntime.CommandHandled}, nil
			},
			CommandMenu: func(_ context.Context, input string) (protocol.CommandMenu, bool) {
				if input != menu {
					return protocol.CommandMenu{}, false
				}
				return protocol.CommandMenu{Items: []protocol.CommandMenuItem{{Label: menu, Actions: []protocol.CommandMenuAction{{Label: command, Value: command}}}}}, true
			},
		},
	})
	defer testutil.Cleanup(t, rt.Close)
	for _, via := range []string{"button", "number"} {
		if err := rt.ResumeSession("first"); err != nil {
			t.Fatal(err)
		}
		menus := NewCommandMenus()
		opened := menus.HandleText(t.Context(), rt, "same chat", menu).Prompt
		if opened == nil {
			t.Fatal("menu did not open")
		}
		if err := rt.ResumeSession("second"); err != nil {
			t.Fatal(err)
		}
		var choice MenuResult
		if via == "button" {
			choice = menus.Select(t.Context(), rt, "same chat", opened.Choices[0].Token)
		} else {
			choice = menus.HandleText(t.Context(), rt, "same chat", "1")
		}
		if !choice.Handled || choice.Message == "" || choice.Command != "" || choice.Prompt != nil {
			t.Fatalf("%s accepted a menu from the previous session: %+v", via, choice)
		}
		typed := menus.HandleText(t.Context(), rt, "same chat", command)
		if typed.Handled {
			t.Fatalf("typed command was intercepted: %+v", typed)
		}
		if err := rt.ResumeSession("first"); err != nil {
			t.Fatal(err)
		}
		if _, start, err := typed.PrepareInput(t.Context(), rt, command); err == nil || start != nil || localCalls.Load() != 0 {
			t.Fatalf("typed command followed the session switch: local calls=%d, err=%v", localCalls.Load(), err)
		}
	}
	// A connector can receive the switch after the button has resolved,
	// or after probing the local path but before admitting the actual run.
	menus := NewCommandMenus()
	pick := func() MenuResult {
		t.Helper()
		if err := rt.ResumeSession("first"); err != nil {
			t.Fatal(err)
		}
		prompt := menus.HandleText(t.Context(), rt, "same chat", menu).Prompt
		choice := menus.Select(t.Context(), rt, "same chat", prompt.Choices[0].Token)
		if choice.Command != command {
			t.Fatal(choice)
		}
		return choice
	}
	choice := pick()
	if err := rt.ResumeSession("second"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := choice.Submit(t.Context(), rt, controlruntime.Input{}); err == nil || localCalls.Load() != 0 {
		t.Fatalf("local path admitted a stale choice: calls=%d err=%v", localCalls.Load(), err)
	}
	choice = pick()
	_, start, err := choice.PrepareCommand(t.Context(), rt, controlruntime.Input{})
	if err != nil || start == nil || localCalls.Load() != 1 {
		t.Fatalf("same-session admission: calls=%d err=%v", localCalls.Load(), err)
	}
	if err := rt.ResumeSession("second"); err != nil {
		t.Fatal(err)
	}
	if id, err := start(); err == nil || id != "" {
		t.Fatalf("foreground path admitted a stale choice: %q %v", id, err)
	}
	choice = pick()
	if _, local, err := choice.Submit(t.Context(), rt, controlruntime.Input{}); err != nil || local {
		t.Fatalf("same-session submission: local=%t err=%v", local, err)
	}
	select {
	case got := <-commands:
		if got != "first "+command {
			t.Fatal(got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("same-session command was never dispatched")
	}
}

func TestDisplayedMenuRetainsItsActionValues(t *testing.T) {
	menus := NewCommandMenus()
	actions := []protocol.CommandMenuAction{{Label: "检查 A", Value: "/a2a check A"}}
	first := openTestMenu(t, menus, "first", protocol.CommandMenu{Items: []protocol.CommandMenuItem{{Label: "A", Actions: actions}}})
	actions[0] = protocol.CommandMenuAction{Label: "检查 B", Value: "/a2a check B"}
	openTestMenu(t, menus, "second", protocol.CommandMenu{Items: []protocol.CommandMenuItem{{Label: "B", Actions: actions}}})
	choice := menus.Select(t.Context(), menuRuntime{}, "first", first.Choices[0].Token)
	if choice.Command != "/a2a check A" {
		t.Fatalf("first menu action changed to %q", choice.Command)
	}
}

func TestEmptyMenuDoesNotCaptureNumericInput(t *testing.T) {
	menus := NewCommandMenus()
	rt := staticMenuRuntime{menu: protocol.CommandMenu{Title: "Models", Empty: "No models"}}
	empty := menus.HandleText(t.Context(), rt, "chat", "/model")
	if empty.Prompt == nil || len(empty.Prompt.Choices) != 0 {
		t.Fatalf("expected empty menu: %+v", empty)
	}
	if reply := menus.HandleText(t.Context(), rt, "chat", "42"); reply.Handled {
		t.Fatalf("empty menu swallowed normal input: %+v", reply)
	}
}

func TestMenuDiscoveryDoesNotCaptureNumericInput(t *testing.T) {
	menus := NewCommandMenus()
	rt := &delayedMenuRuntime{requested: make(chan struct{}), release: make(chan struct{})}
	done := make(chan MenuResult, 1)
	go func() { done <- menus.HandleText(t.Context(), rt, "chat", "/model") }()
	<-rt.requested
	reply := menus.HandleText(t.Context(), rt, "chat", "42")
	close(rt.release)
	opened := <-done
	if reply.Handled || opened.Prompt == nil {
		t.Fatalf("input during discovery: %+v, finished menu: %+v", reply, opened)
	}
}

func TestInvalidNumberExpiresMenuFromPreviousSession(t *testing.T) {
	menus := NewCommandMenus()
	rt := &switchingInputRuntime{current: "old"}
	opened := menus.HandleText(t.Context(), rt, "chat", "/model")
	rt.current = "new"
	if reply := menus.HandleText(t.Context(), rt, "chat", "42"); !reply.Handled || !strings.Contains(reply.Message, "已失效") {
		t.Fatalf("stale menu still active: %+v", reply)
	}
	if reply := menus.HandleText(t.Context(), rt, "chat", "42"); reply.Handled {
		t.Fatalf("old menu kept intercepting new session input: %+v", reply)
	}
	if reply := menus.Select(t.Context(), rt, "chat", opened.Prompt.Choices[0].Token); reply.Command != "" {
		t.Fatalf("expired button submitted a command: %+v", reply)
	}
}

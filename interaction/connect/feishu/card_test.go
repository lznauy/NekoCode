package feishu

import (
	"context"
	"fmt"
	"nekocode/protocol"
	"strings"
	"testing"

	larkcallback "github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"

	"nekocode/interaction/connect"
	controlruntime "nekocode/runtime"
)

func cardButtons(card map[string]any) []any {
	elements := card["elements"].([]any)
	return elements[len(elements)-1].(map[string]any)["actions"].([]any)
}

func buttonDecision(t *testing.T, btn any) (id, decision string) {
	t.Helper()
	id, decision, err := decodeCardActionValue(btn.(map[string]any)["value"].(map[string]interface{}))
	if err != nil {
		t.Fatalf("button value decode: %v", err)
	}
	return id, decision
}

func TestApprovalCardThreeButtons(t *testing.T) {
	card := approvalCard(controlruntime.ApprovalView{
		Approval: (&controlruntime.ApprovalContext{Scope: controlruntime.ApprovalScopeProject}).WithDecisionOptions("shell"),
		ID:       "ap_1",
		ToolName: "shell",
		Args:     map[string]any{"command": "go test ./..."},
	})

	buttons := cardButtons(card)
	if len(buttons) != 3 {
		t.Fatalf("buttons = %d, want 3 without escalation", len(buttons))
	}
	wantTexts := []string{"仅本次允许", "始终允许", "拒绝"}
	wantDecisions := []string{connect.ActionOnce, connect.ActionAlways, connect.ActionReject}
	wantStyles := []string{"default", "primary", "danger"}
	for i, btn := range buttons {
		b := btn.(map[string]any)
		if got := b["text"].(map[string]any)["content"]; got != wantTexts[i] {
			t.Fatalf("button %d text = %v, want %q", i, got, wantTexts[i])
		}
		if b["type"] != wantStyles[i] {
			t.Fatalf("button %d style = %v, want %q", i, b["type"], wantStyles[i])
		}
		id, dec := buttonDecision(t, btn)
		if id != "ap_1" || dec != wantDecisions[i] {
			t.Fatalf("button %d value = %v/%v", i, id, dec)
		}
	}
}

func TestApprovalCardOnceScopeHidesPermanentOption(t *testing.T) {
	card := approvalCard(controlruntime.ApprovalView{
		ID:       "ap_2",
		ToolName: "shell",
		Approval: (&controlruntime.ApprovalContext{Scope: controlruntime.ApprovalScopeOnce}).WithDecisionOptions("shell"),
	})
	buttons := cardButtons(card)
	if len(buttons) != 2 {
		t.Fatalf("buttons = %d, want approve-once and reject", len(buttons))
	}
	id, dec := buttonDecision(t, buttons[1])
	if id != "ap_2" || dec != connect.ActionReject {
		t.Fatalf("reject value = %v/%v", id, dec)
	}
}

func TestResolvedCardVerdicts(t *testing.T) {
	p := controlruntime.ApprovalView{ID: "ap_1", ToolName: "edit", Args: map[string]any{"path": "a.go"}}
	cases := []struct {
		decision string
		title    string
		template string
	}{
		{connect.ActionOnce, "已允许本次: edit", "green"},
		{connect.ActionAlways, "已记住并允许: edit", "green"},
		{connect.ActionReject, "已拒绝: edit", "red"},
	}
	for _, tc := range cases {
		card := resolvedCard(p, tc.decision)
		header := card["header"].(map[string]any)
		if got := header["title"].(map[string]any)["content"]; got != tc.title {
			t.Fatalf("%s title = %v, want %q", tc.decision, got, tc.title)
		}
		if header["template"] != tc.template {
			t.Fatalf("%s template = %v", tc.decision, header["template"])
		}
		if elements := card["elements"].([]any); len(elements) != 1 {
			t.Fatalf("%s: resolved card should have no action block", tc.decision)
		}
	}
}

func TestApprovalSummaryVariants(t *testing.T) {
	withCmd := approvalSummary(controlruntime.ApprovalView{ToolName: "shell", Args: map[string]any{
		"command": "ls",
	}, Approval: (&controlruntime.ApprovalContext{
		Capabilities: []string{"net.outbound"}, Scope: controlruntime.ApprovalScopeOnce,
	}).WithDecisionOptions("shell")})
	if !containsAll(withCmd, "shell", "ls", "出站网络", "仅当前调用") {
		t.Fatalf("command summary = %q", withCmd)
	}
	withPath := approvalSummary(controlruntime.ApprovalView{ToolName: "edit", Args: map[string]any{"path": "a.go", "_preview": "diff..."}})
	if !containsAll(withPath, "edit", "a.go", "diff...") {
		t.Fatalf("path summary = %q", withPath)
	}
	bare := approvalSummary(controlruntime.ApprovalView{ToolName: "read"})
	if bare == "" {
		t.Fatal("bare summary should not be empty")
	}
}

func TestDecodeCardActionValue(t *testing.T) {
	if _, _, err := decodeCardActionValue(map[string]interface{}{"decision": connect.ActionOnce}); err == nil {
		t.Fatal("missing approval id should error")
	}
	if _, _, err := decodeCardActionValue(map[string]interface{}{"approval_id": "ap_1", "decision": "maybe"}); err == nil {
		t.Fatal("unknown decision should error")
	}
	if _, _, err := decodeCardActionValue(map[string]interface{}{"approval_id": 42, "decision": connect.ActionOnce}); err == nil {
		t.Fatal("non-string approval id should error")
	}
	// Legacy pre-protocol decision values must no longer decode.
	if _, _, err := decodeCardActionValue(map[string]interface{}{"approval_id": "ap_1", "decision": "approve"}); err == nil {
		t.Fatal("legacy decision value should error")
	}
	for _, dec := range []string{connect.ActionOnce, connect.ActionAlways, connect.ActionReject} {
		id, got, err := decodeCardActionValue(map[string]interface{}{"approval_id": "ap_1", "decision": dec})
		if err != nil || id != "ap_1" || got != dec {
			t.Fatalf("valid decode %q = %v, %v, %v", dec, id, got, err)
		}
	}
}

// --- handleCardAction dispatch ---

type stubRuntime struct {
	controlruntime.ConnectorRuntime
	approveID      string
	decision       controlruntime.ApprovalDecision
	approveErr     error
	duringDecision func()
	published      []controlruntime.Event
}

func (s *stubRuntime) DecideApproval(_ context.Context, approvalID string, decision controlruntime.ApprovalDecision) error {
	s.approveID = approvalID
	s.decision = decision
	if s.duringDecision != nil {
		s.duringDecision()
	}
	return s.approveErr
}

func TestResolvedApprovalReleasesCardAndRacingCallbackCanRender(t *testing.T) {
	rt := &stubRuntime{}
	c := pairedConnector(t, rt)
	sink := resultSink(c, &fakeSender{})
	request := func(id string) {
		t.Helper()
		view := controlruntime.ApprovalView{ID: id, ToolName: "read"}
		if err := sink.Post(t.Context(), connect.Intent{Kind: connect.IntentApproval, ID: id, Approval: &view}); err != nil {
			t.Fatal(err)
		}
	}
	resolve := func(id string) {
		t.Helper()
		if err := sink.Post(t.Context(), connect.Intent{Kind: connect.IntentApprovalResolved, ID: id}); err != nil {
			t.Fatal(err)
		}
		if _, ok := c.approvals.Load(id); ok {
			t.Error("resolved approval still cached", id)
		}
	}
	request("desktop")
	resolve("desktop")
	request("button")
	rt.duringDecision = func() { resolve("button") }
	resp, err := c.handleCardAction(t.Context(), cardEvent(cardActionValue("button", connect.ActionOnce), "ou_owner"))
	if err != nil || resp.Card == nil {
		t.Fatalf("successful button decision lost replacement card: %v, %v", resp, err)
	}
}

func (s *stubRuntime) Publish(ev controlruntime.Event) { s.published = append(s.published, ev) }

func cardEvent(value map[string]interface{}, operatorOpenID string) *larkcallback.CardActionTriggerEvent {
	ev := &larkcallback.CardActionTriggerEvent{
		Event: &larkcallback.CardActionTriggerRequest{
			Action: &larkcallback.CallBackAction{Value: value},
		},
	}
	if operatorOpenID != "" {
		ev.Event.Operator = &larkcallback.Operator{OpenID: operatorOpenID}
	}
	return ev
}

func pairedConnector(t *testing.T, rt controlruntime.ConnectorRuntime) *Connector {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	cfg := Config{AppID: "cli", AppSecret: "sec"}
	cfg.finishPairing("ou_owner", "oc_1")
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	return New(rt)
}

func TestHandleCardActionDecisions(t *testing.T) {
	cases := []struct {
		decision string
		want     controlruntime.ApprovalDecision
		toast    string
	}{
		{connect.ActionOnce, controlruntime.ApprovalDecision{Allowed: true}, "已允许本次"},
		{connect.ActionAlways, controlruntime.ApprovalDecision{Allowed: true, Remember: true}, "已记住并允许"},
		{connect.ActionReject, controlruntime.ApprovalDecision{}, "已拒绝"},
	}
	for _, tc := range cases {
		t.Run(tc.decision, func(t *testing.T) {
			rt := &stubRuntime{}
			c := pairedConnector(t, rt)
			c.approvals.Store("ap_1", controlruntime.ApprovalView{ID: "ap_1", ToolName: "shell"})

			resp, err := c.handleCardAction(context.Background(), cardEvent(cardActionValue("ap_1", tc.decision), "ou_owner"))
			if err != nil {
				t.Fatal(err)
			}
			if rt.approveID != "ap_1" || rt.decision != tc.want {
				t.Fatalf("Approve(%q, %+v), want %+v", rt.approveID, rt.decision, tc.want)
			}
			if resp.Toast == nil || resp.Toast.Content != tc.toast || resp.Toast.Type != "success" {
				t.Fatalf("toast = %+v, want %q", resp.Toast, tc.toast)
			}
			if resp.Card == nil {
				t.Fatal("expected resolved card update")
			}
			header := resp.Card.Data.(map[string]any)["header"].(map[string]any)
			if title := header["title"].(map[string]any)["content"]; title != tc.toast+": shell" {
				t.Fatalf("resolved title = %v", title)
			}
			if _, ok := c.approvals.Load("ap_1"); ok {
				t.Fatal("approval should be removed from the in-flight map")
			}
		})
	}
}

func TestHandleCardActionRejectWithoutStoredView(t *testing.T) {
	rt := &stubRuntime{}
	c := pairedConnector(t, rt)
	resp, err := c.handleCardAction(context.Background(), cardEvent(cardActionValue("ap_2", connect.ActionReject), "ou_owner"))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Toast.Content != "已拒绝" {
		t.Fatalf("toast = %+v", resp.Toast)
	}
	if resp.Card != nil {
		t.Fatal("no stored view → no card update")
	}
}

func TestHandleCardActionAlreadyResolved(t *testing.T) {
	rt := &stubRuntime{approveErr: fmt.Errorf("runtime: approval ap_1 already resolved")}
	c := pairedConnector(t, rt)
	resp, err := c.handleCardAction(context.Background(), cardEvent(cardActionValue("ap_1", connect.ActionOnce), "ou_owner"))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Toast.Type != "info" || resp.Toast.Content != "该审批已处理" {
		t.Fatalf("toast = %+v", resp.Toast)
	}
}

func TestHandleCardActionRejectsBadValueAndNonOwner(t *testing.T) {
	rt := &stubRuntime{}
	c := pairedConnector(t, rt)

	// Bad value: no approval id.
	resp, err := c.handleCardAction(context.Background(), cardEvent(map[string]interface{}{"decision": connect.ActionOnce}, "ou_owner"))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Toast.Type != "error" || rt.approveID != "" {
		t.Fatalf("bad value: toast=%+v approveID=%q", resp.Toast, rt.approveID)
	}

	// Non-owner operator must not reach the runtime.
	resp, err = c.handleCardAction(context.Background(), cardEvent(cardActionValue("ap_1", connect.ActionOnce), "ou_stranger"))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Toast.Type != "error" || rt.approveID != "" {
		t.Fatalf("non-owner: toast=%+v approveID=%q", resp.Toast, rt.approveID)
	}
}

func TestHandleCardActionRejectsMissingOperatorOrConfig(t *testing.T) {
	t.Run("missing operator", func(t *testing.T) {
		rt := &stubRuntime{}
		c := pairedConnector(t, rt)

		resp, err := c.handleCardAction(
			context.Background(),
			cardEvent(cardActionValue("ap_1", connect.ActionOnce), ""),
		)
		if err != nil {
			t.Fatal(err)
		}
		if resp.Toast.Type != "error" || rt.approveID != "" {
			t.Fatalf("missing operator: toast=%+v approveID=%q", resp.Toast, rt.approveID)
		}
	})

	t.Run("missing config", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		rt := &stubRuntime{}
		c := New(rt)

		resp, err := c.handleCardAction(
			context.Background(),
			cardEvent(cardActionValue("ap_1", connect.ActionOnce), "ou_owner"),
		)
		if err != nil {
			t.Fatal(err)
		}
		if resp.Toast.Type != "error" || rt.approveID != "" {
			t.Fatalf("missing config: toast=%+v approveID=%q", resp.Toast, rt.approveID)
		}
	})
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}

type actionMenuRuntime struct {
	stubRuntime
	submitted controlruntime.Input
}

func (*actionMenuRuntime) CommandMenuIfCurrent(context.Context, string, string) (protocol.CommandMenu, bool) {
	return protocol.CommandMenu{Items: []protocol.CommandMenuItem{{Label: "work", Actions: []protocol.CommandMenuAction{{Label: "停用", Value: "/a2a disable work"}}}}}, true
}
func (*actionMenuRuntime) CurrentSessionID() string { return "session" }
func (*actionMenuRuntime) ExecuteInteractiveCommandIfCurrent(context.Context, string, string) (string, controlruntime.LocalCommandResult, error) {
	return "", controlruntime.LocalCommandNotCommand, nil
}
func (r *actionMenuRuntime) StartConnectorRun(_ context.Context, _ string, input controlruntime.Input) (controlruntime.RunID, error) {
	r.submitted = input
	return "run", nil
}

func TestCommandCardUsesOpeningChatAndSender(t *testing.T) {
	rt := &actionMenuRuntime{}
	c := pairedConnector(t, rt)
	prompt := c.menus.HandleText(t.Context(), rt, "oc_1\x00ou_owner", "/a2a").Prompt
	ev := cardEvent(map[string]any{valueKeyCommand: prompt.Choices[0].Token}, "ou_owner")
	for _, chat := range []string{"", "oc_other", "oc_1"} {
		ev.Event.Context = &larkcallback.Context{OpenChatID: chat}
		if _, err := c.handleCardAction(t.Context(), ev); err != nil {
			t.Fatal(err)
		}
		if chat != "oc_1" && rt.submitted.Text != "" {
			t.Fatalf("unexpected command in %s", chat)
		}
	}
	if rt.submitted.Text != "/a2a disable work" || rt.submitted.Source.ID != "oc_1" || rt.submitted.Sender.ID != "ou_owner" {
		t.Fatalf("submitted %+v", rt.submitted)
	}
}

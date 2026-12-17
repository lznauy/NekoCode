package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"nekocode/protocol"
	controlruntime "nekocode/runtime"
)

type switchingCommandRuntime struct {
	photoStubRuntime
	current, switchDuring string
}

func (r *switchingCommandRuntime) CurrentSessionID() string { return r.current }

func (r *switchingCommandRuntime) CommandMenuIfCurrent(ctx context.Context, id, text string) (protocol.CommandMenu, bool) {
	if r.switchDuring == "lookup" {
		r.current = "second"
	}
	return r.photoStubRuntime.CommandMenuIfCurrent(ctx, id, text)
}

func (r *switchingCommandRuntime) ExecuteInteractiveCommandIfCurrent(ctx context.Context, id, text string) (string, controlruntime.LocalCommandResult, error) {
	if id != r.current {
		return "", controlruntime.LocalCommandNotCommand, errors.New("session changed")
	}
	if r.switchDuring == "admission" {
		r.current = "second"
	}
	return "", controlruntime.LocalCommandRequiresIdle, nil
}

func (r *switchingCommandRuntime) StartConnectorRun(ctx context.Context, id string, in controlruntime.Input) (controlruntime.RunID, error) {
	if id != r.current {
		return "", errors.New("session changed")
	}
	return r.photoStubRuntime.StartConnectorRun(ctx, id, in)
}

func TestTypedA2ACommandKeepsSessionFromReceipt(t *testing.T) {
	const command = "/a2a status task-ref"
	profile := &BotProfile{Name: "test", Owner: &Device{UserID: 1, ChatID: 42}}
	update := Update{Message: &Message{Text: command, From: &User{ID: 1}, Chat: Chat{ID: 42}}}
	for _, change := range []string{"lookup", "admission", "none"} {
		t.Run(change, func(t *testing.T) {
			var replies atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				var body struct{ Text string }
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.Text == "" {
					t.Errorf("empty reply or invalid JSON: %v", err)
				}
				replies.Add(1)
				_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
			}))
			defer server.Close()
			client := newAPIClient("token")
			client.base = server.URL
			rt := &switchingCommandRuntime{current: "first", switchDuring: change}
			New(rt).handleUpdate(t.Context(), client, profile, update)
			if change == "none" {
				if len(rt.started) != 1 || rt.started[0].Text != command || rt.started[0].Source.ID != "42" || rt.started[0].Sender.ID != "1" {
					t.Fatalf("same-session input: %+v", rt.started)
				}
			} else if len(rt.started) != 0 || replies.Load() != 1 {
				t.Fatalf("switch during %s: current=%s started=%+v replies=%d", change, rt.current, rt.started, replies.Load())
			}
		})
	}
}

func TestAddressedGroupCommandUsesTheReceivingBotAndSession(t *testing.T) {
	profile := &BotProfile{Name: "test", BotUsername: "NekoCode_bot", Owner: &Device{UserID: 1, ChatID: -42}}
	for _, tc := range []struct{ name, text, switchAt, want string }{
		{"our bot", "/a2a@nekocode_BOT status task-ref", "", "/a2a status task-ref"},
		{"switch before admission", "/a2a@nekocode_bot status task-ref", "admission", ""},
		{"another bot", "/a2a@other_bot status task-ref", "", ""},
		{"ordinary text", "ask @other_bot about /a2a", "", "ask @other_bot about /a2a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
			}))
			defer server.Close()
			client := newAPIClient("token")
			client.base = server.URL
			rt := &switchingCommandRuntime{current: "first", switchDuring: tc.switchAt}
			New(rt).handleUpdate(t.Context(), client, profile, Update{Message: &Message{
				Text: tc.text, From: &User{ID: 1}, Chat: Chat{ID: -42, Type: "supergroup"},
			}})
			if tc.want == "" {
				if len(rt.started) != 0 {
					t.Fatalf("unexpected submission: %+v", rt.started)
				}
				return
			}
			if len(rt.started) != 1 || rt.started[0].Text != tc.want || rt.started[0].Source.ID != "-42" {
				t.Fatalf("submitted %+v, want %q in group", rt.started, tc.want)
			}
		})
	}
}

package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSendMessageUsesHTMLParseMode(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
	}))
	defer server.Close()

	client := newAPIClient("token")
	client.base = server.URL

	if err := client.sendMessage(context.Background(), 123, "<b>Done</b>"); err != nil {
		t.Fatal(err)
	}
	if body["parse_mode"] != "HTML" {
		t.Fatalf("parse_mode = %#v", body["parse_mode"])
	}
	if body["disable_web_page_preview"] != true {
		t.Fatalf("disable_web_page_preview = %#v", body["disable_web_page_preview"])
	}
}

func TestSendHTMLFallsBackToPlainOnParseFailure(t *testing.T) {
	var bodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		bodies = append(bodies, body)
		if len(bodies) == 1 {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"ok":false,"description":"Bad Request: can't parse entities"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
	}))
	defer server.Close()

	client := newAPIClient("token")
	client.base = server.URL

	visible := strings.Repeat("<&", 1100) + "Docs (https://example.test/?a=1&b=2)"
	if err := client.sendMessage(context.Background(), 123, "<b>"+strings.Repeat("&lt;&amp;", 1100)+`<a href="https://example.test/?a=1&amp;b=2">Docs</a>`); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 2 {
		t.Fatalf("requests = %d, want 2 (html + plain retry)", len(bodies))
	}
	if bodies[1]["text"] != visible {
		t.Fatal("plain fallback did not send just the visible text")
	}
	if _, ok := bodies[1]["parse_mode"]; ok {
		t.Fatalf("plain retry should omit parse_mode, got %#v", bodies[1]["parse_mode"])
	}
}

func TestLongLinkFallbackKeepsOneEditableMessage(t *testing.T) {
	const prefix = "🌱 "
	const label = "📚 Docs"
	url := "https://example.test/" + strings.Repeat("a", 2000)
	padding := strings.Repeat("文", 2500)
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/bottoken/editMessageText" {
			t.Errorf("unexpected endpoint %s", r.URL.Path)
		}
		if calls == 1 {
			http.Error(w, "Bad Request: can't parse entities", http.StatusBadRequest)
			return
		}
		var body struct {
			Text      string
			MessageID int                   `json:"message_id"`
			Markup    *inlineKeyboardMarkup `json:"reply_markup"`
			Entities  []struct {
				Type, URL      string
				Offset, Length int
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body.MessageID != 7 || body.Markup == nil || body.Text != prefix+label+padding || len(body.Entities) != 1 {
			t.Errorf("lost message, keyboard or link: id=%d entities=%v", body.MessageID, body.Entities)
		} else if e := body.Entities[0]; e.Type != "text_link" || e.URL != url || e.Offset != 3 || e.Length != 7 {
			t.Errorf("incorrect link offset=%d length=%d type=%s", e.Offset, e.Length, e.Type)
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
	}))
	defer server.Close()
	client := newAPIClient("token")
	client.base = server.URL
	if err := client.editMessage(t.Context(), 1, 7, prefix+`<a href="`+url+`"><b>`+label+`</b></a>`+padding, &emptyKeyboard); err != nil || calls != 2 {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

func TestEditMessageSwallowsNotModified(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests == 1 {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"ok":false,"description":"Bad Request: message is not modified"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
	}))
	defer server.Close()

	client := newAPIClient("token")
	client.base = server.URL

	if err := client.editMessage(context.Background(), 1, 2, "<b>same</b>", &emptyKeyboard); err != nil {
		t.Fatalf("not-modified should be swallowed: %v", err)
	}
	if requests != 1 {
		t.Fatalf("unchanged markup was resent as plain text in %d requests", requests)
	}
}

func TestSendMessageWithKeyboardReturnsMessageID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":777}}`))
	}))
	defer server.Close()

	client := newAPIClient("token")
	client.base = server.URL

	id, err := client.sendMessageWithKeyboard(context.Background(), 1, "text", emptyKeyboard)
	if err != nil {
		t.Fatal(err)
	}
	if id != 777 {
		t.Fatalf("message id = %d, want 777", id)
	}
}

func TestRequestErrorOmitsBotTokenAndPreservesCause(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	client := newAPIClient("fixture-bot-token")
	client.base = "http://127.0.0.1"
	_, err := client.getMe(ctx)
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), client.token) {
		t.Fatal("request failure included the bot token or lost its cancellation cause")
	}
}

func TestLongCommandOutputSentInFull(t *testing.T) {
	var received []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msg struct{ Text string }
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Error(err)
		}
		if len([]rune(msg.Text)) > 4096 {
			http.Error(w, "message is too long", http.StatusBadRequest)
			return
		}
		received = append(received, msg.Text)
		_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
	}))
	defer server.Close()
	c := newAPIClient("token")
	c.base = server.URL
	body := strings.Repeat("会话目录\n", 1300)
	if err := c.sendMessage(t.Context(), 42, body); err != nil {
		t.Fatal(err)
	}
	if strings.Join(received, "") != body {
		t.Fatal("command output changed during delivery")
	}
}

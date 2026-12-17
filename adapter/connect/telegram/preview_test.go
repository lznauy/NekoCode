package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"nekocode/adapter/connect"
	"nekocode/adapter/connect/telegram/internal/taskview"
	sharedhttp "nekocode/internal/httpx"
	controlruntime "nekocode/runtime"
)

type stubMsg struct {
	chatID int
	id     int
	text   string
}

type stubSender struct {
	editErr error
	sent    []stubMsg
	edits   []stubMsg
}

func (s *stubSender) sendMessageID(_ context.Context, chatID int64, text string) (int, error) {
	id := len(s.sent) + 1
	s.sent = append(s.sent, stubMsg{chatID: int(chatID), id: id, text: text})
	return id, nil
}

func (s *stubSender) editMessageText(_ context.Context, chatID int64, messageID int, text string) error {
	s.edits = append(s.edits, stubMsg{chatID: int(chatID), id: messageID, text: text})
	return s.editErr
}

func (s *stubSender) sendMessage(_ context.Context, chatID int64, text string) error {
	s.sent = append(s.sent, stubMsg{chatID: int(chatID), text: text})
	return nil
}

func newTestPreview(sender *stubSender, now *time.Time) *previewTracker {
	p := newPreviewTracker(sender, func() []int64 { return []int64{42} })
	p.now = func() time.Time { return *now }
	return p
}

func TestPreviewShortReplyNeverCreatesPreview(t *testing.T) {
	sender := &stubSender{}
	now := time.Now()
	p := newTestPreview(sender, &now)

	p.addDelta(context.Background(), "run1", "短回复")
	if p.hasPreview() {
		t.Fatal("preview created for short reply")
	}
	if handled, err := p.finalize(context.Background(), "run1"); handled || err != nil {
		t.Fatal("finalize should report no preview")
	}
	if len(sender.sent) != 0 || len(sender.edits) != 0 {
		t.Fatalf("unexpected traffic: sent=%d edits=%d", len(sender.sent), len(sender.edits))
	}
}

func TestPreviewCreatedAfterThreshold(t *testing.T) {
	sender := &stubSender{}
	now := time.Now()
	p := newTestPreview(sender, &now)

	p.addDelta(context.Background(), "run1", strings.Repeat("a", previewMinStart))
	if !p.hasPreview() {
		t.Fatal("preview not created at threshold")
	}
	if len(sender.sent) != 1 {
		t.Fatalf("sent = %d, want 1 preview message", len(sender.sent))
	}
}

func TestPreviewResetRetractsOnlyCurrentResponseAndUsesCanonicalResult(t *testing.T) {
	sender := &stubSender{}
	now := time.Now()
	p := newTestPreview(sender, &now)
	p.addDelta(context.Background(), "run1", "keep")
	p.responseStart = len(p.buf) // native tool boundary
	p.addDelta(context.Background(), "run1", strings.Repeat("injected", 100))
	p.retract(context.Background(), "run1")
	if got := string(p.buf); got != "keep" {
		t.Fatalf("remaining text = %q", got)
	}
	if got := sender.edits[len(sender.edits)-1].text; got != "keep" {
		t.Fatalf("preview not retracted: %q", got)
	}
	sink := &eventSink{preview: p}
	if err := sink.Post(context.Background(), connect.Intent{Kind: connect.IntentResult, RunID: "run1", Text: "canonical answer"}); err != nil {
		t.Fatal(err)
	}
	if got := sender.edits[len(sender.edits)-1].text; got != "canonical answer" {
		t.Fatalf("final preview = %q", got)
	}
}

func TestPreviewEditThrottle(t *testing.T) {
	sender := &stubSender{}
	start := time.Now()
	now := start
	p := newTestPreview(sender, &now)

	p.addDelta(context.Background(), "run1", strings.Repeat("a", previewMinStart))

	// Growth below threshold: no edit even with time passing.
	now = start.Add(3 * time.Second)
	p.addDelta(context.Background(), "run1", "bc")
	p.flush(context.Background())
	if len(sender.edits) != 0 {
		t.Fatalf("edits = %d, want 0 (growth too small)", len(sender.edits))
	}

	// Enough growth but interval not elapsed: still no edit.
	now = start.Add(500 * time.Millisecond)
	p.addDelta(context.Background(), "run1", strings.Repeat("d", previewEditGrowth))
	if len(sender.edits) != 0 {
		t.Fatalf("edits = %d, want 0 (interval not elapsed)", len(sender.edits))
	}

	// Both thresholds met: exactly one edit.
	now = start.Add(2 * time.Second)
	p.flush(context.Background())
	if len(sender.edits) != 1 {
		t.Fatalf("edits = %d, want 1", len(sender.edits))
	}
}

func TestPreviewFinalizeChunksLongText(t *testing.T) {
	sender := &stubSender{}
	now := time.Now()
	p := newTestPreview(sender, &now)

	p.addDelta(context.Background(), "run1", strings.Repeat("a", previewMinStart))
	long := strings.Repeat("段落一的内容。\n\n", 400) // ~ 4000+ runes
	p.addDelta(context.Background(), "run1", long)

	if handled, err := p.finalize(context.Background(), "run1"); !handled || err != nil {
		t.Fatal("finalize should report a preview existed")
	}
	if len(sender.edits) != 1 {
		t.Fatalf("edits = %d, want 1 (preview settled in place)", len(sender.edits))
	}
	if len(sender.sent) < 2 {
		t.Fatalf("sent = %d, want preview + at least 1 continuation message", len(sender.sent))
	}
	for i, m := range sender.sent[1:] {
		if len([]rune(m.text)) > previewMaxChunk*2 {
			t.Fatalf("continuation %d too long: %d runes", i, len([]rune(m.text)))
		}
	}
}

func TestPreviewRunSwitchResets(t *testing.T) {
	sender := &stubSender{}
	now := time.Now()
	p := newTestPreview(sender, &now)

	p.addDelta(context.Background(), "run1", strings.Repeat("a", previewMinStart))
	p.addDelta(context.Background(), "run2", "新 run 的短文本")
	if p.runID != "run2" {
		t.Fatalf("runID = %q, want run2", p.runID)
	}
	if p.hasPreview() {
		t.Fatal("preview state should reset on run switch")
	}
	if len(sender.sent) != 1 {
		t.Fatalf("sent = %d, want only run1's preview", len(sender.sent))
	}
}

func TestChunkText(t *testing.T) {
	short := "短文本"
	if chunks := taskview.SplitMessageHTML(short, 100); len(chunks) != 1 || chunks[0] != short {
		t.Fatalf("short text chunks = %v", chunks)
	}

	// Long text: every chunk within limit, content preserved.
	paragraphs := make([]string, 50)
	for i := range paragraphs {
		paragraphs[i] = fmt.Sprintf("第%d段的内容，包含一些文字。", i)
	}
	full := strings.Join(paragraphs, "\n\n")
	chunks := taskview.SplitMessageHTML(full, 200)
	if len(chunks) < 2 {
		t.Fatalf("expected multiple chunks, got %d", len(chunks))
	}
	for i, c := range chunks {
		if len([]rune(c)) > 200 {
			t.Fatalf("chunk %d exceeds limit: %d runes", i, len([]rune(c)))
		}
	}
	if strings.Join(chunks, "") != full {
		t.Fatal("paragraph text changed between messages")
	}
}

func TestIsParseFailure(t *testing.T) {
	if isParseFailure(nil) {
		t.Fatal("nil is not a parse failure")
	}
	if !isParseFailure(sharedhttp.NewHTTPError(400, `{"description":"Bad Request: can't parse entities"}`)) {
		t.Fatal("HTTP 400 should be a parse failure")
	}
	if isParseFailure(sharedhttp.NewHTTPError(500, "server error")) {
		t.Fatal("HTTP 500 is not a parse failure")
	}
	if !isParseFailure(fmt.Errorf("telegram api: Bad Request: can't parse entities")) {
		t.Fatal("API-level parse error should match")
	}
	if isParseFailure(fmt.Errorf("network timeout")) {
		t.Fatal("network error is not a parse failure")
	}
}

func TestFailedInitialPreviewDeliversFullCanonicalReply(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := saveConfig(Config{ActiveProfile: "p", Profiles: []BotProfile{{Name: "p", BotToken: "token", Owner: &Device{UserID: 1, ChatID: 42}}}}); err != nil {
		t.Fatal(err)
	}
	var requests int
	var sent []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests == 1 {
			http.Error(w, "temporary error", http.StatusServiceUnavailable)
			return
		}
		var msg struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Error(err)
		}
		sent = append(sent, msg.Text)
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":10}}`)
	}))
	defer server.Close()
	c := New(nil)
	client := newAPIClient("token")
	client.base = server.URL
	client.client = server.Client()
	sink := newEventSink(c, client)
	if err := sink.Post(t.Context(), connect.Intent{Kind: connect.IntentPreview, RunID: "run", Text: strings.Repeat("p", previewMinStart)}); err != nil {
		t.Fatal(err)
	}
	full := strings.Repeat("z", previewMaxChunk+35)
	if err := sink.Post(t.Context(), connect.Intent{Kind: connect.IntentResult, RunID: "run", Text: full}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(sent, ""); got != full {
		t.Fatalf("received %d chars, want %d", len(got), len(full))
	}
}

type missingPreviewSender struct{ stubSender }

func (*missingPreviewSender) editMessageText(context.Context, int64, int, string) error {
	return errors.New("preview deleted")
}
func TestFailedFinalEditFallsBackToNormalMessage(t *testing.T) {
	s := &missingPreviewSender{}
	p := newPreviewTracker(s, func() []int64 { return []int64{42} })
	p.addDelta(t.Context(), "r", strings.Repeat("p", previewMinStart))
	p.buf = []rune("final answer")
	if handled, err := p.finalize(t.Context(), "r"); !handled || err != nil {
		t.Fatalf("handled=%v error=%v", handled, err)
	}
	if len(s.sent) != 2 || s.sent[1].text != "final answer" {
		t.Fatalf("outbound=%v", s.sent)
	}
}

func TestLongPreviewRetriesAndStopsEditingAtCap(t *testing.T) {
	sender := &stubSender{}
	now := time.Now()
	p := newTestPreview(sender, &now)
	ctx := context.Background()
	p.addDelta(ctx, "r", strings.Repeat("界", previewMinStart))
	now = now.Add(previewEditInterval)
	sender.editErr = errors.New("temporary failure")
	p.addDelta(ctx, "r", strings.Repeat("文", previewMaxChunk))
	if p.sentLen != previewMinStart {
		t.Fatal("failed edit advanced cursor")
	}
	sender.editErr = nil
	now = now.Add(previewEditInterval)
	p.flush(ctx)
	if p.sentLen != previewMaxChunk || len([]rune(sender.edits[1].text)) != previewMaxChunk {
		t.Fatal("retry failed to show capped preview")
	}
	now = now.Add(previewEditInterval)
	p.addDelta(ctx, "r", strings.Repeat("尾", 300))
	if len(sender.edits) != 2 {
		t.Fatal("redundant edit beyond cap")
	}
	p.responseStart = previewMaxChunk + 1
	p.retract(ctx, "r")
	if len([]rune(sender.edits[2].text)) != previewMaxChunk {
		t.Fatal("oversized retraction")
	}
}

func TestChunkTextUsesCharacterPositionsForChineseBreaks(t *testing.T) {
	text := "中文\n\n甲乙丙丁\n末尾还有正文"
	chunks := taskview.SplitMessageHTML(text, 10)
	if len(chunks) != 2 || chunks[0] != "中文\n\n甲乙丙丁\n" || chunks[1] != "末尾还有正文" {
		t.Fatalf("chunks = %q", chunks)
	}
}

type deliveryStatusRuntime struct {
	photoStubRuntime
	statuses []controlruntime.ConnectorStatusPayload
}

func (r *deliveryStatusRuntime) ReportConnectorStatus(status controlruntime.ConnectorStatusPayload) {
	r.statuses = append(r.statuses, status)
}

func TestResultReportsMissingImageAndStillSendsText(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := saveConfig(Config{Profiles: []BotProfile{{Name: "main", Owner: &Device{UserID: 1, ChatID: 42}}}}); err != nil {
		t.Fatal(err)
	}
	var sent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msg struct{ Text string }
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Error(err)
		}
		sent = msg.Text
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":1}}`)
	}))
	defer server.Close()
	client := newAPIClient("token")
	client.base, client.client = server.URL, server.Client()
	rt := &deliveryStatusRuntime{}
	sink := newEventSink(New(rt), client)
	err := sink.Post(t.Context(), connect.Intent{Kind: connect.IntentResult, RunID: "run", Text: "final text", Images: []string{t.TempDir() + "/missing.png"}})
	if len(rt.statuses) != 1 || rt.statuses[0].Status != "error" {
		t.Fatalf("delivery status: %+v", rt.statuses)
	}
	if err == nil || sent != "final text" {
		t.Fatalf("photo failure: sent=%q err=%v", sent, err)
	}
}

func TestLongCodeReplyKeepsFormattingThroughFinalPreview(t *testing.T) {
	now := time.Now()
	sender := &stubSender{}
	p := newTestPreview(sender, &now)
	code := strings.Repeat("值<&>\n", 800)
	p.addDelta(t.Context(), "run", "```go\n"+code+"\n```")
	if handled, err := p.finalize(t.Context(), "run"); !handled || err != nil {
		t.Fatalf("finalize = %v, %v", handled, err)
	}
	chunks := append(sender.edits, sender.sent[1:]...)
	var joined strings.Builder
	for _, msg := range chunks {
		body, wrapped := strings.CutPrefix(msg.text, "<pre><code class=\"language-go\">")
		body, closed := strings.CutSuffix(body, "</code></pre>")
		if !wrapped || !closed {
			t.Fatal("one of the chunks lost the code block formatting")
		}
		joined.WriteString(body)
	}
	if joined.String() != strings.Repeat("值&lt;&amp;&gt;\n", 800) {
		t.Fatal("code changed at a message boundary")
	}
}

func TestPreviewStopsEditingFormerlyPairedChat(t *testing.T) {
	s := &stubSender{}
	chats := []int64{42}
	now := time.Now()
	p := newPreviewTracker(s, func() []int64 { return chats })
	p.now = func() time.Time { return now }
	p.addDelta(t.Context(), "run", strings.Repeat("a", previewMinStart))
	chats = []int64{55}
	now = now.Add(previewEditInterval)
	p.addDelta(t.Context(), "run", strings.Repeat("b", previewEditGrowth))
	p.retract(t.Context(), "run")
	for _, edit := range s.edits {
		if edit.chatID == 42 {
			t.Fatal("sent an update to the former chat after pairing changed")
		}
	}
}

func TestRunTerminalSettlesRetractedPreview(t *testing.T) {
	for _, tc := range []struct {
		kind controlruntime.EventType
		want string
	}{
		{controlruntime.EventRunDone, "已完成"},
		{controlruntime.EventRunFailed, "失败"},
		{controlruntime.EventRunCancelled, "已停止"},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			sender := &stubSender{}
			now := time.Now()
			p := newTestPreview(sender, &now)
			sink := &eventSink{c: New(nil), preview: p}
			ctx := context.Background()
			p.addDelta(ctx, "run1", strings.Repeat("x", previewMinStart))
			p.retract(ctx, "run1")
			event := controlruntime.Event{RunID: "run1", Type: tc.kind, Payload: controlruntime.RunResult{}}
			sink.Track(event)
			for _, in := range connect.Translate(event) {
				if err := sink.post(ctx, in); err != nil {
					t.Fatal(err)
				}
			}
			if p.hasPreview() || len(sender.sent) != 1 || !strings.Contains(sender.edits[len(sender.edits)-1].text, tc.want) {
				t.Fatalf("preview active=%v, edits=%+v", p.hasPreview(), sender.edits)
			}
		})
	}
}

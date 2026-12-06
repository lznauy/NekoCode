package feishu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"nekocode/interaction/connect"
	controlruntime "nekocode/runtime"
)

type fakeSender struct {
	cards    []map[string]any
	texts    []string
	images   []string
	cardErr  error
	textErr  error
	imageErr error
}

func (f *fakeSender) sendImage(_ context.Context, _ string, path string) error {
	f.images = append(f.images, path)
	return f.imageErr
}

func (f *fakeSender) sendCard(_ context.Context, _ string, card map[string]any) error {
	if f.cardErr != nil {
		return f.cardErr
	}
	f.cards = append(f.cards, card)
	return nil
}

func (f *fakeSender) sendText(_ context.Context, _ string, text string) error {
	f.texts = append(f.texts, text)
	return f.textErr
}

type deliveryStatusRuntime struct {
	stubRuntime
	statuses []controlruntime.ConnectorStatusPayload
}

func (r *deliveryStatusRuntime) ReportConnectorStatus(p controlruntime.ConnectorStatusPayload) {
	r.statuses = append(r.statuses, p)
}

func TestResultReportsDeliveryFailureAndKeepsTextFallback(t *testing.T) {
	cardErr := errors.New("card rejected")
	textErr := errors.New("text send failed")
	imageErr := errors.New("image upload failed")
	for _, tc := range []struct {
		name                string
		sender              fakeSender
		images              []string
		wantErr             error
		wantText, wantCards int
	}{
		{"text fallback succeeds", fakeSender{cardErr: cardErr}, nil, nil, 1, 0},
		{"both formats fail", fakeSender{cardErr: cardErr, textErr: textErr}, nil, textErr, 1, 0},
		{"image fails but text delivered", fakeSender{imageErr: imageErr}, []string{"diagram.png"}, imageErr, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := &deliveryStatusRuntime{}
			c := pairedConnector(t, rt)
			err := resultSink(c, &tc.sender).Post(t.Context(), connect.Intent{
				Kind: connect.IntentResult, Text: "result", Images: tc.images,
			})
			if !errors.Is(err, tc.wantErr) || len(tc.sender.texts) != tc.wantText || len(tc.sender.cards) != tc.wantCards {
				t.Fatalf("delivery error=%v, plain text=%d, cards=%d", err, len(tc.sender.texts), len(tc.sender.cards))
			}
			if tc.wantErr == nil {
				if len(rt.statuses) != 0 {
					t.Fatalf("successful fallback reported an error: %+v", rt.statuses)
				}
			} else if len(rt.statuses) != 1 || rt.statuses[0].Status != "error" || !strings.Contains(rt.statuses[0].Message, tc.wantErr.Error()) {
				t.Fatalf("missing delivery failure in connector status: %+v", rt.statuses)
			}
		})
	}
}

func markdownOf(t *testing.T, card map[string]any) string {
	t.Helper()
	if card["schema"] != "2.0" {
		t.Fatalf("schema = %v, want 2.0", card["schema"])
	}
	if cfg, ok := card["config"].(map[string]any); !ok || cfg["wide_screen_mode"] != true {
		t.Fatalf("config = %v, want wide_screen_mode", card["config"])
	}
	elements, ok := card["body"].(map[string]any)["elements"].([]any)
	if !ok || len(elements) != 1 {
		t.Fatalf("body.elements = %v, want exactly one element", card["body"])
	}
	el, ok := elements[0].(map[string]any)
	if !ok || el["tag"] != "markdown" {
		t.Fatalf("element = %v, want a markdown component", elements[0])
	}
	content, _ := el["content"].(string)
	return content
}

func TestMarkdownCardStructure(t *testing.T) {
	if got := markdownOf(t, markdownCard("# 标题\n\n- a")); got != "# 标题\n\n- a" {
		t.Fatalf("content = %q", got)
	}
}

func resultSink(c *Connector, sender *fakeSender) eventSink {
	return eventSink{c: c, client: sender}
}

// TestPostResultSendsReferencedImages covers the outbound image path: a
// result intent referencing local image files must deliver them as native
// image messages before the markdown card.
func TestPostResultSendsReferencedImages(t *testing.T) {
	c := pairedConnector(t, &stubRuntime{})
	sender := &fakeSender{}

	intent := connect.Intent{
		Kind:   connect.IntentResult,
		RunID:  "run_1",
		Text:   "图表已生成 /tmp/charts/a.png 和 /tmp/charts/b.png",
		Images: []string{"/tmp/charts/a.png", "/tmp/charts/b.png"},
	}
	if err := resultSink(c, sender).Post(context.Background(), intent); err != nil {
		t.Fatal(err)
	}
	if len(sender.images) != 2 || sender.images[0] != "/tmp/charts/a.png" || sender.images[1] != "/tmp/charts/b.png" {
		t.Fatalf("images = %v, want both referenced files in order", sender.images)
	}
	if len(sender.cards) != 1 {
		t.Fatalf("cards = %d, want the markdown card after the images", len(sender.cards))
	}

	// Failed-run intents never carry images.
	sender.images = nil
	if err := resultSink(c, sender).Post(context.Background(), connect.Intent{
		Kind: connect.IntentFailed, RunID: "run_2", Text: "boom",
		Images: []string{"/tmp/x.png"},
	}); err != nil {
		t.Fatal(err)
	}
	if len(sender.images) != 0 {
		t.Fatalf("failed intents must not send images, got %v", sender.images)
	}
}

func TestPostResultSendsMarkdownCard(t *testing.T) {
	c := pairedConnector(t, &stubRuntime{})
	sender := &fakeSender{}
	text := "# 结果\n\n1. one\n2. two"
	if err := resultSink(c, sender).Post(context.Background(), connect.Intent{Kind: connect.IntentResult, Text: text}); err != nil {
		t.Fatal(err)
	}
	if len(sender.texts) != 0 {
		t.Fatalf("unexpected plain-text sends: %v", sender.texts)
	}
	if len(sender.cards) != 1 {
		t.Fatalf("cards = %d, want 1", len(sender.cards))
	}
	if got := markdownOf(t, sender.cards[0]); got != text {
		t.Fatalf("card content = %q, want the original markdown", got)
	}
}

func TestPostFailedSendsMarkdownCard(t *testing.T) {
	c := pairedConnector(t, &stubRuntime{})
	sender := &fakeSender{}
	text := "运行失败: boom"
	if err := resultSink(c, sender).Post(context.Background(), connect.Intent{Kind: connect.IntentFailed, Text: text}); err != nil {
		t.Fatal(err)
	}
	if len(sender.cards) != 1 || len(sender.texts) != 0 {
		t.Fatalf("cards = %d texts = %d, want 1 card and no text", len(sender.cards), len(sender.texts))
	}
	if got := markdownOf(t, sender.cards[0]); got != text {
		t.Fatalf("card content = %q", got)
	}
}

func TestPostResultFallsBackToPlainText(t *testing.T) {
	c := pairedConnector(t, &stubRuntime{})
	sender := &fakeSender{cardErr: fmt.Errorf("code=230001 card not supported")}
	text := "# 结果\n\n**bold**"
	if err := resultSink(c, sender).Post(context.Background(), connect.Intent{Kind: connect.IntentResult, Text: text}); err != nil {
		t.Fatal(err)
	}
	if len(sender.cards) != 0 {
		t.Fatalf("failed card should not be recorded: %v", sender.cards)
	}
	if len(sender.texts) != 1 || sender.texts[0] != text {
		t.Fatalf("fallback texts = %v, want the original text", sender.texts)
	}
}

func TestPostResultTruncatesLongContent(t *testing.T) {
	c := pairedConnector(t, &stubRuntime{})
	sender := &fakeSender{}
	long := strings.Repeat("猫", maxMarkdownRunes+500)
	if err := resultSink(c, sender).Post(context.Background(), connect.Intent{Kind: connect.IntentResult, Text: long}); err != nil {
		t.Fatal(err)
	}
	if len(sender.cards) != 1 {
		t.Fatalf("cards = %d, want 1", len(sender.cards))
	}
	got := markdownOf(t, sender.cards[0])
	if r := []rune(got); len(r) != maxMarkdownRunes || !strings.HasSuffix(got, "…") {
		t.Fatalf("truncated content = %d runes, want %d including ellipsis", len(r), maxMarkdownRunes)
	}
}

func TestPostStoppedStaysPlainText(t *testing.T) {
	c := pairedConnector(t, &stubRuntime{})
	sender := &fakeSender{}
	if err := resultSink(c, sender).Post(context.Background(), connect.Intent{Kind: connect.IntentStopped, Text: "已停止"}); err != nil {
		t.Fatal(err)
	}
	if len(sender.cards) != 0 {
		t.Fatalf("stopped intent should not send cards: %v", sender.cards)
	}
	if len(sender.texts) != 1 || sender.texts[0] != "已停止" {
		t.Fatalf("texts = %v", sender.texts)
	}
}

func TestMarkdownResultFitsSerializedCardBudget(t *testing.T) {
	c := pairedConnector(t, &stubRuntime{})
	sender := &fakeSender{}
	content := strings.Repeat("<>&😀", 1500)
	if err := resultSink(c, sender).Post(t.Context(), connect.Intent{Kind: connect.IntentResult, Text: content}); err != nil {
		t.Fatal(err)
	}
	if len(sender.cards) != 1 {
		t.Fatalf("got %d cards", len(sender.cards))
	}
	wire, err := json.Marshal(sender.cards[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(wire) > 30000 {
		t.Errorf("serialized card is %d bytes", len(wire))
	}
	got := markdownOf(t, sender.cards[0])
	if !strings.HasSuffix(got, "…") || !strings.HasPrefix(content, strings.TrimSuffix(got, "…")) {
		t.Error("card must contain the original prefix and truncation marker")
	}
}

func TestCommandMenuResultCardSize(t *testing.T) {
	for _, tt := range []struct {
		input     string
		truncated bool
	}{
		{strings.Repeat("a", 10000), false},
		{strings.Repeat("<猫&", 5000), true},
	} {
		card := commandMenuResultCard(tt.input)
		wire, err := json.Marshal(card)
		if err != nil || len(wire) > maxMarkdownCardBytes {
			t.Fatalf("command result card uses %d bytes: %v", len(wire), err)
		}
		got := card["elements"].([]any)[0].(map[string]any)["text"].(map[string]any)["content"].(string)
		if !tt.truncated {
			if got != tt.input {
				t.Fatal("shortened a result that fits")
			}
		} else if !strings.HasSuffix(got, "…") || !strings.HasPrefix(tt.input, strings.TrimSuffix(got, "…")) || got == "…" {
			t.Fatal("expected an intact prefix followed by an ellipsis")
		}
	}
}

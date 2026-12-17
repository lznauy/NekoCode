package openai

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"nekocode/provider/types"
)

// writeTestImage saves a tiny valid PNG and returns its path plus content.
func writeTestImage(t *testing.T, dir string) (string, []byte) {
	t.Helper()
	// 1x1 opaque PNG.
	png := []byte{
		0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0x0d, 'I', 'H', 'D', 'R',
		0, 0, 0, 1, 0, 0, 0, 1, 8, 2, 0, 0, 0, 0x90, 0x77, 0x53, 0xde,
		0, 0, 0, 0x0c, 'I', 'D', 'A', 'T', 0x08, 0xd7, 0x63, 0xf8, 0xcf, 0xc0, 0, 0,
		0x03, 0x01, 0x01, 0x1a, 0xdd, 0x8d, 0xb0,
		0, 0, 0, 0, 'I', 'E', 'N', 'D', 0xae, 0x42, 0x60, 0x82,
	}
	path := filepath.Join(dir, "img.png")
	if err := os.WriteFile(path, png, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, png
}

func TestVisionUserMessageBecomesContentParts(t *testing.T) {
	dir := t.TempDir()
	path, png := writeTestImage(t, dir)

	c := New("", "", "test")
	c.SetVision(true)
	got := c.toAPIMessages([]types.Message{{
		Role:    "user",
		Content: "look [Image #1]",
		Images:  []types.MessageImage{{Path: path, MIME: "image/png", Width: 1, Height: 1}},
	}}, types.ReasoningSettings{})

	if len(got) != 1 {
		t.Fatalf("messages = %d", len(got))
	}
	parts, ok := got[0].Content.([]contentPart)
	if !ok {
		t.Fatalf("vision user content = %#v, want content parts", got[0].Content)
	}
	if len(parts) != 2 || parts[0].Type != "text" || parts[0].Text != "look [Image #1]" {
		t.Fatalf("parts = %+v", parts)
	}
	if parts[1].Type != "image_url" || parts[1].ImageURL == nil {
		t.Fatalf("image part = %+v", parts[1])
	}
	want := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	if parts[1].ImageURL.URL != want {
		t.Fatalf("data URL mismatch: got %q", parts[1].ImageURL.URL)
	}
	// The wire form must serialize cleanly.
	if _, err := json.Marshal(got); err != nil {
		t.Fatal(err)
	}
}

func TestChatAcceptsImageWithoutCaption(t *testing.T) {
	path, png := writeTestImage(t, t.TempDir())
	want := "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Stream   bool `json:"stream"`
			Messages []struct {
				Content []contentPart `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) != 1 {
			http.Error(w, "invalid messages", http.StatusBadRequest)
			return
		}
		parts := request.Messages[0].Content
		if len(parts) != 1 || parts[0].Type != "image_url" || parts[0].ImageURL == nil || parts[0].ImageURL.URL != want {
			http.Error(w, "expected only the supplied image", http.StatusBadRequest)
			return
		}
		if request.Stream {
			_, _ = io.WriteString(w, "data: "+`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
		} else {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
		}
	}))
	defer server.Close()
	client := New("", server.URL, "vision")
	client.SetVision(true)
	input := []types.Message{{Role: "user", Images: []types.MessageImage{{Path: path}}}}
	reply, err := client.Chat(t.Context(), input, nil)
	if err != nil || len(reply.Choices) != 1 || reply.Choices[0].Message.Content != "ok" {
		t.Fatalf("image-only chat = %v, %v", reply, err)
	}
	tokens, errs := client.ChatStream(t.Context(), input, nil)
	var text string
	for token := range tokens {
		text += token.Content
	}
	if err := <-errs; err != nil || text != "ok" {
		t.Fatalf("image-only stream = %q, %v", text, err)
	}
}

func TestVisionDisabledStripsImages(t *testing.T) {
	dir := t.TempDir()
	path, _ := writeTestImage(t, dir)

	c := New("", "", "test")
	c.SetVision(false)
	got := c.toAPIMessages([]types.Message{{
		Role:    "user",
		Content: "look [Image #1]",
		Images:  []types.MessageImage{{Path: path}},
	}}, types.ReasoningSettings{})

	if len(got) != 1 {
		t.Fatalf("messages = %d", len(got))
	}
	if content, ok := got[0].Content.(string); !ok || content != "look [Image #1]" {
		t.Fatalf("non-vision content = %#v, want plain text", got[0].Content)
	}
}

func TestVisionSkipsMissingImageFiles(t *testing.T) {
	c := New("", "", "test")
	c.SetVision(true)
	got := c.toAPIMessages([]types.Message{{
		Role:    "user",
		Content: "look [Image #1]",
		Images:  []types.MessageImage{{Path: filepath.Join(t.TempDir(), "missing.png")}},
	}}, types.ReasoningSettings{})

	if content, ok := got[0].Content.(string); !ok || content != "look [Image #1]" {
		t.Fatalf("content with no readable images = %#v, want plain text fallback", got[0].Content)
	}
}

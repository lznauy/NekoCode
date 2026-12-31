package media

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nekocode/internal/calllog"
	"nekocode/internal/config"
	"nekocode/internal/testutil"
	"nekocode/tools/workspace"
)

var testPNG = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0, 'I', 'H', 'D', 'R'}

func imageUnderstandTestContext(t *testing.T) (context.Context, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.png")
	if err := os.WriteFile(path, testPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	return workspace.WithManager(context.Background(), workspace.New(dir, nil)), path
}

func TestImageModelRefUsesProviderDestination(t *testing.T) {
	for _, tc := range []struct {
		name, protocol, baseURL, want string
	}{
		{"default", "", "", "https://api.deepseek.com/v1/chat/completions"},
		{"openai compatible", "openai", "", "https://api.deepseek.com/v1/chat/completions"},
		{"custom", "openai", "https://gateway.example/v1", "https://gateway.example/v1/chat/completions"},
		{"anthropic", "anthropic", "", "https://api.anthropic.com/v1/messages"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default.Clone()
			cfg.Providers[0].Protocol = tc.protocol
			cfg.Providers[0].BaseURL = tc.baseURL
			cfg.Providers[0].APIKey = "fixture"
			cfg.ImageUnderstandModels = []config.ImageUnderstandConfig{
				{Name: "ref", ModelRef: "deepseek/default"},
				{Name: "inline", Provider: "openai", Model: "vision"},
			}
			testutil.Check(t, config.Validate(&cfg))
			models := cfg.ResolvedImageUnderstandModels()
			if models[1].BaseURL != "" {
				t.Fatal("inline image configuration was changed")
			}
			ctx, path := imageUnderstandTestContext(t)
			tool := NewImageUnderstandTool(models)
			var sent bool
			tool.client.Transport = generationTransport(func(req *http.Request) (*http.Response, error) {
				sent = true
				if req.URL.String() != tc.want {
					t.Errorf("sent to %s, want %s", req.URL, tc.want)
				}
				body := `{"choices":[{"message":{"content":"ok"}}]}`
				if tc.protocol == "anthropic" {
					body = `{"content":[{"type":"text","text":"ok"}]}`
				} else if req.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("missing referenced credential")
				}
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			_, err := tool.Execute(ctx, map[string]any{"model": "ref", "path": path, "prompt": "describe"})
			testutil.Check(t, err)
			if !sent {
				t.Fatal("missing image request")
			}
		})
	}
}

func TestImageUnderstandToolOpenAI(t *testing.T) {
	var received map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("unexpected authorization: %q", got)
		}
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"a tiny test image"}}]}`))
	}))
	defer server.Close()

	ctx, path := imageUnderstandTestContext(t)
	tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{{
		Name: "fast", Provider: "openai", Protocol: "openai", APIKey: "secret", Model: "vision-1", BaseURL: server.URL,
	}})
	output, err := tool.Execute(ctx, map[string]any{"path": path, "prompt": "What is shown?"})
	if err != nil {
		t.Fatal(err)
	}
	if output.Render() != "a tiny test image" {
		t.Fatalf("unexpected output: %q", output.Render())
	}
	if received["model"] != "vision-1" {
		t.Fatalf("unexpected model: %#v", received["model"])
	}
	if received["max_tokens"] != float64(defaultImageMaxTokens) {
		t.Fatalf("unexpected fast mode max_tokens: %#v", received["max_tokens"])
	}
	messages := received["messages"].([]any)
	content := messages[0].(map[string]any)["content"].([]any)
	imageURL := content[1].(map[string]any)["image_url"].(map[string]any)["url"].(string)
	if !strings.HasPrefix(imageURL, "data:image/png;base64,") {
		t.Fatalf("image was not encoded as a PNG data URL: %.40s", imageURL)
	}
}

func TestImageUnderstandAuthenticationIsOptional(t *testing.T) {
	for _, protocol := range []string{"openai", "anthropic"} {
		for _, key := range []string{"", "secret"} {
			t.Run(protocol+"/"+key, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if key == "" {
						for _, name := range []string{"Authorization", "X-Api-Key"} {
							if _, exists := r.Header[name]; exists {
								t.Errorf("empty credential sent as %s", name)
							}
						}
					} else if protocol == "openai" && r.Header.Get("Authorization") != "Bearer secret" || protocol == "anthropic" && r.Header.Get("x-api-key") != key {
						t.Error("configured credential was not delivered")
					}
					w.Header().Set("Content-Type", "application/json")
					if protocol == "openai" {
						_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"visible"}}]}`)
					} else {
						_, _ = io.WriteString(w, `{"content":[{"type":"text","text":"visible"}]}`)
					}
				}))
				defer server.Close()
				ctx, path := imageUnderstandTestContext(t)
				tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{{Name: "fast", Protocol: protocol, APIKey: key, Model: "vision", BaseURL: server.URL}})
				out, err := tool.Execute(ctx, map[string]any{"path": path})
				if err != nil || out.Text != "visible" {
					t.Fatalf("out=%q err=%v", out.Text, err)
				}
			})
		}
	}
}

func TestImageUnderstandToolExplicitModelOverridesDefault(t *testing.T) {
	var received map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"careful result"}}]}`))
	}))
	defer server.Close()

	ctx, path := imageUnderstandTestContext(t)
	tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{
		{Name: "fast", Provider: "openai", APIKey: "secret", Model: "fast-model", BaseURL: server.URL},
		{Name: "detail", Provider: "openai", APIKey: "secret", Model: "glm-5.3-flash", BaseURL: server.URL},
	})
	output, err := tool.Execute(ctx, map[string]any{"path": path, "mode": "accurate", "model": "detail"})
	if err != nil {
		t.Fatal(err)
	}
	if output.Render() != "careful result" {
		t.Fatalf("unexpected output: %q", output.Render())
	}
	if received["model"] != "glm-5.3-flash" {
		t.Fatalf("explicit selection sent model %#v", received["model"])
	}
	if thinking, ok := received["thinking"].(map[string]any); !ok || thinking["type"] != "disabled" {
		t.Fatalf("thinking was not disabled: %#v", received["thinking"])
	}
	if received["max_tokens"] != float64(1024) {
		t.Fatalf("unexpected accurate mode max_tokens: %#v", received["max_tokens"])
	}
}

func TestImageUnderstandModesShareModel(t *testing.T) {
	ctx, path := imageUnderstandTestContext(t)
	var source bytes.Buffer
	if err := png.Encode(&source, image.NewRGBA(image.Rect(0, 0, 1600, 80))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, source.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"fast", "accurate"} {
		t.Run(mode, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Model    string
					Messages []struct {
						Content []struct {
							ImageURL struct{ URL string } `json:"image_url"`
						}
					}
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "vision-1" || len(body.Messages) != 1 || len(body.Messages[0].Content) != 2 {
					t.Errorf("unexpected request for %q: %v", body.Model, err)
					http.Error(w, "invalid request", 400)
					return
				}
				encoded := strings.TrimPrefix(body.Messages[0].Content[1].ImageURL.URL, "data:image/png;base64,")
				data, err := base64.StdEncoding.DecodeString(encoded)
				if err != nil {
					t.Error(err)
				}
				if mode == "accurate" {
					if !bytes.Equal(data, source.Bytes()) {
						t.Error("original changed")
					}
				} else if cfg, err := png.DecodeConfig(bytes.NewReader(data)); err != nil || cfg.Width != fastImageMaxDimension {
					t.Errorf("fast width=%d err=%v", cfg.Width, err)
				}
				_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"visible"}}]}`)
			}))
			defer server.Close()
			tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{{Name: "any-name", Model: "vision-1", BaseURL: server.URL}})
			args := map[string]any{"path": path, "mode": mode}
			plan := tool.PermissionPlan(args, filepath.Dir(path))
			if !strings.Contains(plan.Reason, strings.TrimPrefix(server.URL, "http://")) {
				t.Fatal(plan.Reason)
			}
			if out, err := tool.Execute(ctx, args); err != nil || out.Text != "visible" {
				t.Fatal(out.Text, err)
			}
		})
	}
}

func TestImageUnderstandModesShareDefault(t *testing.T) {
	models := []config.ImageUnderstandConfig{
		{Name: "vision", Model: "one", BaseURL: "https://default.example/v1", Protocol: "openai"},
		{Name: "fast", Model: "two", BaseURL: "https://other.example/v1"},
		{Name: "accurate", Model: "three", BaseURL: "https://ocr.example/v1"},
	}
	tool := NewImageUnderstandTool(models)
	for _, mode := range []string{"fast", "accurate"} {
		args := map[string]any{"mode": mode}
		if m, err := tool.resolveUnderstandModel(args); err != nil || m != models[0] {
			t.Fatalf("mode %s selected %q: %v", mode, m.Name, err)
		}
		args["model"] = "fast"
		if m, err := tool.resolveUnderstandModel(args); err != nil || m != models[1] {
			t.Fatalf("explicit model %q: %v", m.Name, err)
		}
	}
	if _, err := NewImageUnderstandTool(nil).resolveUnderstandModel(nil); err == nil {
		t.Fatal("accepted empty configuration")
	}
}

func TestImageUnderstandToolStreamingOnlyEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body["stream"] != true {
			http.Error(w, "Non-stream chat request is currently not supported", http.StatusBadRequest)
			return
		}
		if body["model"] != "glm-5.3-flash" {
			t.Errorf("unexpected model: %v", body["model"])
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"private reasoning\"}}]}\n\n" +
			"data: {\"choices\":[{\"delta\":{\"content\":\"red and \"}}]}\n\n" +
			"data: {\"choices\":[{\"delta\":{\"content\":\"blue\"}}]}\n\n" +
			"data: [DONE]\n\n"))
	}))
	defer server.Close()
	ctx, path := imageUnderstandTestContext(t)
	tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{{
		Name: "accurate", Provider: "tencent", Model: "glm-5.3-flash", BaseURL: server.URL,
	}})
	output, err := tool.Execute(ctx, map[string]any{"path": path, "mode": "accurate"})
	if err != nil {
		t.Fatal(err)
	}
	if output.Text != "red and blue" {
		t.Fatalf("unexpected output: %q", output.Text)
	}
}

func TestImageUnderstandingStreamErrors(t *testing.T) {
	for _, tc := range []struct {
		name, stream, want string
	}{
		{"provider error", "data: {\"error\":{\"message\":\"denied\"}}\n\n", "denied"},
		{"malformed", "data: invalid\n\n", "decode image model stream"},
		{"empty", "data: [DONE]\n\n", "empty response"},
		{"interrupted", "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n", "before completion"},
		{"oversized", strings.Repeat(": ping\n", (4<<20)/7+1), "response limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := readImageUnderstandingStream(strings.NewReader(tc.stream), nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
}

func TestImageUnderstandingStreamDoneDoesNotWaitForEOF(t *testing.T) {
	r, w := io.Pipe()
	defer testutil.Cleanup(t, r.Close)
	defer testutil.Cleanup(t, w.Close)
	go func() {
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial OCR\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n")
	}()
	done := make(chan error, 1)
	go func() {
		text, err := readImageUnderstandingStream(r, nil)
		if err == nil && !strings.Contains(text, "increase max_tokens") {
			err = fmt.Errorf("missing truncation notice: %s", text)
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("finished stream waited for EOF")
	}
}

func TestImageUnderstandReportsTruncatedJSON(t *testing.T) {
	for _, protocol := range []string{"openai", "anthropic"} {
		t.Run(protocol, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if protocol == "openai" {
					_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"partial OCR"},"finish_reason":"length"}]}`)
				} else {
					_, _ = io.WriteString(w, `{"content":[{"type":"text","text":"partial OCR"}],"stop_reason":"max_tokens"}`)
				}
			}))
			defer server.Close()
			ctx, path := imageUnderstandTestContext(t)
			tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{{Name: "fast", Model: "vision", Protocol: protocol, BaseURL: server.URL}})
			out, err := tool.Execute(ctx, map[string]any{"path": path})
			if err != nil || !strings.Contains(out.Text, "increase max_tokens") {
				t.Fatalf("out=%q err=%v", out.Text, err)
			}
		})
	}
}

func TestImageUnderstandToolRejectsUnknownMode(t *testing.T) {
	tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{{Name: "fast", Model: "vision-1"}})
	_, err := tool.Execute(context.Background(), map[string]any{"path": "image.png", "mode": "turbo"})
	if err == nil || !strings.Contains(err.Error(), `use fast or accurate`) {
		t.Fatalf("expected unknown mode error, got %v", err)
	}
}

func TestPrepareImageForUnderstandingResizesFastMode(t *testing.T) {
	source := image.NewRGBA(image.Rect(0, 0, 2000, 1000))
	source.Set(1999, 999, color.RGBA{R: 255, A: 255})
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, source); err != nil {
		t.Fatal(err)
	}

	got, mediaType, err := prepareImageForUnderstanding(encoded.Bytes(), "image/png", imageUnderstandModeFast)
	if err != nil {
		t.Fatal(err)
	}
	if mediaType != "image/png" {
		t.Fatalf("media type = %q", mediaType)
	}
	config, _, err := image.DecodeConfig(bytes.NewReader(got))
	if err != nil {
		t.Fatal(err)
	}
	if config.Width != 1280 || config.Height != 640 {
		t.Fatalf("resized dimensions = %dx%d, want 1280x640", config.Width, config.Height)
	}

	accurate, accurateType, err := prepareImageForUnderstanding(encoded.Bytes(), "image/png", imageUnderstandModeAccurate)
	if err != nil {
		t.Fatal(err)
	}
	if accurateType != "image/png" || !bytes.Equal(accurate, encoded.Bytes()) {
		t.Fatal("accurate mode did not preserve the original image")
	}
}

func TestFastImageDimensionsRejectDecompressionBomb(t *testing.T) {
	if err := validateFastImageDimensions(100_000, 100_000); err == nil {
		t.Fatal("fast mode accepted image dimensions that could exhaust process memory")
	}
	if err := validateFastImageDimensions(5000, 5000); err != nil {
		t.Fatalf("fast mode rejected a 25 megapixel image: %v", err)
	}
}

func TestImageUnderstandToolAnthropic(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		if got := r.Header.Get("x-api-key"); got != "secret" {
			t.Errorf("unexpected api key: %q", got)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		messages := body["messages"].([]any)
		content := messages[0].(map[string]any)["content"].([]any)
		source := content[1].(map[string]any)["source"].(map[string]any)
		if source["media_type"] != "image/png" || source["data"] == "" {
			t.Fatalf("unexpected image source: %#v", source)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"first"},{"type":"text","text":"second"}]}`))
	}))
	defer server.Close()

	ctx, path := imageUnderstandTestContext(t)
	tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{{
		Name: "fast", Provider: "anthropic", APIKey: "secret", Model: "claude-vision", BaseURL: server.URL,
	}})
	output, err := tool.Execute(ctx, map[string]any{"path": path})
	if err != nil {
		t.Fatal(err)
	}
	if output.Render() != "first\nsecond" {
		t.Fatalf("unexpected output: %q", output.Render())
	}
}

func TestImageUnderstandToolRejectsUnknownModel(t *testing.T) {
	tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{{Name: "known"}})
	_, err := tool.Execute(context.Background(), map[string]any{"path": "image.png", "model": "missing"})
	if err == nil || !strings.Contains(err.Error(), `model "missing" is not configured`) {
		t.Fatalf("expected unknown model error, got %v", err)
	}
}

func TestImageUnderstandMultipleImages(t *testing.T) {
	for _, protocol := range []string{"openai", "anthropic"} {
		t.Run(protocol, func(t *testing.T) {
			ctx, first := imageUnderstandTestContext(t)
			second := filepath.Join(filepath.Dir(first), "second.png")
			secondData := append(append([]byte(nil), testPNG...), '2')
			if err := os.WriteFile(second, secondData, 0600); err != nil {
				t.Fatal(err)
			}
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				var body struct {
					MaxTokens int `json:"max_tokens"`
					Messages  []struct {
						Content []map[string]any `json:"content"`
					} `json:"messages"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				if body.MaxTokens != 2048 {
					t.Errorf("max_tokens=%d", body.MaxTokens)
				}
				content := body.Messages[0].Content
				if len(content) != 5 || content[1]["text"] != "Image 1:" || content[3]["text"] != "Image 2:" {
					t.Errorf("image labels/order missing: %#v", content)
					return
				}
				for i, want := range [][]byte{testPNG, secondData} {
					part := content[2+i*2]
					var encoded string
					if protocol == "openai" {
						encoded = strings.TrimPrefix(part["image_url"].(map[string]any)["url"].(string), "data:image/png;base64,")
					} else {
						encoded = part["source"].(map[string]any)["data"].(string)
					}
					if encoded != base64.StdEncoding.EncodeToString(want) {
						t.Errorf("image %d data/order mismatch", i+1)
					}
				}
				w.Header().Set("Content-Type", "application/json")
				if protocol == "openai" {
					_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"two images"}}]}`))
				} else {
					_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"two images"}]}`))
				}
			}))
			defer server.Close()
			tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{{Name: "accurate", Protocol: protocol, Model: "glm-5.3-flash", BaseURL: server.URL}})
			args := map[string]any{"paths": []any{first, second}, "mode": "accurate", "max_tokens": float64(2048)}
			plan := tool.PermissionPlan(args, filepath.Dir(first))
			if !strings.Contains(plan.Reason, second) {
				t.Fatal("second image missing from approval")
			}
			output, err := tool.Execute(ctx, args)
			if err != nil || output.Text != "two images" || calls != 1 {
				t.Fatalf("output=%q err=%v requests=%d", output.Text, err, calls)
			}
		})
	}
}

func TestImageUnderstandBatchApprovalRejectsChangedSecondImage(t *testing.T) {
	ctx, first := imageUnderstandTestContext(t)
	second := filepath.Join(filepath.Dir(first), "second.png")
	if err := os.WriteFile(second, testPNG, 0600); err != nil {
		t.Fatal(err)
	}
	tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{{Name: "fast", Model: "glm-5.3-flash"}})
	args := map[string]any{"paths": []string{first, second}}
	tool.PermissionPlan(args, filepath.Dir(first))
	if err := os.WriteFile(second, append(append([]byte(nil), testPNG...), '2'), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := tool.Execute(ctx, args)
	if err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("expected changed image rejection, got %v", err)
	}
}

func TestImageUnderstandOutputTokens(t *testing.T) {
	for _, v := range []any{0, -1, 4097, 1.5, "1024"} {
		if _, err := imageUnderstandOutputTokens(map[string]any{"max_tokens": v}); err == nil {
			t.Fatalf("accepted %v", v)
		}
	}
	for _, v := range []any{1, 4096, float64(1024)} {
		if _, err := imageUnderstandOutputTokens(map[string]any{"max_tokens": v}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestImageUnderstandCombinedSizeLimit(t *testing.T) {
	ctx, first := imageUnderstandTestContext(t)
	data := make([]byte, maxImageUnderstandBytes/2+1)
	copy(data, testPNG)
	second := filepath.Join(filepath.Dir(first), "second.png")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{{Name: "accurate", Model: "glm-5.3-flash"}})
	_, err := tool.Execute(ctx, map[string]any{"paths": []string{first, second}, "mode": "accurate"})
	if err == nil || !strings.Contains(err.Error(), "combined images") {
		t.Fatalf("expected batch size rejection, got %v", err)
	}
}

func TestImageUnderstandToolRejectsNonImage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("not an image"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := workspace.WithManager(context.Background(), workspace.New(dir, nil))
	tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{{Name: "fast", Provider: "openai", Model: "vision-1"}})
	_, err := tool.Execute(ctx, map[string]any{"path": path})
	if err == nil || !strings.Contains(err.Error(), "unsupported image type") {
		t.Fatalf("expected image type error, got %v", err)
	}
}

func TestImageUnderstandPermissionPlanNamesFileAndDestination(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sample.png")
	if err := os.WriteFile(path, testPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{{
		Name: "fast", Provider: "openai", Model: "vision-1", BaseURL: "https://vision.example/v1",
	}})
	plan := tool.PermissionPlan(map[string]any{"path": "sample.png"}, dir)
	if plan.Scope != "once" || !strings.Contains(plan.Reason, path) || !strings.Contains(plan.Reason, "vision.example") {
		t.Fatalf("permission plan does not identify one-time file upload: %+v", plan)
	}
}

func TestImageUnderstandRejectsFileChangedAfterPermissionPlan(t *testing.T) {
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"unexpected"}}]}`))
	}))
	defer server.Close()
	ctx, path := imageUnderstandTestContext(t)
	tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{{
		Name: "fast", Provider: "openai", APIKey: "secret", Model: "vision-1", BaseURL: server.URL,
	}})
	args := map[string]any{"path": path}
	tool.PermissionPlan(args, filepath.Dir(path))
	changed := append(append([]byte(nil), testPNG...), byte(1))
	if err := os.WriteFile(path, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := tool.Execute(ctx, args)
	if err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("Execute error = %v", err)
	}
	if called {
		t.Fatal("changed image was sent to the remote model")
	}
}

func TestImageUnderstandToolRejectsInsecureRemoteEndpoint(t *testing.T) {
	ctx, path := imageUnderstandTestContext(t)
	tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{{
		Name: "fast", Provider: "openai", Model: "vision-1", BaseURL: "http://example.com/v1",
	}})
	_, err := tool.Execute(ctx, map[string]any{"path": path})
	if err == nil || !strings.Contains(err.Error(), "requires HTTPS") {
		t.Fatalf("expected insecure endpoint error, got %v", err)
	}
}

func TestImageUnderstandToolDoesNotFollowRedirects(t *testing.T) {
	redirected := false
	destination := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		redirected = true
	}))
	defer destination.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()

	ctx, path := imageUnderstandTestContext(t)
	tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{{
		Name: "fast", Provider: "openai", APIKey: "secret", Model: "vision-1", BaseURL: server.URL,
	}})
	_, err := tool.Execute(ctx, map[string]any{"path": path})
	if err == nil || !strings.Contains(err.Error(), "307") {
		t.Fatalf("expected redirect rejection, got %v", err)
	}
	if redirected {
		t.Fatal("image request followed redirect to an unapproved destination")
	}
}

func TestNativeOpenAIImageCompletionLimit(t *testing.T) {
	ctx, path := imageUnderstandTestContext(t)
	tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{{
		Name: "fast", Protocol: "openai", Model: "o4-mini", BaseURL: "https://api.openai.com/v1",
	}})
	tool.client = &http.Client{Transport: generationTransport(func(req *http.Request) (*http.Response, error) {
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return nil, err
		}
		if body["max_completion_tokens"] != float64(1024) || body["max_tokens"] != nil {
			t.Errorf("completion limit = %v, legacy limit = %v", body["max_completion_tokens"], body["max_tokens"])
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"ok"}}]}`))}, nil
	})}
	out, err := tool.Execute(ctx, map[string]any{"path": path, "max_tokens": 1024})
	if err != nil || out.Text != "ok" {
		t.Fatalf("result = %q, error = %v", out.Text, err)
	}
}

func TestImageUnderstandRetriesOnceOnEmptyResponse(t *testing.T) {
	ctx, path := imageUnderstandTestContext(t)
	attempts := 0
	tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{{
		Name: "fast", Protocol: "openai", Model: "vision-1", BaseURL: "https://api.example.com/v1",
	}})
	tool.client = &http.Client{Transport: generationTransport(func(*http.Request) (*http.Response, error) {
		attempts++
		body := `{"choices":[{"message":{"content":""}}]}`
		if attempts == 2 {
			body = `{"choices":[{"message":{"content":"recovered visual description"}}]}`
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	out, err := tool.Execute(ctx, map[string]any{"path": path, "prompt": "describe"})
	if err != nil || out.Text != "recovered visual description" || attempts != 2 {
		t.Fatalf("attempts=%d text=%q err=%v", attempts, out.Text, err)
	}

	// Persistent empty responses fail after 1 retry (2 total attempts) with a categorized calllog error.
	attempts = 0
	tool.client = &http.Client{Transport: generationTransport(func(*http.Request) (*http.Response, error) {
		attempts++
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":""}}]}`))}, nil
	})}
	_, err = tool.Execute(ctx, map[string]any{"path": path, "prompt": "describe"})
	if err == nil || attempts != 2 {
		t.Fatalf("expected failure after 2 attempts, got attempts=%d err=%v", attempts, err)
	}
	if got := calllog.ErrorSummary(err); got != "empty image model response" {
		t.Fatalf("calllog.ErrorSummary = %q, want %q", got, "empty image model response")
	}
}

func TestImageUnderstandEscalatesMaxTokensOnReasoningExhaustion(t *testing.T) {
	ctx, path := imageUnderstandTestContext(t)
	var seenMaxTokens []int
	tool := NewImageUnderstandTool([]config.ImageUnderstandConfig{{
		Name: "accurate", Protocol: "openai", Model: "glm-5.3-flash", BaseURL: "https://api.example.com/v1",
	}})
	tool.client = &http.Client{Transport: generationTransport(func(req *http.Request) (*http.Response, error) {
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return nil, err
		}
		if raw, ok := body["max_tokens"].(float64); ok {
			seenMaxTokens = append(seenMaxTokens, int(raw))
		}
		respBody := `{"choices":[{"finish_reason":"length","message":{"content":""}}],"usage":{"prompt_tokens":7894,"completion_tokens":2000,"completion_tokens_details":{"reasoning_tokens":2000}}}`
		if len(seenMaxTokens) == 2 {
			respBody = `{"choices":[{"finish_reason":"stop","message":{"content":"visual layout verified"}}],"usage":{"prompt_tokens":7894,"completion_tokens":2400,"completion_tokens_details":{"reasoning_tokens":2000}}}`
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(respBody))}, nil
	})}
	out, err := tool.Execute(ctx, map[string]any{"path": path, "mode": "accurate", "max_tokens": 2000})
	if err != nil || out.Text != "visual layout verified" {
		t.Fatalf("expected escalated retry to succeed, out=%q err=%v", out.Text, err)
	}
	if len(seenMaxTokens) != 2 || seenMaxTokens[0] != 2000 || seenMaxTokens[1] != 4096 {
		t.Fatalf("expected max_tokens escalation 2000 -> 4096, got %v", seenMaxTokens)
	}

	// If escalated retry still exhausts reasoning tokens, report diagnostic error.
	seenMaxTokens = nil
	tool.client = &http.Client{Transport: generationTransport(func(req *http.Request) (*http.Response, error) {
		var body map[string]any
		_ = json.NewDecoder(req.Body).Decode(&body)
		if raw, ok := body["max_tokens"].(float64); ok {
			seenMaxTokens = append(seenMaxTokens, int(raw))
		}
		respBody := `{"choices":[{"finish_reason":"length","message":{"content":""}}],"usage":{"prompt_tokens":7894,"completion_tokens":4096,"completion_tokens_details":{"reasoning_tokens":4096}}}`
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(respBody))}, nil
	})}
	_, err = tool.Execute(ctx, map[string]any{"path": path, "mode": "accurate", "max_tokens": 2000})
	if err == nil || !strings.Contains(err.Error(), "exhausted max_tokens on reasoning") {
		t.Fatalf("expected reasoning-exhaustion error, got %v", err)
	}
	if got := calllog.ErrorSummary(err); got != "empty image model response" {
		t.Fatalf("calllog.ErrorSummary = %q, want %q", got, "empty image model response")
	}
}

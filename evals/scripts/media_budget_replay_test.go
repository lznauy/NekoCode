//go:build ignore

// Run from the repository root: go test -v evals/scripts/media_budget_replay_test.go
package replay_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"nekocode/client/tui/components"
	"nekocode/internal/config"
	utilhttp "nekocode/internal/httpx"
	"nekocode/provider"
	"nekocode/provider/types"
	rt "nekocode/runtime"
	"nekocode/runtime/standard"
)

// Mirror the byte watermark in MiniMax selectRequestImages for this fixture.
// Each historical turn contains one PNG. None reaches the per-image limit.
func bounded(history []types.Message, sizes []int, limit int) []types.Message {
	out := slices.Clone(history)
	budget := limit * 2 / 3
	first, total := 0, 0
	for i, size := range sizes {
		total += size
		if total <= budget {
			continue
		}
		for first < i && total > budget/2 {
			total -= sizes[first]
			out[first].Images = nil
			out[first].Content += " [Earlier image omitted to fit request budget.]"
			first++
		}
	}
	return out
}

func fixture(t *testing.T, transparent bool) ([]types.Message, []int) {
	t.Helper()
	dir := t.TempDir()
	rng := rand.New(rand.NewSource(43))
	var messages []types.Message
	var sizes []int
	for id := 1; id <= 4; id++ {
		img := image.NewRGBA(image.Rect(0, 0, 40, 40))
		for y := range 40 {
			for x := range 40 {
				img.SetRGBA(x, y, color.RGBA{uint8(rng.Intn(256)), uint8(rng.Intn(256)), uint8(rng.Intn(256)), 255})
			}
		}
		img.SetRGBA(0, 0, color.RGBA{R: uint8(id * 17), A: 255})
		if transparent {
			img.SetRGBA(39, 39, color.RGBA{})
		} // Preserve pixel markers through session storage.
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, fmt.Sprintf("%d.png", id))
		if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		messages = append(messages, types.Message{Role: "user", Content: fmt.Sprintf("Frame %d", id), Images: []types.MessageImage{{Path: path}}})
		sizes = append(sizes, base64.StdEncoding.EncodedLen(buf.Len()))
	}
	return messages, sizes
}

// Read only the pixels actually delivered by the native provider client.
// Text labels and omission notes cannot satisfy the evidence check.
func deliveredPixels(body []byte) ([]int, error) {
	var request struct {
		Messages []struct{ Content json.RawMessage }
	}
	if err := json.Unmarshal(body, &request); err != nil {
		return nil, err
	}
	var values []int
	for _, msg := range request.Messages {
		if len(msg.Content) == 0 || msg.Content[0] != '[' {
			continue
		}
		var parts []struct {
			Type     string
			ImageURL struct{ URL string } `json:"image_url"`
			Source   struct{ Data string }
		}
		if err := json.Unmarshal(msg.Content, &parts); err != nil {
			return nil, err
		}
		for _, p := range parts {
			var data string
			switch p.Type {
			case "image_url":
				data = strings.TrimPrefix(p.ImageURL.URL, "data:image/png;base64,")
			case "image":
				data = p.Source.Data
			default:
				continue
			}
			img, err := png.Decode(base64.NewDecoder(base64.StdEncoding, strings.NewReader(data)))
			if err != nil {
				return nil, err
			}
			r, _, _, _ := img.At(0, 0).RGBA()
			values = append(values, int(r>>8))
		}
	}
	return values, nil
}

func TestMediaBudgetReplay(t *testing.T) {
	history, sizes := fixture(t, false)
	for _, proto := range []string{"openai", "anthropic"} {
		for _, tc := range []struct {
			name, question string
			limit          int
			frames, need   []int
		}{
			{"ample", "Compare the first and last frames.", 64000, []int{1, 4}, []int{17, 68}},
			{"latest", "Read the newest frame.", 24000, []int{4}, []int{68}},
			{"earliest", "Read the oldest frame.", 24000, []int{1}, []int{17}},
			{"compare", "Compare the first and last frames.", 24000, []int{1, 4}, []int{17, 68}},
			{"all", "Read all four frames.", 24000, []int{1, 2, 3, 4}, []int{17, 34, 51, 68}},
		} {
			for _, policy := range []string{"original", "preflight", "after-413", "selected"} {
				t.Run(proto+"/"+tc.name+"/"+policy, func(t *testing.T) {
					var receipts []int
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						body, err := io.ReadAll(r.Body)
						if err != nil {
							t.Error(err)
							return
						}
						receipts = append(receipts, len(body))
						if len(body) > tc.limit {
							http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
							return
						}
						values, err := deliveredPixels(body)
						if err != nil {
							t.Error(err)
							http.Error(w, "invalid PNG", http.StatusBadRequest)
							return
						}
						answer := "verified"
						for _, needed := range tc.need {
							if !slices.Contains(values, needed) {
								answer = "missing evidence"
							}
						}
						w.Header().Set("Content-Type", "application/json")
						if proto == "openai" {
							if _, err := fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, answer); err != nil {
								t.Error(err)
							}
						} else {
							if _, err := fmt.Fprintf(w, `{"content":[{"type":"text","text":%q}],"stop_reason":"end_turn"}`, answer); err != nil {
								t.Error(err)
							}
						}
					}))
					defer server.Close()
					c := provider.New(provider.Config{BaseURL: server.URL, Protocol: proto, Model: "vision-fixture", Vision: true})
					original := append(slices.Clone(history), types.Message{Role: "user", Content: tc.question})
					request := original
					if policy == "preflight" {
						request = bounded(original, sizes, tc.limit)
					}
					// Simulate an explicit caller selection. The projection sees frame
					// numbers only. The endpoint verifies independently decoded pixels.
					if policy == "selected" {
						request = slices.Clone(original)
						for i := range history {
							if !slices.Contains(tc.frames, i+1) {
								request[i].Images = nil
								request[i].Content += " [Image outside selected frames.]"
							}
						}
					}
					result, err := c.Chat(t.Context(), request, nil)
					var he *utilhttp.HTTPError
					if policy == "after-413" && errors.As(err, &he) && he.StatusCode == 413 {
						result, err = c.Chat(t.Context(), bounded(original, sizes, tc.limit), nil)
					}
					answer := ""
					if err != nil {
						if !errors.As(err, &he) || he.StatusCode != 413 {
							t.Fatal(err)
						}
						answer = "413"
					} else if len(result.Choices) == 1 {
						answer = result.Choices[0].Message.Content
					}
					want := "verified"
					if tc.name != "ample" {
						switch {
						case policy == "original" || policy == "selected" && tc.name == "all":
							want = "413"
						case policy != "selected" && tc.name != "latest":
							want = "missing evidence"
						}
					}
					wantCalls := 1
					if policy == "after-413" && tc.name != "ample" {
						wantCalls = 2
					}
					if answer != want || len(receipts) != wantCalls {
						t.Fatalf("got %s, request sizes %v; want %s in %d calls", answer, receipts, want, wantCalls)
					}
					for _, m := range history {
						if len(m.Images) != 1 {
							t.Fatal("canonical image lost")
						}
					}
					t.Logf("request bytes=%v, evidence=%s", receipts, answer)
				})
			}
		}
	}
}

func TestForegroundSelectionReachesVisionEndpoint(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	frames, _ := fixture(t, true)
	var refs []rt.ImageAttachment
	for i, frame := range frames {
		refs = append(refs, rt.ImageAttachment{Label: fmt.Sprintf("[Image #%d]", i+1), Path: frame.Images[0].Path})
	}
	editor := components.NewInput(100)
	for i, ref := range refs {
		if i == 3 {
			editor.Update(tea.KeyPressMsg{Code: tea.KeyHome})
		}
		if !editor.AddImage(ref.Path) {
			t.Fatal("could not insert image", ref.Label)
		}
	}
	draft := editor.CaptureDraft()
	if got := draft.Value(); got != "[Image #4][Image #1][Image #2][Image #3]" {
		t.Fatalf("unexpected draft order %q", got)
	}
	var draftRefs []rt.ImageAttachment
	for _, image := range draft.Images() {
		draftRefs = append(draftRefs, rt.ImageAttachment{Label: image.Label, Path: image.Path})
	}
	for _, tc := range []struct {
		name   string
		text   string
		images []rt.ImageAttachment
		want   []int
	}{
		{"subset", "Compare [Image #1] and [Image #4]", refs, []int{17, 68}},
		{"insert_at_front", draft.Value(), draftRefs, []int{68, 17, 34, 51}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					http.Error(w, "body", 400)
					return
				}
				got, err := deliveredPixels(body)
				if err != nil {
					t.Error(err)
					http.Error(w, "pixels", 400)
					return
				}
				t.Logf("native pixel markers=%v", got)
				if !slices.Equal(got, tc.want) {
					t.Errorf("want %v, got %v", tc.want, got)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if _, err := fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"OK\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			vision := true
			cfg := config.Config{Active: "local/test", Providers: []config.ProviderConfig{{Name: "local", Protocol: "openai", BaseURL: server.URL, APIKey: "local-test-fixture-key", Models: []config.ModelDefinition{{Name: "test", Model: "test", Vision: &vision}}}}}
			if err := config.Save(cfg); err != nil {
				t.Fatal(err)
			}
			engine, err := standard.New()
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := engine.Close(); err != nil {
					t.Error(err)
				}
			}()
			id, err := engine.StartRun(t.Context(), rt.Input{Text: tc.text, Images: tc.images, EnsureSessionIdentity: true})
			if err != nil {
				t.Fatal(err)
			}
			if err = engine.WaitRun(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if run, ok := engine.LookupRun(id); !ok || run.Status != rt.RunDone || run.Output != "OK" {
				t.Fatalf("run did not deliver OK: %+v", run)
			}
		})
	}
}

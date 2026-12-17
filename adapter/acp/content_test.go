package acp

import (
	"encoding/base64"
	"os"
	"strings"
	"testing"

	"nekocode/internal/attachment"
)

func TestPromptContent(t *testing.T) {
	text, images, err := promptContent([]contentBlock{
		{Type: "text", Text: "Review this"},
		{Type: "resource_link", Name: "main.go", URI: "file:///repo/main.go", Description: "entrypoint"},
	}, "session-a")
	if err != nil {
		t.Fatal(err)
	}
	want := "Review this\n\n[main.go](file:///repo/main.go) — entrypoint"
	if text != want {
		t.Fatalf("text = %q, want %q", text, want)
	}
	if len(images) != 0 {
		t.Fatalf("images = %#v", images)
	}
}

func TestPromptContentStoresImageBlocks(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	// A minimal PNG header so attachment.SaveImage accepts the payload.
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}
	text, images, err := promptContent([]contentBlock{
		{Type: "text", Text: "看看"},
		{Type: "image", Data: base64.StdEncoding.EncodeToString(png)},
	}, "20261016T000000-000000001")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "[Image #1]") {
		t.Fatalf("text = %q, want image marker", text)
	}
	if len(images) != 1 || images[0].Label != "[Image #1]" {
		t.Fatalf("images = %#v", images)
	}
	if data, err := os.ReadFile(images[0].Path); err != nil || data == nil {
		t.Fatalf("stored image unreadable: %v", err)
	}
	if dir, err := attachment.ImageDir("20261016T000000-000000001"); err != nil {
		t.Fatal(err)
	} else if !strings.HasPrefix(images[0].Path, dir+string(os.PathSeparator)) {
		t.Fatalf("image path = %q, want under %s", images[0].Path, dir)
	}
}

func TestPromptContentRejectsBadImages(t *testing.T) {
	for name, block := range map[string]contentBlock{
		"missing data":   {Type: "image"},
		"invalid base64": {Type: "image", Data: "!!!not-base64!!!"},
	} {
		if _, _, err := promptContent([]contentBlock{block}, "session-a"); err == nil {
			t.Fatalf("%s: image block should be rejected", name)
		}
	}
}

func TestRejectedPromptCleansPreviouslyStoredImages(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const sessionID = "session-1"
	data := base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G', 13, 10, 26, 10})
	if _, _, err := promptContent([]contentBlock{{Type: "image", Data: data}, {Type: "image", Data: "invalid"}}, sessionID); err == nil {
		t.Fatal("invalid image accepted")
	}
	requireNoDraftImages(t, sessionID)
}
func requireNoDraftImages(t *testing.T, id string) {
	t.Helper()
	dir, err := attachment.ImageDir(id)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("unadmitted prompt retained %d images", len(entries))
	}
}

func TestImageLabelsSkipLiteralPromptMarkers(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	image := contentBlock{Type: "image", Data: "iVBORw0KGgo="}
	text, images, err := promptContent([]contentBlock{
		image, {Type: "text", Text: "literal [Image #2]"},
		{Type: "resource_link", Name: "note", URI: "file:///note", Description: "[Image #1]"}, image,
	}, "session-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(images) != 2 || images[0].Label != "[Image #3]" || images[1].Label != "[Image #4]" ||
		text != "[Image #3]\n\nliteral [Image #2]\n\n[note](file:///note) — [Image #1]\n\n[Image #4]" {
		t.Fatalf("ambiguous image labels: %q, %+v", text, images)
	}
}

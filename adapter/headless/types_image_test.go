package headless

import (
	"encoding/json"
	rt "nekocode/runtime"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustFrame(t *testing.T, content string) frame {
	t.Helper()
	var f frame
	raw := `{"type":"user","id":"u1","content":` + content + `}`
	if err := json.Unmarshal([]byte(raw), &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestUserParsesImageBlocks(t *testing.T) {
	f := mustFrame(t, `[
		{"type":"text","text":"看看这个"},
		{"type":"image","path":"uploads/shot.jpg"},
		{"type":"text","text":"再配合说明"}
	]`)
	input, err := f.user()
	if err != nil {
		t.Fatal(err)
	}
	want := "看看这个\n\n[Image #1]\n\n再配合说明"
	if input.text != want {
		t.Fatalf("text = %q, want %q", input.text, want)
	}
	if len(input.images) != 1 || input.images[0].Label != "[Image #1]" || input.images[0].Path != "uploads/shot.jpg" {
		t.Fatalf("images = %#v", input.images)
	}
}

func TestUserPlainStringUnchanged(t *testing.T) {
	f := mustFrame(t, `"just text"`)
	input, err := f.user()
	if err != nil {
		t.Fatal(err)
	}
	if input.text != "just text" || len(input.images) != 0 {
		t.Fatalf("input = %#v", input)
	}
}

func TestUserRejectsBadBlocks(t *testing.T) {
	for name, content := range map[string]string{
		"unknown type":  `[{"type":"audio","path":"x"}]`,
		"image no path": `[{"type":"image"}]`,
	} {
		f := mustFrame(t, content)
		if _, err := f.user(); err == nil {
			t.Fatalf("%s: user() should reject %s", name, content)
		}
	}
}

func TestResolveWithinCWD(t *testing.T) {
	base := "/app/workspace/chat-1"
	// Relative paths anchor at the working directory.
	if got, err := resolveWithinCWD(base, "uploads/shot.jpg"); err != nil || got != base+"/uploads/shot.jpg" {
		t.Fatalf("relative resolve = %q err=%v", got, err)
	}
	// Absolute paths inside the base pass through.
	if got, err := resolveWithinCWD(base, base+"/img.png"); err != nil || got != base+"/img.png" {
		t.Fatalf("absolute inside = %q err=%v", got, err)
	}
	// Escapes are rejected — relative and absolute alike.
	for name, path := range map[string]string{
		"traversal":  "../../../etc/passwd",
		"abs escape": "/etc/passwd",
		"empty":      "  ",
	} {
		if _, err := resolveWithinCWD(base, path); err == nil {
			t.Fatalf("%s: path %q must be rejected", name, path)
		}
	}
}

func TestResolveImagePathWithAttachmentDir(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "workspace")
	attDir := filepath.Join(root, "attachments")
	outside := filepath.Join(root, "secret")
	for _, dir := range []string{cwd, attDir, outside} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	img := filepath.Join(attDir, "01-shot.png")
	if err := os.WriteFile(img, []byte("png"), 0600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "key.png")
	if err := os.WriteFile(secret, []byte("secret"), 0600); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(attDir, "link.png")
	if err := os.Symlink(secret, escapeLink); err != nil {
		t.Fatal(err)
	}

	// Absolute path inside attachmentDir is accepted.
	if got, err := resolveImagePath(cwd, attDir, img); err != nil || got != img {
		t.Fatalf("attachmentDir image = %q err=%v", got, err)
	}
	// Relative path inside cwd still resolves against cwd.
	if got, err := resolveImagePath(cwd, attDir, "sub/a.png"); err != nil || got != filepath.Join(cwd, "sub/a.png") {
		t.Fatalf("cwd relative = %q err=%v", got, err)
	}
	// Escapes from attachmentDir (symlink, traversal, sibling dir) are rejected.
	for name, path := range map[string]string{
		"symlink escape":     escapeLink,
		"outside abs":        secret,
		"relative traversal": "../attachments/01-shot.png",
		"no attachment dir":  img,
	} {
		dir := attDir
		if name == "no attachment dir" {
			dir = ""
		}
		if _, err := resolveImagePath(cwd, dir, path); err == nil {
			t.Fatalf("%s: path %q must be rejected", name, path)
		}
	}
}

func TestImagePathCountsAgainstQueueBudget(t *testing.T) {
	path := strings.Repeat("a", 512)
	f := mustFrame(t, `[{"type":"image","path":"`+path+`"}]`)
	input, err := f.user()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := input.queuedBytes(), len(input.id)+len(input.text)+len(input.images[0].Label)+len(path); got != want {
		t.Fatalf("bytes=%d want=%d", got, want)
	}
	blocks := strings.Repeat(`{"type":"image","path":"img"},`, rt.MaxImageAttachments) + `{"type":"image","path":"img"}`
	if _, err := mustFrame(t, "["+blocks+"]").user(); err == nil {
		t.Fatal("accepted too many images")
	}
}

func TestUserImageLabelsSkipLiteralPromptMarkers(t *testing.T) {
	f := mustFrame(t, `[{"type":"image","path":"a.png"},{"type":"text","text":"literal [Image #1] and [Image #3]"},{"type":"image","path":"b.png"}]`)
	input, err := f.user()
	if err != nil {
		t.Fatal(err)
	}
	if len(input.images) != 2 || input.images[0].Label != "[Image #2]" || input.images[1].Label != "[Image #4]" ||
		input.text != "[Image #2]\n\nliteral [Image #1] and [Image #3]\n\n[Image #4]" {
		t.Fatalf("ambiguous image labels: %+v", input)
	}
}

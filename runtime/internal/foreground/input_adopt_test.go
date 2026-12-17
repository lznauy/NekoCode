package foreground

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"nekocode/agent/mode"
	"nekocode/internal/attachment"
	utilfs "nekocode/internal/fs"
	"nekocode/internal/testutil"
	"nekocode/runtime/api"
	"nekocode/runtime/internal/core"
	"nekocode/runtime/internal/testsupport"
)

// TestAdoptImageAttachments verifies the connector→session-storage adoption:
// temp-dir downloads move into the session image dir (and the source copy is
// removed), files already in session storage pass through, and a missing
// session leaves everything untouched.
func TestAdoptImageAttachments(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	sessionID := "20261015T000000-000000001"
	r := &Runtime{}
	r.services.Sessions.CurrentSessionID = func() string { return sessionID }
	dir, err := attachment.ImageDir(sessionID)
	if err != nil {
		t.Fatal(err)
	}

	input := core.Input{
		Text:   "[Image #7]",
		Images: []core.ImageAttachment{{Label: "[Image #7]", Path: "/nonexistent/missing.png"}},
	}

	// Unreadable source passes through untouched.
	got := mustAdoptImages(t, r, input)
	if got.Images[0].Path != "/nonexistent/missing.png" {
		t.Fatalf("unreadable source should pass through, got %q", got.Images[0].Path)
	}

	// A temp-dir download is adopted into session storage and the source
	// file is removed.
	src, err := os.CreateTemp("", "nekocode-feishu-*.png")
	if err != nil {
		t.Fatal(err)
	}
	// A minimal PNG header so attachment.SaveImage accepts it.
	if _, err := src.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}); err != nil {
		t.Fatal(err)
	}
	srcPath := src.Name()
	t.Cleanup(func() { _ = os.Remove(srcPath) })
	_ = src.Close()

	input.Images = []core.ImageAttachment{{Label: "[Image #7]", Path: srcPath, Release: func() { _ = os.Remove(srcPath) }}}
	got = mustAdoptImages(t, r, input)
	stored := got.Images[0].Path
	if !strings.HasPrefix(stored, dir+string(os.PathSeparator)) {
		t.Fatalf("adopted path = %q, want under %s", stored, dir)
	}
	if got.Images[0].Release != nil {
		t.Fatal("adopted image retained source cleanup ownership")
	}
	if _, err := os.Stat(stored); err != nil {
		t.Fatalf("adopted file unreadable: %v", err)
	}
	if _, err := os.Stat(srcPath); !os.IsNotExist(err) {
		t.Fatalf("temp source should be removed after adoption, stat err = %v", err)
	}

	// Files already inside session storage pass through unchanged.
	existing := filepath.Join(dir, "existing.png")
	got = mustAdoptImages(t, r, core.Input{
		Text:   "[Image #7]",
		Images: []core.ImageAttachment{{Label: "[Image #7]", Path: existing}},
	})
	if got.Images[0].Path != existing {
		t.Fatalf("in-storage file should pass through, got %q", got.Images[0].Path)
	}

	// Without a session nothing is adopted (vision-native delivery still
	// reads the original path).
	r.services.Sessions.CurrentSessionID = func() string { return "" }
	got = mustAdoptImages(t, r, core.Input{
		Text:   "[Image #7]",
		Images: []core.ImageAttachment{{Label: "[Image #7]", Path: "/tmp/whatever.png"}},
	})
	if got.Images[0].Path != "/tmp/whatever.png" {
		t.Fatalf("no-session adoption should be a no-op, got %q", got.Images[0].Path)
	}
}

func TestAdoptPreservesUserWorkspaceImage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	source := filepath.Join(t.TempDir(), "logo.png")
	if err := os.WriteFile(source, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}, 0600); err != nil {
		t.Fatal(err)
	}
	r := &Runtime{}
	r.services.Sessions.CurrentSessionID = func() string { return "session_1" }
	got := mustAdoptImages(t, r, core.Input{Text: "[Image #1]", Images: []core.ImageAttachment{{Label: "[Image #1]", Path: source}}})
	if got.Images[0].Path == source {
		t.Fatal("source was not adopted")
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("user source removed: %v", err)
	}
}

func TestAdoptRetainsSourceOwnershipOnFailure(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	source := filepath.Join(t.TempDir(), "invalid.png")
	if err := os.WriteFile(source, []byte("not an image"), 0600); err != nil {
		t.Fatal(err)
	}
	released := false
	input := core.Input{Text: "[Image #1]", Images: []core.ImageAttachment{{Label: "[Image #1]", Path: source, Release: func() { released = true }}}}
	r := &Runtime{}
	for _, session := range []string{"", "session_1"} {
		r.services.Sessions.CurrentSessionID = func() string { return session }
		got := mustAdoptImages(t, r, input)
		if got.Images[0].Path != source || got.Images[0].Release == nil || released {
			t.Fatal("unsuccessful adoption released ownership")
		}
	}
}

func TestOneShotDownloadRequiresDurableAdoption(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "broken.png")
	if err := os.WriteFile(path, []byte("invalid image"), 0600); err != nil {
		t.Fatal(err)
	}
	r := &Runtime{}
	for _, sessionID := range []string{"", "session_1"} {
		r.services.Sessions.CurrentSessionID = func() string { return sessionID }
		_, finish, err := r.stageImageAttachments(t.Context(), core.Input{Text: "[Image #1]", Images: []core.ImageAttachment{{Label: "[Image #1]", Path: path, DiscardOnReject: true}}})
		finish(false)
		if err == nil {
			t.Fatalf("download without durable copy accepted in session %q", sessionID)
		}
	}
}

func TestImageCleanupOwnershipDoesNotSurviveJSON(t *testing.T) {
	original := core.ImageAttachment{Label: "image", Path: "/tmp/source.png", DiscardOnReject: true, Release: func() { t.Fatal("unexpected release") }}
	data, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	var replay core.ImageAttachment
	if err := json.Unmarshal(data, &replay); err != nil {
		t.Fatal(err)
	}
	if replay.Release != nil || replay.DiscardOnReject {
		t.Fatal("replay acquired cleanup ownership")
	}
	if string(data) != `{"label":"image","path":"/tmp/source.png"}` {
		t.Fatalf("unexpected wire image: %s", data)
	}
}

func mustAdoptImages(t *testing.T, r *Runtime, input core.Input) core.Input {
	t.Helper()
	adopted, finish, err := r.stageImageAttachments(context.Background(), input)
	finish(err == nil)
	if err != nil {
		t.Fatal(err)
	}
	return adopted
}

func TestAdoptRejectsOversizedSourceBeforeCopying(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	source := filepath.Join(t.TempDir(), "large.png")
	file, err := os.Create(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(attachment.MaxImageBytes + 1); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	_ = file.Close()
	r := &Runtime{}
	r.services.Sessions.CurrentSessionID = func() string { return "session_1" }
	released := false
	_, finish, err := r.stageImageAttachments(t.Context(), core.Input{Text: "image", Images: []core.ImageAttachment{{Label: "image", Path: source, Release: func() { released = true }}}})
	finish(false)
	if !errors.Is(err, utilfs.ErrFileTooLarge) || released {
		t.Fatalf("oversized source: %v, released=%v", err, released)
	}
}

func TestRejectedImageBatchRollsBackAllCopies(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	png := filepath.Join(tmp, "a.png")
	if err := os.WriteFile(png, []byte{0x89, 'P', 'N', 'G', 13, 10, 26, 10}, 0600); err != nil {
		t.Fatal(err)
	}
	large, err := os.Create(filepath.Join(tmp, "b.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err = large.Truncate(attachment.MaxImageBytes + 1); err != nil {
		t.Fatal(err)
	}
	if err = large.Close(); err != nil {
		t.Fatal(err)
	}
	run := false
	b := &sessionCommandRunner{current: "session_1", testBot: testBot{run: func(_ string, _ api.RunHost) (string, error) { run = true; return "ok", nil }}}
	s := sessionRunnerServices(b)
	r := New(b, s)
	defer testutil.Cleanup(t, r.Close)
	dir, err := attachment.ImageDir("session_1")
	if err != nil {
		t.Fatal(err)
	}
	r.events.AddOrderedObserver(func(ev core.Event) {
		if ev.Type == core.EventRunFailed {
			if saved, err := os.ReadDir(dir); len(saved) != 0 || err != nil && !os.IsNotExist(err) {
				t.Errorf("failure published with unaccepted files: count=%d err=%v", len(saved), err)
			}
		}
	})
	id, err := r.StartRun(t.Context(), core.Input{Text: "review [Image #1] and [Image #2]", Images: []core.ImageAttachment{{Label: "[Image #1]", Path: png, Release: func() { _ = os.Remove(png) }}, {Label: "[Image #2]", Path: large.Name()}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = r.WaitRun(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	if run {
		t.Fatal("unexpected model invocation")
	}
	accepted := len(r.events.History(core.EventFilter{RunID: id, Types: []core.EventType{core.EventInputAccepted}}))
	saved, _ := os.ReadDir(dir)
	if _, err = os.Stat(png); err != nil || accepted != 0 || len(saved) != 0 {
		t.Fatalf("rejected batch: source stat=%v, accepted=%d, stored copies=%d", err, accepted, len(saved))
	}
}

func TestCancelAfterStagingDiscardsOnlySessionCopy(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "image.png")
	if err := os.WriteFile(path, []byte{0x89, 'P', 'N', 'G', 13, 10, 26, 10}, 0600); err != nil {
		t.Fatal(err)
	}
	b := &sessionCommandRunner{current: "session_1", testBot: testBot{run: func(string, api.RunHost) (string, error) { t.Error("unaccepted image reached model"); return "", nil }}}
	services := sessionRunnerServices(b)
	services.Modes = testsupport.Services(t.TempDir()).Modes
	services.Modes.Current = func() mode.ID { return mode.Standard }
	staged, finish := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(finish) })
	services.Modes.Resolve = func(string) (mode.Snapshot, error) {
		close(staged)
		<-finish
		d, err := mode.Resolve(mode.Standard)
		return d.Snapshot, err
	}
	r := New(b, services)
	defer testutil.Cleanup(t, r.Close)
	defer unblock()
	id, err := r.StartRun(t.Context(), core.Input{Text: "review [Image #1]", Images: []core.ImageAttachment{{Label: "[Image #1]", Path: path, Release: func() { _ = os.Remove(path) }}}})
	if err != nil {
		t.Fatal(err)
	}
	testsupport.Await(t, staged)
	dir, err := attachment.ImageDir("session_1")
	if err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatalf("staged images=%v err=%v", files, err)
	}
	if err = r.CancelRun(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	unblock()
	if err = r.WaitRun(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	files, err = os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) || len(files) != 0 {
		t.Fatalf("leftover images=%v err=%v", files, err)
	}
	if _, err = os.Stat(path); err != nil {
		t.Fatalf("lost source: %v", err)
	}
}

func TestStartRunStagesOnlyImagesBoundToVisibleInput(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	src := t.TempDir()
	refs := make([]core.ImageAttachment, 4)
	releases := make([]int, len(refs))
	for i := range refs {
		path := filepath.Join(src, fmt.Sprintf("frame-%d.png", i+1))
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		img := image.NewGray(image.Rect(0, 0, 1, 1))
		img.Pix[0] = byte(i + 1)
		if err := png.Encode(f, img); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		refs[i] = core.ImageAttachment{Label: fmt.Sprintf("[Image #%d]", i+1), Path: path, DiscardOnReject: i == 1, Release: func() { releases[i]++ }}
	}
	var delivered []int
	var labels []string
	b := &sessionCommandRunner{current: "session_1", testBot: testBot{run: func(_ string, host api.RunHost) (string, error) {
		for _, ref := range host.(api.RunImageSource).RunImages() {
			data, err := os.ReadFile(ref.Path)
			if err != nil {
				return "", err
			}
			img, err := png.Decode(bytes.NewReader(data))
			if err != nil {
				return "", err
			}
			v, _, _, _ := img.At(0, 0).RGBA()
			delivered = append(delivered, int(v>>8))
			labels = append(labels, ref.Label)
		}
		return "ok", nil
	}}}
	r := New(b, sessionRunnerServices(b))
	defer testutil.Cleanup(t, r.Close)
	id, err := r.StartRun(t.Context(), core.Input{Text: "Compare [Image #1] and [Image #4]", ModelPromptSuffix: " (system note mentions [Image #3])", Images: refs})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.WaitRun(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	events := r.events.History(core.EventFilter{RunID: id, Types: []core.EventType{core.EventInputAccepted}})
	if len(events) != 1 {
		t.Fatalf("accepted events=%d", len(events))
	}
	var accepted []string
	for _, ref := range events[0].Payload.(core.MessagePayload).Images {
		accepted = append(accepted, ref.Label)
	}
	dir, err := attachment.ImageDir("session_1")
	if err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("accepted=%v native pixels=%v stored=%d releases=%v", accepted, delivered, len(files), releases)
	if !slices.Equal(accepted, []string{"[Image #1]", "[Image #4]"}) || !slices.Equal(labels, accepted) || !slices.Equal(delivered, []int{1, 4}) || len(files) != 2 || !slices.Equal(releases, []int{1, 1, 0, 1}) {
		t.Fatal("selected images, storage or ownership differ")
	}
}

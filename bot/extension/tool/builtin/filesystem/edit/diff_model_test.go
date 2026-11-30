package edit

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"nekocode/bot/extension/tool/builtin/diff"
	"nekocode/bot/extension/tool/builtin/filesystem/testutil"
	"nekocode/util/secrets"
)

func TestEditPreviewRendersTheSameHunks(t *testing.T) {
	hunks := diff.ComputeDiff("one\ntwo\n", "one\n@@:header\n---", diff.DefaultContext)
	preview := renderEditPreview("file.txt", hunks, 2)
	text, payload, found := strings.Cut(preview, "\n---\n"+structuredDiffMarker)
	if !found || text != "(2 replacements)\n"+strings.TrimRight(diff.RenderHunks(hunks), "\n") {
		t.Fatalf("unexpected text preview: %q", text)
	}
	data, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		t.Fatal(err)
	}
	var model structuredDiff
	if err := json.Unmarshal(data, &model); err != nil {
		t.Fatal(err)
	}
	want := []structuredDiffLine{{"ctx", 1, "one"}, {"del", 2, "two"}, {"add", 2, "@@:header"}, {"add", 3, "---"}, {"fold", 0, `\ No newline at end of file`}}
	if model.Path != "file.txt" || !slices.Equal(model.Lines, want) {
		t.Fatalf("unexpected structured preview: %+v", model)
	}
	if got := renderEditPreview("file.txt", nil, 0); got != diff.NoChanges {
		t.Fatalf("empty preview: %q", got)
	}
}

func TestEditPreviewProtectsCredentialsInBothRepresentations(t *testing.T) {
	const token = "synthetic-preview-edit-credential\r\nsecond-synthetic-token-line"
	secrets.Register(token)
	root := testutil.SetupTemp(t)
	path := filepath.Join(root, "settings.txt")
	body := "token=" + token + "\nlabel=old\n"
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	preview := new(EditTool).PreviewContext(testutil.Context(root), map[string]any{"path": path, "oldString": "label=old", "newString": "label=new"})
	plain, encoded, ok := strings.Cut(preview, "\n---\n"+structuredDiffMarker)
	data, err := base64.StdEncoding.DecodeString(encoded)
	if !ok || err != nil {
		t.Fatalf("invalid structured preview: %v", err)
	}
	for _, view := range []string{plain, string(data)} {
		if strings.Contains(view, "synthetic-preview-edit-credential") || strings.Contains(view, "second-synthetic-token-line") || !strings.Contains(view, secrets.Replacement) || !strings.Contains(view, "label=new") {
			t.Fatal("preview did not retain the intended change with its surrounding credential redacted")
		}
	}
}

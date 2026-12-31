package toolutil

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/tools/workspace"
)

func TestOutsideWorkspaceErrorSummarizesFileOnlyGrants(t *testing.T) {
	primary := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	imgDir := t.TempDir()
	var extras []workspace.Root
	for i := range 20 {
		img := filepath.Join(imgDir, fmt.Sprintf("paste-%02d.png", i))
		extras = append(extras, workspace.Root{Path: img, Access: workspace.AccessReadOnly, FileOnly: true})
	}
	manager := workspace.New(primary, extras)
	ctx := workspace.WithManager(context.Background(), manager)
	_, err := ValidatePathReadableContext(ctx, outside)
	if err == nil {
		t.Fatal("expected outside readable workspaces error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "(+20 file grants)") {
		t.Fatalf("expected summarized file grants in error, got: %s", msg)
	}
	if strings.Contains(msg, "paste-00.png") || strings.Contains(msg, "paste-19.png") {
		t.Fatalf("single-file image grants should not flood workspace error: %s", msg)
	}
}

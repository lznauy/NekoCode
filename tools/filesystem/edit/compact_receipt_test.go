package edit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	textutil "nekocode/internal/text"
	"nekocode/tools/core"
	"nekocode/tools/execution"
	"nekocode/tools/filesystem/testutil"
)

func TestLargeEditPreservesFullDiffAndRetainsReadIDForChainedEdits(t *testing.T) {
	root := testutil.SetupTemp(t)
	state := execution.NewExecutionState()
	state.OutputStore = core.NewOutputStore(filepath.Join(t.TempDir(), "outputs"))
	ctx := execution.WithExecutionState(testutil.Context(root), state)

	path := filepath.Join(root, "report.html")
	initial := "<section>intro</section>\n<!-- INSERT:NEXT -->\n<footer>end</footer>\n"
	if err := os.WriteFile(path, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	readID := state.Reads.Record(path, []byte(initial), initial)
	state.Reads.Observe(map[string]string{readID: textutil.NormalizeTerminalOutput(initial)})

	// Insert a >20 KiB HTML section (reproducing real-session #491/#741/#1260/#1348).
	largeSection := strings.Repeat("<p>architecture deep-dive paragraph with detailed analysis</p>\n", 360)
	firstOut, err := (&EditTool{}).Execute(ctx, map[string]any{
		"path":      path,
		"oldString": "<!-- INSERT:NEXT -->",
		"newString": largeSection + "<!-- INSERT:NEXT -->",
	})
	if err != nil {
		t.Fatalf("first large edit failed: %v", err)
	}
	if !firstOut.Artifact.FullDiff || firstOut.Artifact.Path == "" {
		t.Fatalf("expected FullDiff artifact for large edit, got %+v", firstOut.Artifact)
	}
	if firstOut.DisplayDiff == "" {
		t.Fatal("expected DisplayDiff to be populated for UI completion event")
	}
	rendered := firstOut.Render()
	if len(rendered) >= editEchoLimitBytes || strings.Contains(rendered, "truncated") {
		t.Fatalf("expected compact non-truncated receipt, got len=%d: %s", len(rendered), rendered)
	}
	rawDiff, err := os.ReadFile(firstOut.Artifact.Path)
	if err != nil || !strings.Contains(string(rawDiff), "architecture deep-dive paragraph") {
		t.Fatalf("full diff artifact missing edit content: err=%v len=%d", err, len(rawDiff))
	}

	// Pass through executor's MaxOutputBytes bounding and ObserveReadContext.
	bounded, err := state.OutputStore.BoundOutput(firstOut, core.MaxOutputBytes)
	if err != nil {
		t.Fatalf("BoundOutput failed: %v", err)
	}
	if bounded.Render() != rendered {
		t.Fatalf("compact edit receipt was modified by MaxOutputBytes bounding:\ngot:  %q\nwant: %q", bounded.Render(), rendered)
	}
	state.Reads.Observe(map[string]string{firstOut.ReadID: textutil.NormalizeTerminalOutput(bounded.Render())})

	// Second edit immediately after the large edit must succeed using the delivered ReadID.
	secondOut, err := (&EditTool{}).Execute(ctx, map[string]any{
		"path":      path,
		"oldString": "<footer>end</footer>",
		"newString": "<footer>updated</footer>",
	})
	if err != nil {
		t.Fatalf("chained edit after large edit failed (ReadID regression): %v", err)
	}
	if secondOut.ReadID == "" {
		t.Fatal("second edit missing ReadID")
	}

	// External mutation must still be rejected by read-before-write safety.
	state.Reads.Observe(map[string]string{secondOut.ReadID: textutil.NormalizeTerminalOutput(secondOut.Render())})
	if err := os.WriteFile(path, []byte("externally mutated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (&EditTool{}).Execute(ctx, map[string]any{
		"path":      path,
		"oldString": "externally mutated",
		"newString": "overwrite",
	}); err == nil || !strings.Contains(err.Error(), "file changed since its delivered read") {
		t.Fatalf("external change must still be rejected, got: %v", err)
	}
}

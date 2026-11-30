package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunPluginJSLoadsPath(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "hook.js"), []byte(`
		hook = function(event) {
			return { decision: { action: "reject", reason: event.error ? "failed" : "ok" } };
		}
	`), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := runPluginJS(root, Event{Error: true}, hookAction{Type: "js", Path: "hook.js"})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Decision == nil {
		t.Fatalf("result = %+v, want require tool", got)
	}
	if got.Decision.Action != "reject" || got.Decision.Reason != "failed" {
		t.Fatalf("require tool = %+v", got.Decision)
	}
}

func TestRunPluginJSRejectsPathTraversal(t *testing.T) {
	_, err := runPluginJS(t.TempDir(), Event{}, hookAction{Type: "js", Path: "../hook.js"})
	if err == nil {
		t.Fatal("path traversal should fail")
	}
}

func TestRunPluginJSConsoleLogBecomesDiagnosticHintWithoutResult(t *testing.T) {
	got, err := runPluginJS(t.TempDir(), Event{}, hookAction{
		Type: "js",
		Code: `console.log("state", 3)`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || len(got.Hints) == 0 {
		t.Fatalf("result = %+v, want console hint", got)
	}
	if got.Hints[0].Type != "plugin_console" || !strings.Contains(got.Hints[0].Content, "[log] state 3") {
		t.Fatalf("hint = %+v", got.Hints[0])
	}
}

func TestRunPluginJSReadFileIsLimitedToPluginRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "config.json"), []byte(`{"mode":"strict"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := runPluginJS(root, Event{}, hookAction{
		Type: "js",
		Code: `hook = function() {
			var cfg = JSON.parse(readFile("config.json"));
			return { hints:[{ type: "config", content: cfg.mode }] };
		}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || len(got.Hints) == 0 || got.Hints[0].Content != "strict" {
		t.Fatalf("result = %+v, want config hint", got)
	}

	_, err = runPluginJS(root, Event{}, hookAction{
		Type: "js",
		Code: `readFile("../outside.txt")`,
	})
	if err == nil {
		t.Fatal("readFile path traversal should fail")
	}
}

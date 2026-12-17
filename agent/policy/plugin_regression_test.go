package policy

import (
	"os"
	"path/filepath"
	"testing"

	"nekocode/internal/testutil"
)

func TestPluginEntriesWithSameMatcherAllRun(t *testing.T) {
	root := t.TempDir()
	config := `{"version":1,"PreToolUse":[{"matcher":"write","hooks":[{"type":"js","code":"({hints:[{content:'first'}]})"}]},{"matcher":"write","hooks":[{"type":"js","code":"({hints:[{content:'second'}]})"}]}]}`
	if err := os.WriteFile(filepath.Join(root, "hooks.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	hooks, err := LoadPluginHooks(root, "hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	p := New()
	for _, h := range hooks {
		testutil.Check(t, p.Register(h))
	}
	got := p.BeforeTool(ToolRequest{Name: "write"})
	if len(got) != 2 || got[0].Hints[0].Content != "first" || got[1].Hints[0].Content != "second" {
		t.Fatalf("results = %+v; want both entries in order", got)
	}
}

func TestPluginJSReadsPreviousStateAndEvent(t *testing.T) {
	root := t.TempDir()
	config := `{"version":1,"PreToolUse":[{"matcher":"write","hooks":[{"type":"js","code":"hook = function(e) { var n = (e.state.ints.count || 0) + 1; return {state_patch:{ints:{count:n}},hints:[{content:e.args.path + ':' + n + ':' + e.pluginRoot}]}; }"}]}]}`
	if err := os.WriteFile(filepath.Join(root, "hooks.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	hooks, err := LoadPluginHooks(root, "hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	p := New()
	for _, h := range hooks {
		testutil.Check(t, p.Register(h))
	}
	for _, want := range []string{"main.go:1:" + root, "main.go:2:" + root} {
		got := p.BeforeTool(ToolRequest{Name: "write", Args: map[string]any{"path": "main.go"}})
		if len(got) != 1 || len(got[0].Hints) == 0 || got[0].Hints[0].Content != want {
			t.Fatalf("results = %+v; want %q", got, want)
		}
	}
	p.ResetRun()
	got := p.BeforeTool(ToolRequest{Name: "write", Args: map[string]any{"path": "main.go"}})
	if len(got) != 1 || len(got[0].Hints) == 0 || got[0].Hints[0].Content != "main.go:1:"+root {
		t.Fatal("state did not reset")
	}
}

func TestPluginExposesModelAndBatchEvents(t *testing.T) {
	root := t.TempDir()
	config := `{"version":1,"PreModel":[{"hooks":[{"type":"js","code":"({hints:[{content:'model'}]})"}]}],"PostToolBatch":[{"hooks":[{"type":"js","code":"({hints:[{content:'batch'}]})"}]}]}`
	if err := os.WriteFile(filepath.Join(root, "hooks.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	hooks, err := LoadPluginHooks(root, "hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	p := New()
	for _, h := range hooks {
		testutil.Check(t, p.Register(h))
	}
	if got := p.BeforeModel(); len(got) != 1 || got[0].Hints[0].Content != "model" {
		t.Fatalf("model results: %+v", got)
	}
	if got := p.RecordTools(nil); len(got) != 1 || got[0].Hints[0].Content != "batch" {
		t.Fatalf("batch results: %+v", got)
	}
}

func TestPluginLifecyclePreservesActorIdentity(t *testing.T) {
	root := t.TempDir()
	config := `{"version":1,"SubagentStart":[{"hooks":[{"type":"js","code":"hook = function(e) { return {hints:[{content:e.actor_id}]} }"}]}]}`
	if err := os.WriteFile(filepath.Join(root, "hooks.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	hooks, err := LoadPluginHooks(root, "hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	p := New()
	testutil.Check(t, p.Register(hooks[0]))
	out := Resolve(p.hooks.evaluate(SubagentStart, Facts{ActorID: "child-123"}))
	if len(out.Hints) != 1 || out.Hints[0].Content != "child-123" {
		t.Fatalf("outcome=%+v", out)
	}
}

func TestPermissionPluginObserversUseV1AndCannotDecide(t *testing.T) {
	root := t.TempDir()
	config := `{"version":1,"PermissionRequest":[{"matcher":"shell","mode":"observer","hooks":[{"type":"js","code":"({state_patch:{strings:{seen:event.args.call_id + ':' + event.actor_id}}})"}]}],"PermissionDenied":[{"matcher":"shell","mode":"observer","hooks":[{"type":"js","code":"({decision:{action:'continue'},state_patch:{strings:{source:event.args.source}}})"}]}]}`
	if err := os.WriteFile(filepath.Join(root, "hooks.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	hooks, err := LoadPluginHooks(root, "hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	gov := New()
	for _, hook := range hooks {
		if err := gov.Register(hook); err != nil {
			t.Fatal(err)
		}
	}
	gov.Observe(t.Context(), PermissionRequest, Facts{ActorID: "child", Tool: ToolFacts{Name: "shell", Args: map[string]any{"call_id": "call"}}})
	gov.Observe(t.Context(), PermissionDenied, Facts{ActorID: "child", Tool: ToolFacts{Name: "shell", Error: true, Args: map[string]any{"source": "rule"}}})
	// Inspect committed observer state, rather than unused hint output.
	requestMemory := gov.hooks.hooks[0].memory
	deniedMemory := gov.hooks.hooks[1].memory
	if requestMemory.strings["seen"] != "call:child" || deniedMemory.strings["source"] != "rule" {
		t.Fatalf("request=%+v denied=%+v", requestMemory, deniedMemory)
	}
}

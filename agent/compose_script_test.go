package agent

import (
	"strings"
	"testing"

	"nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/internal/testutil"
	"nekocode/tools/catalog"
	"nekocode/tools/core"
	"nekocode/tools/workspace"
)

func TestComposeNamedScript(t *testing.T) {
	const manifest = `compose_scripts:
  echo:
    description: Return input as text
    code: return input
  invalid:
    description: Invalid script
    code: return (;
  fail:
    description: Throw before saving
    code: throw Error(input); return ""
  inspect:
    description: Inspect input binding
    code: return JSON.stringify([this === undefined, arguments.length, typeof input, input.length])
  lookup:
    description: Read the value in the specified file
    code: return tools.readJSON(input).value
  budget:
    description: Report remaining budget
    code: return String(tools.remainingCalls())
`
	for _, enabled := range []bool{false, true} {
		box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(writeComposeFiles(t, map[string]string{"item.json": `{"value":"ready"}`}), nil)})
		defer testutil.Cleanup(t, box.Close)
		names := []string{"compose", "read"}
		extra := ""
		if enabled {
			extra = manifest
		}
		installComposeTestRole(t, box, "", false, names, extra)
		a := New(t.Context(), Config{Tools: box.Registry, Policy: policy.New()})
		a.Executor().RestrictToRole(names)
		run := func(args map[string]any) core.ToolCallResult {
			_, rs, _ := a.toolRunner.dispatchToolCalls(t.Context(), []core.ToolCallItem{{ID: "call", Name: "compose", Args: args}}, nil)
			return rs[0]
		}
		if r := run(map[string]any{"code": "return JSON.stringify([this === undefined, arguments.length, typeof input])"}); r.Error != "" || r.Output != `[true,0,"undefined"]` {
			t.Fatal(r)
		}
		r := run(map[string]any{"script": "lookup", "input": "item.json"})
		if !enabled {
			if r.Error == "" || len(r.Evidence.Children) != 0 {
				t.Fatal(r)
			}
			continue
		}
		if r.Error != "" || r.Output != "ready" || len(r.Evidence.Children) != 1 {
			t.Fatal(r)
		}
		for _, input := range []string{"蓝\"\n');return 42;//", "a\x00b\u2028😀", ""} {
			if r := run(map[string]any{"script": "echo", "input": input}); r.Error != "" || r.Output != input {
				t.Fatal(r)
			}
		}
		for _, args := range []map[string]any{{"script": "inspect"}, {"script": "inspect", "input": ""}} {
			if r := run(args); r.Error != "" || r.Output != `[true,1,"string",0]` {
				t.Fatal(r)
			}
		}
		if r := run(map[string]any{"script": "inspect", "input": strings.Repeat("界", 2730) + "ab"}); r.Error != "" || r.Output != `[true,1,"string",2732]` {
			t.Fatal(r)
		}
		for name, message := range map[string]string{"invalid": "SyntaxError", "fail": "script failed"} {
			r := run(map[string]any{"script": name, "input": "script failed", "save_result": true})
			if !strings.Contains(r.Error, message) || len(r.Evidence.Children) != 0 || r.Artifact.Path != "" {
				t.Fatal(r)
			}
		}
		if r := run(map[string]any{"script": "budget"}); r.Output != "12" {
			t.Fatal(r)
		}
		for _, args := range []map[string]any{{"script": "missing"}, {"script": "lookup", "code": "return 'x'"}, {"script": "lookup", "input": false}, {"script": "lookup", "input": strings.Repeat("x", 8193)}, {"input": "x", "code": "return 'x'"}, {}} {
			if r := run(args); r.Error == "" || len(r.Evidence.Children) != 0 {
				t.Fatal(r)
			}
		}
	}
}

func TestComposeScriptConditions(t *testing.T) {
	const scripts = `compose_scripts:
  lookup:
    description: Lookup the current dataset
    requires_text: 查本期
    input_pattern: 'C[0-9]{4}|a|all'
    code: return tools.readJSON("ledger.json").value
`
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(writeComposeFiles(t, map[string]string{"ledger.json": `{"value":"ok"}`}), nil)})
	defer testutil.Cleanup(t, box.Close)
	names := []string{"compose", "read"}
	installComposeTestRole(t, box, "", false, names, scripts)
	a := New(t.Context(), Config{Context: contextmgr.New(contextmgr.Config{ContextWindow: 64000}), Tools: box.Registry, Policy: policy.New()})
	a.Executor().RestrictToRole(names)
	defer a.setSteeringRun("")
	check := func(input string, allowed bool) {
		t.Helper()
		args := map[string]any{"script": "lookup"}
		if input != "" {
			args["input"] = input
		}
		_, rs, _ := a.toolRunner.dispatchToolCalls(t.Context(), []core.ToolCallItem{{ID: "check", Name: "compose", Args: args}}, nil)
		r := rs[0]
		if allowed {
			if r.Error != "" || r.Output != "ok" || len(r.Evidence.Children) != 1 {
				t.Fatal(r)
			}
		} else if r.Error == "" || len(r.Evidence.Children) != 0 || r.Artifact.Path != "" {
			t.Fatal(r)
		}
	}
	check("C0001", false)
	if err := a.loopRunner.startRun("请查本期数据", nil); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{"", "C0001x", "xall", "C001", "C0001\n"} {
		check(input, false)
	}
	check("C0001", true)
	check("all", true)
	if err := a.TrySteer("改查上期"); err != nil {
		t.Fatal(err)
	}
	if err := a.drainSteering(); err != nil {
		t.Fatal(err)
	}
	check("C0001", false)
	if err := a.loopRunner.startRun("另一个问题", nil); err != nil {
		t.Fatal(err)
	}
	check("C0001", false)
}

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/extension/mcp"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	"nekocode/provider/types"
	"nekocode/tools"
	"nekocode/tools/capability"
	"nekocode/tools/catalog"
	"nekocode/tools/core"
	"nekocode/tools/execution"
	"nekocode/tools/permission"
	"nekocode/tools/toolutil"
	"nekocode/tools/workspace"
)

func TestComposeRolePolicyAndEvidence(t *testing.T) {
	root := writeComposeFiles(t, map[string]string{"start.txt": "active=data.txt", "data.txt": "checked"})
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(root, nil)})
	defer testutil.Cleanup(t, box.Close)
	a := New(t.Context(), Config{Tools: box.Registry, Policy: policy.New()})
	e := a.Executor()
	if slices.ContainsFunc(e.ToolDescriptors(), func(d core.Descriptor) bool { return d.Name == "compose" }) {
		t.Fatal("visible without explicit role")
	}
	run := func(ctx context.Context, code string) core.ToolCallResult {
		return composeResult(a, ctx, code)
	}
	if run(t.Context(), "return 'x'").Error == "" {
		t.Fatal("unbound role could compose")
	}
	e.RestrictToRole([]string{"compose", "read", "grep", "glob"})
	r := run(t.Context(), `const list=tools.glob("*.txt"); const hits=tools.grep("active=", "start.txt"); const file=tools.read("start.txt").split("active=")[1].trim(); return tools.read(file).split("1:")[1].trim();`)
	if r.Output != "checked" || len(r.Evidence.Children) != 4 {
		t.Fatalf("compose returned %q err=%q children=%+v", r.Output, r.Error, r.Evidence.Children)
	}
	for _, child := range r.Evidence.Children {
		if !strings.HasPrefix(child.CallID, "outer/") || len(child.Executions) != 1 || child.ReturnedHash == "" {
			t.Fatalf("invalid receipt: %+v", child)
		}
	}
	r = run(t.Context(), `for(let i=0;i<13;i++)tools.read("data.txt"); return "done"`)
	if !strings.Contains(r.Error, "12 used, 1 requested") || len(r.Evidence.Children) != 12 {
		t.Fatal("call budget", r.Error, len(r.Evidence.Children))
	}
	r = run(t.Context(), `return "a\0b"`)
	if r.Output != "a\x00b" {
		t.Fatalf("lost embedded NUL: %q", r.Output)
	}
	outside := filepath.Join(writeComposeFiles(t, map[string]string{"outside.txt": "private-fixture"}), "outside.txt")
	r = run(t.Context(), fmt.Sprintf("return tools.read(%q)", outside))
	if r.Error == "" || strings.Contains(r.Output, "private-fixture") || len(r.Evidence.Children) != 1 || len(r.Evidence.Children[0].Executions) != 0 {
		t.Fatalf("outside read did not stop before execution: %+v", r)
	}
	e.RestrictToRole([]string{"compose"})
	r = run(t.Context(), `return tools.read("data.txt")`)
	if r.Error == "" || len(r.Evidence.Children) != 1 || r.Evidence.Children[0].NonExecution.Stage != "mode" {
		t.Fatalf("missing denial %+v", r)
	}
	for _, src := range []string{`return 'a'.repeat(4097)`, `return 'a'.repeat(64*1024*1024)`, `return process.env.HOME`, `return tools.write("x","y")`} {
		if run(t.Context(), src).Error == "" {
			t.Fatal("unexpected success", src)
		}
	}
	timed, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if run(timed, `for(;;){} return "unreachable"`).Error == "" || timed.Err() == nil {
		t.Fatal("missing cancellation")
	}
}

func TestComposeDependentReadChain(t *testing.T) {
	files := map[string]string{
		"start.txt": "third.txt", "third.txt": "first.txt", "first.txt": "fourth.txt",
		"fourth.txt": "second.txt", "second.txt": "final-value",
	}
	for path, next := range files {
		content := strings.Repeat("ignore=noise\n", 30) + "active=" + next + "\nignore=noise\n"
		files[path] = content
	}
	root := writeComposeFiles(t, files)
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(root, nil)})
	defer testutil.Cleanup(t, box.Close)
	a := New(t.Context(), Config{Tools: box.Registry, Policy: policy.New()})
	a.Executor().RestrictToRole([]string{"read", "compose"})
	for _, code := range []string{
		`function main(){return tools.read("start.txt")} main()`,
		`const result = tools.read("start.txt"); result + "!"`,
	} {
		got := composeResult(a, t.Context(), code)
		if !strings.Contains(got.Error, "outer return") || len(got.Evidence.Children) != 0 {
			t.Fatalf("missing return executed tools: %+v", got)
		}
	}
	result := composeResult(a, t.Context(), `let path = "start.txt";
		while (path.endsWith(".txt")) {
			const line = tools.read(path).match(/^\s*\d+:active=(.+)$/m);
			if (!line) throw Error("missing active entry");
			path = line[1].trim();
		}
		return path;`)
	if result.Error != "" || result.EffectiveOutput() != "final-value" || len(result.Evidence.Children) != len(files) {
		t.Fatalf("output %q, error %q, children %d", result.EffectiveOutput(), result.Error, len(result.Evidence.Children))
	}
}

// Both calls must have begun before either can finish.
type composeProbe struct {
	toolutil.SafeReadOnlyTool
	started atomic.Int32
	ready   chan struct{}
}

func (*composeProbe) Name() string        { return "probe" }
func (*composeProbe) Description() string { return "Return the supplied value." }
func (*composeProbe) Parameters() []core.Parameter {
	return []core.Parameter{{Name: "value", Type: "string", Required: true}}
}
func (*composeProbe) ComposePositional() []string { return nil }
func (p *composeProbe) Execute(ctx context.Context, args map[string]any) (core.ToolOutput, error) {
	if p.started.Add(1) == 2 {
		close(p.ready)
	}
	select {
	case <-p.ready:
		return core.ToolOutput{Text: args["value"].(string)}, nil
	case <-ctx.Done():
		return core.ToolOutput{}, ctx.Err()
	}
}
func composeResult(a *Agent, ctx context.Context, src string) core.ToolCallResult {
	_, res, _ := a.toolRunner.dispatchToolCalls(ctx, []core.ToolCallItem{{ID: "outer", Name: "compose", Args: map[string]any{"code": src}}}, nil)
	return res[0]
}

func TestComposeNativeArgumentsAndBatch(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "sample.txt"), []byte("before\nneedle\nafter\n"), 0600); err != nil {
		t.Fatal(err)
	}
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(root, nil)})
	defer testutil.Cleanup(t, box.Close)
	probe := &composeProbe{ready: make(chan struct{})}
	box.Registry.Register(probe)
	a := New(t.Context(), Config{Tools: box.Registry, Policy: policy.New()})
	a.Executor().RestrictToRole([]string{"compose", "read", "grep", "probe"})
	for _, tt := range []struct{ src, want, absent string }{
		{`return tools.read({path:"sample.txt",startLine:2,endLine:2})`, "2:needle", "1:before"},
		{`return tools.grep({path:"sample.txt",pattern:"needle",before:1})`, "before", "after"},
	} {
		r := composeResult(a, t.Context(), tt.src)
		if r.Error != "" || !strings.Contains(r.Output, tt.want) || strings.Contains(r.Output, tt.absent) {
			t.Fatalf("result %q err %q", r.Output, r.Error)
		}
	}
	for _, src := range []string{`return tools.read({path:"sample.txt",_preview:"fake"})`, `return tools.read({path:"sample.txt",startLine:1.5})`, `return tools.batch([{tool:"read",args:{path:"sample.txt"}},{tool:"shell",args:{}}])`} {
		r := composeResult(a, t.Context(), src)
		if r.Error == "" || len(r.Evidence.Children) != 0 {
			t.Fatal("invalid input dispatched", r)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	r := composeResult(a, ctx, `const rows=tools.batch([{tool:"probe",args:{value:"A"}},{tool:"glob",args:{pattern:"*"}},{tool:"probe",args:{value:"B"}}]);return rows[0].output+(rows[1].error?"!":"?")+rows[2].output`)
	if r.Error != "" || r.Output != "A!B" || len(r.Evidence.Children) != 3 || r.Evidence.Children[1].NonExecution.Stage != "mode" {
		t.Fatalf("parallel/denied results %+v", r)
	}
	r = composeResult(a, ctx, `return JSON.stringify(tools.batch([{tool:"probe",args:{value:""}}]))`)
	if r.Error != "" || r.Output != `[{"output":""}]` {
		t.Fatalf("empty output: %q, error: %q", r.Output, r.Error)
	}
	r = composeResult(a, ctx, `
		Object.prototype.error = "inherited";
		const value = tools.probe({value:"a\u0000蓝"});
		try { tools.glob("*") } catch (err) {
			return JSON.stringify([value, err.message !== "inherited"]);
		}
		return "missing denial"`)
	if r.Error != "" || r.Output != `["a\u0000蓝",true]` || len(r.Evidence.Children) != 2 || r.Evidence.Children[1].NonExecution.Stage != "mode" {
		t.Fatalf("single-call receipt: %+v", r)
	}
}

func TestComposeBoundReadOnlyMCP(t *testing.T) {
	server := sdk.NewServer(&sdk.Implementation{Name: "records", Version: "1"}, nil)
	var lookups, other atomic.Int32
	for _, name := range []string{"lookup", "edit", "hidden"} {
		server.AddTool(&sdk.Tool{Name: name, InputSchema: map[string]any{"type": "object"}, Annotations: &sdk.ToolAnnotations{ReadOnlyHint: name != "edit"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			if name == "lookup" {
				lookups.Add(1)
			} else {
				other.Add(1)
			}
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "found"}}}, nil
		})
	}
	endpoint := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil))
	defer endpoint.Close()
	m := mcp.NewRoleManager()
	defer m.Close()
	if err := m.Replace(t.Context(), nil, []mcp.Registration{{ID: "project/docs", Name: "project/docs", Config: mcp.ServerConfig{URL: endpoint.URL}, Methods: []string{"lookup", "edit"}}}); err != nil {
		t.Fatal(err)
	}
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{})
	defer testutil.Cleanup(t, box.Close)
	scope := m.CaptureTools()
	box.Registry.RegisterWithOptions(capability.NewRole(scope), tools.RegistrationOptions{ResolveTarget: capability.ResolveRoleTarget})
	a := New(t.Context(), Config{Tools: box.Registry, Policy: policy.New()})
	names := []string{"compose", "capability"}
	for _, n := range []string{"lookup", "edit", "hidden"} {
		names = append(names, core.MCPRoleTargetName("project/docs", n))
	}
	a.Executor().RestrictToRole(names)
	a.Executor().SetConfirmFn(func(protocol.ConfirmRequest) protocol.ConfirmReply { return protocol.AllowOnce() })
	meta := composeResult(a, t.Context(), `return tools.capability({action:"list",query:"lookup"})+" "+tools.capability({action:"inspect",server:"project/docs",tool:"lookup"})`)
	if meta.Error != "" || len(meta.Evidence.Children) != 2 || strings.Contains(meta.Output, "hidden") {
		t.Fatalf("bad discovery: %+v", meta)
	}
	for _, n := range []string{"lookup", "edit", "hidden"} {
		r := composeResult(a, t.Context(), fmt.Sprintf(`return tools.capability({action:"call",server:"project/docs",tool:%q,args:{}})`, n))
		if n == "lookup" {
			if r.Error != "" || !strings.Contains(r.Output, "found") {
				t.Fatalf("lookup failed: %+v", r)
			}
		} else if r.Error == "" || len(r.Evidence.Children) != 1 || len(r.Evidence.Children[0].Executions) != 0 {
			t.Fatalf("unexpected execution %s: %+v", n, r)
		}
	}
	a.Executor().SetConfirmFn(func(protocol.ConfirmRequest) protocol.ConfirmReply { return protocol.Deny() })
	denied := composeResult(a, t.Context(), `return tools.capability({action:"call",server:"project/docs",tool:"lookup"})`)
	if denied.Error == "" || len(denied.Evidence.Children) != 1 || denied.Evidence.Children[0].NonExecution.Stage != "permission" {
		t.Fatalf("approval denial: %+v", denied)
	}
	if lookups.Load() != 1 || other.Load() != 0 {
		t.Fatalf("physical calls %d/%d", lookups.Load(), other.Load())
	}
}

func savedTotals(t *testing.T, cfg Config, compact bool) (*Agent, string, string) {
	t.Helper()
	var left, right []string
	for i := 0; i < 160; i++ {
		left = append(left, fmt.Sprintf(`"C%04d":%d`, i, 1000+i))
		right = append(right, fmt.Sprintf(`"C%04d":%d`, i, 2000+i))
	}
	dir := writeComposeFiles(t, map[string]string{"left.json": "{" + strings.Join(left, ",\n") + "}", "right.json": "{" + strings.Join(right, ",\n") + "}"})
	box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(dir, nil)})
	t.Cleanup(func() { testutil.Cleanup(t, box.Close) })
	names := []string{"compose", "read", "grep"}
	installComposeTestRole(t, box, "", true, names)
	cm := contextmgr.New(contextmgr.Config{ContextWindow: 64000, SystemPrompt: "Use evidence to answer.", Summarizer: func([]types.Message, string) (string, error) {
		return "<summary>Saved a customer totals TSV from left.json plus right.json by customer ID.</summary>", nil
	}})
	cfg.Context = cm
	cfg.Tools = box.Registry
	cfg.Policy = policy.New()
	a := New(t.Context(), cfg)
	a.Executor().RestrictToRole(names)
	const code = `const a=tools.readJSON("left.json"), b=tools.readJSON("right.json");return tools.tsv(Object.keys(a).map(customer=>({customer,total:a[customer]+b[customer]})));`
	args := map[string]any{"code": code, "record_header": "customer\ttotal", "record_label": "original totals"}
	_, rs, _ := a.toolRunner.dispatchToolCalls(t.Context(), []core.ToolCallItem{{ID: "sum", Name: "compose", Args: args}}, nil)
	r := rs[0]
	if r.Error != "" || !r.Artifact.HasReadSources {
		t.Fatal(r)
	}
	cm.Add("user", "Save customer totals from left.json plus right.json.")
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	cm.AddAssistant(types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "sum", Type: "function", Function: types.FunctionCall{Name: "compose", Arguments: string(raw)}}}})
	cm.AddToolResultsBatch([]contextmgr.ToolResultMsg{{ToolName: "compose", Message: types.Message{ToolCallID: "sum", Content: r.Output, ToolOutput: r.Artifact}}})
	if compact {
		for range 4 {
			cm.Add("user", "Next checkpoint")
			cm.Add("assistant", "Recorded.")
		}
		if ok, err := cm.Summarize(t.Context()); err != nil || !ok {
			t.Fatalf("compact %v %v", ok, err)
		}
	}
	return a, filepath.Join(dir, "left.json"), r.Artifact.Path
}

func updateTotal(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(data), `"C0097":1097`, `"C0097":8097`, 1)
	if updated == string(data) {
		t.Fatal("fixture mismatch")
	}
	if err := os.WriteFile(path, []byte(updated), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
}

func TestComposeSourceNotice(t *testing.T) {
	for _, compact := range []bool{false, true} {
		a, path, record := savedTotals(t, Config{}, compact)
		a.Reset()
		if got := a.recordSourceNotice(t.Context()); got != "" {
			t.Fatal(got)
		}
		updateTotal(t, path)
		if got := a.recordSourceNotice(t.Context()); !strings.Contains(got, "source content changed") || !strings.Contains(got, record) {
			t.Fatal(got)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if got := a.recordSourceNotice(t.Context()); !strings.Contains(got, "unavailable") {
			t.Fatal(got)
		}
		if err := os.Remove(record); err != nil {
			t.Fatal(err)
		}
		if got := a.recordSourceNotice(t.Context()); got != "" {
			t.Fatal(got)
		}
	}
}

func TestComposeSourceNoticeHonorsCurrentReadRules(t *testing.T) {
	a, path, _ := savedTotals(t, Config{}, false)
	updateTotal(t, path)
	const rule = "read(/left.json)"
	for _, tc := range []struct {
		name    string
		mode    permission.Mode
		rules   permission.PermissionsDecl
		visible bool
	}{
		{"deny", permission.ModeManual, permission.PermissionsDecl{Deny: []string{rule}}, false},
		{"deny even in full", permission.ModeFull, permission.PermissionsDecl{Deny: []string{rule}}, false},
		{"needs approval", permission.ModeManual, permission.PermissionsDecl{Ask: []string{rule}}, false},
		{"allowed again", permission.ModeManual, permission.PermissionsDecl{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a.Executor().SetPermissionMode(tc.mode)
			a.Executor().SetPermissionPolicy(tc.rules, filepath.Dir(path), t.TempDir())
			got := a.recordSourceNotice(t.Context())
			if strings.Contains(got, "source content changed") != tc.visible ||
				strings.Contains(got, "left.json") != tc.visible ||
				strings.Contains(got, "source versions unavailable") == tc.visible {
				t.Fatal(got)
			}
		})
	}
}

func TestComposeTracksReadsDuringReturnDecoding(t *testing.T) {
	for _, tc := range []struct{ name, code, changed string }{
		{"answer", `return {get answer(){return tools.read("a.txt")},record:"ok"}`, "a.txt"},
		{"record", `return {answer:"ok",get record(){return tools.read("b.txt")}}`, "b.txt"},
		{"mixed", `const answer=tools.read("a.txt");return {answer,get record(){return tools.read("b.txt")}}`, "b.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := writeComposeFiles(t, map[string]string{"a.txt": "one", "b.txt": "two"})
			ws := workspace.New(root, nil)
			box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: ws})
			defer testutil.Cleanup(t, box.Close)
			names := []string{"compose", "read"}
			installComposeTestRole(t, box, "", true, names)
			a := New(t.Context(), Config{Tools: box.Registry, Policy: policy.New()})
			a.Executor().RestrictToRole(names)
			_, results, _ := a.toolRunner.dispatchToolCalls(t.Context(), []core.ToolCallItem{{ID: "save", Name: "compose", Args: map[string]any{"code": tc.code, "save_result": true}}}, nil)
			r := results[0]
			if r.Error != "" || !r.Artifact.SavedRecord || !r.Artifact.HasReadSources {
				t.Fatalf("missing read sources: %+v error=%q", r.Artifact, r.Error)
			}
			status := func() string {
				return a.Executor().ExecutionState().RecordStatus(t.Context(), ws, r.Artifact.Path, &execution.RecordCheck{Remaining: 4096, CanRead: a.Executor().CanReadWithoutApproval})
			}
			if before := status(); before != "" {
				t.Fatal(before)
			}
			if err := os.WriteFile(filepath.Join(root, tc.changed), []byte("new"), 0600); err != nil {
				t.Fatal(err)
			}
			if after := status(); !strings.Contains(after, "source content changed") {
				t.Fatalf("change to %s missed: %q", tc.changed, after)
			}
		})
	}
}

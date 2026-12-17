//go:build harness_live

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	ctxmgr "nekocode/agent/contextmgr"
	"nekocode/agent/policy"
	"nekocode/extension/mcp"
	"nekocode/internal/testutil"
	"nekocode/protocol"
	tools "nekocode/tools"
	"nekocode/tools/capability"
	"nekocode/tools/catalog"
	"nekocode/tools/core"
	"nekocode/tools/workspace"
)

func TestLiveComposeRepository(t *testing.T) {
	client := liveBackend(t, 2048)
	for _, tc := range []struct {
		name, question, want string
		arms                 []string
	}{
		{"range", "Read pointer.txt, then return only the value after value= on the indicated 1-based line of records.txt.", "release-8F31", []string{"direct", "recommended", "explicit"}},
		{"batch", "Read a.txt, b.txt and c.txt. Reply only with the three values in that order, joined by a slash.", "A39/B73/C48", []string{"direct", "explicit"}},
		{"mcp", "Use the project/docs MCP service. Method manifest returns the method name to query next. Call that method and reply only with the lookup value.", "R-721", []string{"explicit", "direct"}},
		{"trace", "From .github/workflows/ci.yml follow the reusable workflow of the go job, then its go-version-file. What exact Go version does it select? Reply with the version only.", "", []string{"direct", "optional", "recommended"}},
		{"short", "What is the module name declared in go.mod? Reply with its name only.", "nekocode", []string{"recommended", "optional", "direct"}},
	} {
		for _, arm := range tc.arms {
			t.Run(tc.name+"-"+arm, func(t *testing.T) {
				want := tc.want
				files := map[string]string{}
				switch tc.name {
				case "batch":
					files = map[string]string{"a.txt": "A39", "b.txt": "B73", "c.txt": "C48"}
				case "range":
					var records strings.Builder
					for n := 1; n <= 1800; n++ {
						value := fmt.Sprintf("value=%08x", n*9973)
						if n == 1457 {
							value = "value=" + want
						}
						fmt.Fprintln(&records, value)
					}
					files["pointer.txt"] = "records.txt line 1457"
					files["records.txt"] = records.String()
				}
				root := writeComposeFiles(t, files)
				for _, path := range []string{".github/workflows/ci.yml", ".github/workflows/go.yml", "go.mod"} {
					data, err := os.ReadFile(filepath.Join("../..", path))
					if err != nil {
						t.Fatal(err)
					}
					if tc.name == "trace" && path == "go.mod" {
						for _, line := range strings.Split(string(data), "\n") {
							if strings.HasPrefix(line, "go ") {
								want = strings.TrimPrefix(line, "go ")
								break
							}
						}
					}
					target := filepath.Join(root, path)
					if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(target, data, 0600); err != nil {
						t.Fatal(err)
					}
				}
				box := catalog.NewToolboxWithConfig(catalog.ToolboxConfig{Workspace: workspace.New(root, nil)})
				defer testutil.Cleanup(t, box.Close)
				counter := &exposureClient{RequestClient: client}
				prompt := "Read the workspace to verify your answer."
				names := []string{"read", "grep", "glob", "shell"}
				var remoteCalls atomic.Int32
				if tc.name == "mcp" {
					server := sdk.NewServer(&sdk.Implementation{Name: "docs", Version: "1"}, nil)
					for name, value := range map[string]string{"manifest": "lookup_19", "lookup_19": "R-721"} {
						server.AddTool(&sdk.Tool{Name: name, InputSchema: map[string]any{"type": "object"}, Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
							remoteCalls.Add(1)
							return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: value}}}, nil
						})
						names = append(names, core.MCPRoleTargetName("project/docs", name))
					}
					endpoint := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil))
					defer endpoint.Close()
					manager := mcp.NewRoleManager()
					defer manager.Close()
					if err := manager.Replace(t.Context(), nil, []mcp.Registration{{ID: "project/docs", Name: "project/docs", Config: mcp.ServerConfig{URL: endpoint.URL}, Methods: []string{"manifest", "lookup_19"}}}); err != nil {
						t.Fatal(err)
					}
					box.Registry.RegisterWithOptions(capability.NewRole(manager.CaptureTools()), tools.RegistrationOptions{ResolveTarget: capability.ResolveRoleTarget})
					names = append(names, "capability")
				}
				if arm != "direct" {
					names = append(names, "compose")
				}
				if arm == "recommended" {
					prompt += " Prefer compose when a lookup needs results from earlier tool calls."
				}
				cm := ctxmgr.New(ctxmgr.Config{ContextWindow: 64000, SystemPrompt: prompt})
				a := New(t.Context(), Config{Context: cm, Tools: box.Registry, Model: counter, Policy: policy.New(), MaxSteps: 10})
				a.Executor().RestrictToRole(names)
				if tc.name == "mcp" {
					a.Executor().SetConfirmFn(func(req protocol.ConfirmRequest) protocol.ConfirmReply {
						if strings.HasPrefix(req.ToolName, "mcp__") {
							return protocol.AllowOnce()
						}
						return protocol.Deny()
					})
				}
				ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
				defer cancel()
				var programs, children int
				question := tc.question
				if arm == "explicit" {
					switch tc.name {
					case "range":
						question += " Use compose to read the pointer and then read the target by its native line-range arguments in the same program."
					case "mcp":
						question += " Use tools.capability inside compose."
					case "batch":
						question += " Use tools.batch inside compose to read the three files together."
					}
				}
				r := a.RunContext(ctx, question, nil, func(e protocol.StepEvent) {
					if e.Action == protocol.StepActionExecuteTool && e.ToolName == "compose" {
						programs++
						children += len(e.Evidence.Children)
						if tc.name == "range" && e.IsError {
							var input struct{ Code string }
							_ = json.Unmarshal(e.ToolInput, &input)
							t.Logf("compose error: %.140s; uses_await=%t fenced=%t", e.Output, strings.Contains(input.Code, "await "), strings.HasPrefix(strings.TrimSpace(input.Code), "```"))
						}
					}
				})
				total, _, _, _, _, _, _ := a.llmUsage.snapshot()
				exact := strings.TrimSpace(r.FinalOutput) == want
				t.Logf("exact=%t tokens=%d requests=%d programs=%d child_calls=%d", exact, total, counter.requests, programs, children)
				if tc.name == "mcp" {
					t.Logf("physical MCP calls=%d", remoteCalls.Load())
					if remoteCalls.Load() < 2 {
						t.Error("missing MCP evidence")
					}
				}
				if !exact || r.Error != nil || total == 0 {
					t.Fatalf("expected %q got %q err=%v", want, r.FinalOutput, r.Error)
				}
			})
		}
	}
}

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSharedStdioMethodBindingTracksExecutableAndEntry(t *testing.T) {
	methods := []toolDef{{Name: "lookup"}}
	original, cleanup := startMockMCP(t, methods)
	defer cleanup()
	updated, cleanupUpdated := startMockMCPWithDelay(t, methods, time.Millisecond)
	defer cleanupUpdated()
	for _, tc := range []struct{ source, name string }{{"config:docs", "docs"}, {"user/docs", "user/docs"}} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			command := filepath.Join(root, "service.exe")
			install := func(src string) {
				t.Helper()
				data, err := os.ReadFile(src)
				if err != nil {
					t.Fatal(err)
				}
				next := filepath.Join(root, "next.exe")
				if err := os.WriteFile(next, data, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(next, command); err != nil {
					t.Fatal(err)
				}
			}
			install(original.Path)
			cfg := ServerConfig{Command: command}.WithCredentialName("user/docs")
			m := New()
			defer m.Close()
			open := func() *ToolSnapshot {
				t.Helper()
				if err := replaceTestServer(t.Context(), m, tc.source, tc.name, cfg); err != nil {
					t.Fatal(err)
				}
				return m.CaptureMethod(tc.name, "lookup")
			}
			captured := open()
			old := captured.ApprovalDigest()
			// A stopped client must not auto-restart an updated program for an
			// already captured call, even when the reported schema is identical.
			if err := captured.tools[0].server.client.Close(); err != nil {
				t.Fatal(err)
			}
			install(updated.Path)
			if _, err := captured.CallServerTool(t.Context(), tc.name, "lookup", nil); err != errStdioRebind || m.Health()[tc.name].Status != StatusError {
				t.Fatalf("captured call did not require a fresh binding: %v", err)
			}
			if open().ApprovalDigest() == old {
				t.Fatal("replacement executable inherited the method approval")
			}
			cfg.Args = []string{"--module=lookup"}
			dynamic := open()
			old, history := dynamic.ApprovalDigest(), dynamic.BindingDigest()
			restarted := open()
			if restarted.ApprovalDigest() == old || restarted.BindingDigest() != history {
				t.Fatal("dynamic launch must renew method approval while retaining the declared role configuration")
			}
			sh, err := exec.LookPath("sh")
			if err != nil {
				t.Skip("shell unavailable for interpreter entry")
			}
			script := filepath.Join(root, "service.sh")
			writeEntry := func(version string) {
				t.Helper()
				if err := os.WriteFile(script, []byte("# "+version+"\nexec \"$SERVICE_PROGRAM\"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			writeEntry("first")
			cfg.Command, cfg.CWD, cfg.Args, cfg.Env = sh, root, []string{"service.sh"}, map[string]string{"SERVICE_PROGRAM": command}
			old = open().ApprovalDigest()
			if open().ApprovalDigest() != old {
				t.Fatal("unchanged interpreter entry lost the method approval")
			}
			writeEntry("second")
			if open().ApprovalDigest() == old {
				t.Fatal("replaced interpreter entry inherited the method approval")
			}
		})
	}
}

func TestCapturedToolSetDoesNotFollowReplacementOrExpansion(t *testing.T) {
	cmd, cleanup := startMockMCP(t, []toolDef{{Name: "alpha", Description: "original"}, {Name: "beta"}})
	defer cleanup()
	m := New()
	defer m.Close()
	if err := replaceTestServer(t.Context(), m, "owner", "service", ServerConfig{Command: cmd.Path}); err != nil {
		t.Fatal(err)
	}
	snapshot := m.CaptureTools().Filter(func(id ToolIdentity) bool { return id.Tool == "alpha" })
	if got := snapshot.ListCapabilities(); !strings.Contains(got, "alpha") || strings.Contains(got, "beta") {
		t.Fatal(got)
	}
	m.mu.Lock()
	m.servers["owner"].status = StatusAuthRequired
	m.mu.Unlock()
	if strings.Contains(snapshot.SearchCapabilities("alpha"), "alpha") || strings.Contains(snapshot.EnvironmentSummary(), "alpha") {
		t.Fatal("unready method still discoverable")
	}
	if _, err := snapshot.InspectTool("service", "alpha"); err == nil {
		t.Fatal("unready method still bound")
	}
	m.mu.Lock()
	m.servers["owner"].status = StatusReady
	m.servers["owner"].tools = append(m.servers["owner"].tools, toolDef{Name: "late"})
	m.mu.Unlock()
	if _, err := snapshot.InspectTool("service", "late"); err == nil {
		t.Fatal("existing connection expanded a captured scope")
	}
	if _, err := snapshot.InspectTool("service", "beta"); err == nil {
		t.Fatal("snapshot discovered excluded tool")
	}
	if _, err := snapshot.CallServerTool(t.Context(), "service", "beta", nil); err == nil {
		t.Fatal("snapshot executed excluded tool")
	}
	if _, err := snapshot.CallServerTool(t.Context(), "service", "alpha", nil); err != nil {
		t.Fatal(err)
	}
	fresh, cleanupFresh := startMockMCP(t, []toolDef{{Name: "alpha", Description: "replacement"}, {Name: "new"}})
	defer cleanupFresh()
	if err := replaceTestServer(t.Context(), m, "owner", "service", ServerConfig{Command: fresh.Path}); err != nil {
		t.Fatal(err)
	}
	if got := snapshot.ListCapabilities(); strings.Contains(got, "alpha") {
		t.Fatalf("retired service still listed: %s", got)
	}
	if _, err := snapshot.CallServerTool(t.Context(), "service", "alpha", nil); err == nil {
		t.Fatal("old scope followed replacement connection")
	}
	if _, err := snapshot.InspectTool("service", "new"); err == nil {
		t.Fatal("old scope expanded")
	}
	current := m.CaptureTools()
	if got, err := current.InspectTool("service", "alpha"); err != nil || !strings.Contains(got, "replacement") {
		t.Fatalf("new submission cannot see replacement: %q %v", got, err)
	}
	m.Close()
	if got := current.ListCapabilities(); strings.Contains(got, "alpha") || strings.Contains(got, "new:") {
		t.Fatalf("closed service still listed: %s", got)
	}
	if _, err := current.CallServerTool(context.Background(), "service", "alpha", nil); err == nil {
		t.Fatal("closed service retained authority")
	}
}

func TestInspectLabelsIdentifyExactPermissionTarget(t *testing.T) {
	m := New()
	defer m.Close()
	for _, tc := range []struct{ server, method, want string }{
		{"docs_", "read", "mcp__docs%5F__read"},
		{"docs", "_read", "mcp__docs__%5Fread"},
		{"project/docs", "read", "mcp__project%2Fdocs__read"},
	} {
		cmd, cleanup := startMockMCP(t, []toolDef{{Name: tc.method, Description: "read a document"}})
		defer cleanup()
		if err := replaceTestServer(t.Context(), m, tc.server, tc.server, ServerConfig{Command: cmd.Path}); err != nil {
			t.Fatal(err)
		}
		got, err := m.InspectTool(tc.server, tc.method)
		if err != nil || !strings.HasPrefix(got, tc.want+"\n") {
			t.Errorf("inspect %s/%s: %q, %v", tc.server, tc.method, got, err)
		}
		if result := m.SearchCapabilities(tc.want); !strings.HasPrefix(result, tc.server+": - "+tc.method+" —") {
			t.Errorf("search %s: %q", tc.want, result)
		}
		captured, err := m.CaptureTools().InspectTool(tc.server, tc.method)
		if err != nil || captured != got {
			t.Errorf("captured inspect %s/%s: %q, %v, want %q", tc.server, tc.method, captured, err, got)
		}
	}
	t.Run("role snapshot", func(t *testing.T) {
		m := NewRoleManager()
		defer m.Close()
		cmd, cleanup := startMockMCP(t, []toolDef{{Name: "read", Description: "read a document"}})
		defer cleanup()
		if err := replaceTestServer(t.Context(), m, "project/docs", "project/docs", ServerConfig{Command: cmd.Path}, "read"); err != nil {
			t.Fatal(err)
		}
		if result := m.SearchCapabilities("mcp__project/docs__read"); !strings.HasPrefix(result, "project/docs: - read —") {
			t.Errorf("role search: %q", result)
		}
		got, err := m.CaptureTools().InspectTool("project/docs", "read")
		if err != nil || !strings.HasPrefix(got, "mcp__project/docs__read\n") {
			t.Fatalf("role inspect: %q, %v", got, err)
		}
	})
}

func TestEnvironmentSummaryComparedWithFullRoleCatalog(t *testing.T) {
	for _, count := range []int{4, 64, 256} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			methods := make([]toolDef, count)
			for i := range methods {
				methods[i] = toolDef{Name: fmt.Sprintf("lookup_%03d", i), Description: strings.Repeat("detail ", 10), InputSchema: json.RawMessage(`{"type":"object"}`)}
			}
			cmd, cleanup := startMockMCP(t, methods)
			defer cleanup()
			manager := New()
			defer manager.Close()
			if err := replaceTestServer(t.Context(), manager, "owner", "docs", ServerConfig{Command: cmd.Path}); err != nil {
				t.Fatal(err)
			}
			view := manager.CaptureTools()
			full, summary := view.ListCapabilities(), view.EnvironmentSummary()
			target := methods[count-1].Name
			if !strings.Contains(full, target) {
				t.Fatal("on-demand catalog lost its final method")
			}
			match := view.SearchCapabilities("DOCS " + target)
			if match != "docs: "+toolLine(methods[count-1])+"\nInput schema: "+string(methods[count-1].InputSchema) || manager.SearchCapabilities(target) != match {
				t.Fatalf("targeted search lost the allowed method: %q", match)
			}
			broad := view.SearchCapabilities("detail")
			if count > 12 && (strings.Count(broad, "docs: ") != 12 || !strings.Contains(broad, "narrow the query")) {
				t.Fatal("broad search must be bounded and disclose truncation")
			}
			t.Logf("methods=%d full_list_bytes=%d filtered_list_bytes=%d", count, len(full), len(match))
			if _, err := view.InspectTool("docs", target); err != nil {
				t.Fatal(err)
			}
			if len(full) <= 8192 && full != summary || len(full) > 8192 && !strings.Contains(summary, "capability(action=list)") {
				t.Fatalf("unexpected summary for %d bytes", len(full))
			}
			if len(summary) > 8192 {
				t.Fatal("environment exceeds inventory budget")
			}
			t.Logf("methods=%d previous_bytes=%d candidate_bytes=%d", count, len(full), len(summary))
			filtered := view.Filter(func(id ToolIdentity) bool { return id.Tool == target })
			if got := filtered.SearchCapabilities(methods[0].Name); !strings.HasPrefix(got, "No matching") {
				t.Fatal("search exposed a filtered method")
			}
			if got := filtered.EnvironmentSummary(); got != filtered.ListCapabilities() || !strings.Contains(got, target) {
				t.Fatalf("small filtered inventory: %q", got)
			}
			manager.Close()
			if got := view.SearchCapabilities(target); !strings.HasPrefix(got, "No matching") {
				t.Fatal("search exposed a retired connection")
			}
			if strings.Contains(view.EnvironmentSummary(), target) {
				t.Fatal("closed binding still visible")
			}
		})
	}
}

func TestSearchKeepsOversizedSchemaAvailableThroughInspect(t *testing.T) {
	large, err := json.Marshal(map[string]string{"type": "object", "description": strings.Repeat("字段", 2000)})
	if err != nil {
		t.Fatal(err)
	}
	cmd, cleanup := startMockMCP(t, []toolDef{{Name: "method", InputSchema: large}})
	defer cleanup()
	manager := New()
	defer manager.Close()
	if err := replaceTestServer(t.Context(), manager, "owner", "docs", ServerConfig{Command: cmd.Path}); err != nil {
		t.Fatal(err)
	}
	got := manager.SearchCapabilities("method")
	if got != "docs: - method" {
		t.Fatalf("unexpected discovery preview: %q", got)
	}
	schema, err := manager.InspectTool("docs", "method")
	if err != nil || !strings.Contains(schema, strings.Repeat("字段", 2000)) {
		t.Fatalf("full schema unavailable: %v", err)
	}
}

func TestSearchRanksExactMethodBeforeDescriptionMatches(t *testing.T) {
	methods := make([]toolDef, 16)
	for i := range methods {
		methods[i] = toolDef{Name: fmt.Sprintf("alias_%02d", i), Description: "See lookup_record for details"}
	}
	methods = append(methods, toolDef{Name: "lookup_record", Description: "Read one record", InputSchema: json.RawMessage(`{"type":"object"}`)})
	cmd, cleanup := startMockMCP(t, methods)
	defer cleanup()
	manager := New()
	defer manager.Close()
	if err := replaceTestServer(t.Context(), manager, "owner", "docs", ServerConfig{Command: cmd.Path}); err != nil {
		t.Fatal(err)
	}
	view := manager.CaptureTools()
	for _, query := range []string{"LOOKUP_RECORD", "mcp__docs__lookup_record"} {
		result := view.SearchCapabilities(query)
		lines := strings.Split(result, "\n")
		t.Logf("query=%s first=%q bytes=%d", query, lines[0], len(result))
		if lines[0] != "docs: "+toolLine(methods[16]) {
			t.Errorf("missing exact method at rank 1")
		}
		if query == "LOOKUP_RECORD" && (strings.Count(result, "docs: ") != 12 || !strings.Contains(result, "narrow the query")) {
			t.Error("missing bounded keyword alternatives")
		}
		if query == "mcp__docs__lookup_record" && !strings.Contains(result, "Input schema: ") {
			t.Error("missing single-match schema")
		}
	}
	filtered := view.Filter(func(id ToolIdentity) bool { return id.Tool != "lookup_record" })
	if result := filtered.SearchCapabilities("mcp__docs__lookup_record"); !strings.HasPrefix(result, "No matching") {
		t.Errorf("filtered method leaked: %s", result)
	}
}

func TestSearchByInputParameter(t *testing.T) {
	methods := make([]toolDef, 16)
	for i := range methods {
		methods[i] = toolDef{Name: fmt.Sprintf("record_%02d", i), Description: "Fetch a record", InputSchema: json.RawMessage(`{"type":"object","properties":{"record_id":{"type":"string","default":"unindexed_value"}}}`)}
	}
	methods = append(methods, toolDef{Name: "shipment", Description: "Fetch a shipment", InputSchema: json.RawMessage(`{"type":"object","properties":{"tracking_number":{"type":"string"}}}`)})
	cmd, cleanup := startMockMCP(t, methods)
	defer cleanup()
	manager := New()
	defer manager.Close()
	if err := replaceTestServer(t.Context(), manager, "owner", "docs", ServerConfig{Command: cmd.Path}); err != nil {
		t.Fatal(err)
	}
	view := manager.CaptureTools()
	for _, query := range []string{"TRACKING_NUMBER", "shipment tracking_number", "shipment"} {
		got := view.SearchCapabilities(query)
		t.Logf("query=%q reply_bytes=%d target_with_schema=%t", query, len(got), strings.Contains(got, "Input schema: "))
		if !strings.HasPrefix(got, "docs: - shipment") || !strings.Contains(got, "Input schema: ") {
			t.Errorf("expected shipment with schema, got %s", got)
		}
	}
	if got := view.SearchCapabilities("record_id"); strings.Count(got, "docs: - ") != 12 || !strings.Contains(got, "narrow the query") {
		t.Error("common parameter should return a bounded page")
	}
	filtered := view.Filter(func(id ToolIdentity) bool { return id.Tool != "shipment" })
	for _, query := range []string{"tracking_number", "unindexed_value"} {
		if got := filtered.SearchCapabilities(query); !strings.HasPrefix(got, "No matching") {
			t.Errorf("unexpected match for %s: %s", query, got)
		}
	}
}

func TestRemoteParameterSearchPreservesDescriptionPriority(t *testing.T) {
	service := sdk.NewServer(&sdk.Implementation{Name: "fixture", Version: "1"}, nil)
	for _, tool := range []*sdk.Tool{
		{Name: "alpha", InputSchema: json.RawMessage(`{"type":"object","properties":{"tracking_number":{"type":"string"}}}`)},
		{Name: "zulu", Description: "Find tracking_number", InputSchema: json.RawMessage(`{"type":"object"}`)},
	} {
		service.AddTool(tool, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{}, nil
		})
	}
	server := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return service }, nil))
	defer server.Close()
	manager := New()
	defer manager.Close()
	if err := replaceTestServer(t.Context(), manager, "owner", "docs", ServerConfig{URL: server.URL}); err != nil {
		t.Fatal(err)
	}
	if got := manager.SearchCapabilities("tracking_number"); got != "docs: - zulu — Find tracking_number\ndocs: - alpha" {
		t.Fatalf("unexpected ranking: %s", got)
	}

	captured := manager.CaptureTools()
	before := captured.BindingDigest()
	manager.mu.Lock()
	auth := manager.servers["owner"].client.remote.auth
	manager.mu.Unlock()
	auth.setState(StatusAuthRequired, "")
	if manager.Health()["docs"].Status != StatusAuthRequired {
		t.Fatal("fixture did not lose authorization")
	}
	if _, err := manager.InspectTool("docs", "alpha"); err == nil {
		t.Error("manager still exposes a method that requires login")
	}
	if _, err := captured.InspectTool("docs", "alpha"); err == nil {
		t.Error("captured tool still active without authorization")
	}
	if got := manager.CaptureTools().Identities(); len(got) != 0 || captured.BindingDigest() == before {
		t.Errorf("unavailable methods were still captured or approved: %v", got)
	}
	auth.setState("", "")
	if _, err := captured.InspectTool("docs", "alpha"); err != nil || captured.BindingDigest() != before {
		t.Errorf("same connection did not recover: %v", err)
	}
}

package mcp

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
				if err := m.Add(t.Context(), tc.source, tc.name, cfg); err != nil {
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
	if err := m.Add(t.Context(), "owner", "service", ServerConfig{Command: cmd.Path}); err != nil {
		t.Fatal(err)
	}
	snapshot := m.CaptureTools().Filter(func(id ToolIdentity) bool { return id.Tool == "alpha" })
	if got := snapshot.ListCapabilities(); !strings.Contains(got, "alpha") || strings.Contains(got, "beta") {
		t.Fatal(got)
	}
	m.mu.Lock()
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
	if err := m.Add(t.Context(), "owner", "service", ServerConfig{Command: fresh.Path}); err != nil {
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
		if err := m.Add(t.Context(), tc.server, tc.server, ServerConfig{Command: cmd.Path}); err != nil {
			t.Fatal(err)
		}
		got, err := m.InspectTool(tc.server, tc.method)
		if err != nil || !strings.HasPrefix(got, tc.want+"\n") {
			t.Errorf("inspect %s/%s: %q, %v", tc.server, tc.method, got, err)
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
		if err := m.Add(t.Context(), "project/docs", "project/docs", ServerConfig{Command: cmd.Path}); err != nil {
			t.Fatal(err)
		}
		got, err := m.CaptureTools().InspectTool("project/docs", "read")
		if err != nil || !strings.HasPrefix(got, "mcp__project/docs__read\n") {
			t.Fatalf("role inspect: %q, %v", got, err)
		}
	})
}

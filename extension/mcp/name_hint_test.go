package mcp

import (
	"strings"
	"testing"
)

func TestVisibleServerNameHint(t *testing.T) {
	if _, err := new(ToolSnapshot).InspectTool("project:reader/shipping", "read"); err == nil {
		t.Fatal("empty snapshot returned a method")
	}
	m := NewRoleManager()
	defer m.Close()
	cmd, cleanup := startMockMCP(t, []toolDef{{Name: "read"}, {Name: "hidden_method"}})
	defer cleanup()
	for _, name := range []string{"self/project:reader/shipping", "self/project:reader/secret", "project:reader/shipping"} {
		if err := replaceTestServer(t.Context(), m, name, name, ServerConfig{Command: cmd.Path}, "read", "hidden_method"); err != nil {
			t.Fatal(err)
		}
	}
	const short = "project:reader/shipping"
	const exact = "self/" + short
	view := m.CaptureTools().Filter(func(id ToolIdentity) bool { return id.Server == exact && id.Tool == "read" })
	check := func(err error, want bool) {
		t.Helper()
		if err == nil || strings.Contains(err.Error(), exact) != want {
			t.Fatalf("hint=%v err=%v", want, err)
		}
	}
	_, err := view.InspectTool(short, "read")
	check(err, true)
	_, err = view.CallServerTool(t.Context(), short, "read", nil)
	check(err, true)
	if out, err := view.InspectTool(exact, "read"); err != nil || out == "" {
		t.Fatalf("explicit retry failed: %v", err)
	}
	_, err = view.InspectTool(short, "hidden_method")
	check(err, false)
	_, err = view.InspectTool("project:reader/secret", "read")
	if err == nil || strings.Contains(err.Error(), "self/project:reader/secret") {
		t.Fatalf("disclosed hidden name: %v", err)
	}
	// The short name may itself be a valid server with a different visible method.
	both := m.CaptureTools().Filter(func(id ToolIdentity) bool {
		return (id.Server == short && id.Tool == "hidden_method") || (id.Server == exact && id.Tool == "read")
	})
	_, err = both.InspectTool(short, "read")
	check(err, false)
	m.Close()
	_, err = view.InspectTool(short, "read")
	check(err, false)
}

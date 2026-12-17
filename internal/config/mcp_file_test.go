package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/internal/fs"
)

func writeSettingsFixture(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestStandaloneMCPWithoutMainSettings(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	writeSettingsFixture(t, MCPPath(), `{"mcpServers":{"docs":{"url":"https://example.com/mcp"}}}`)
	cfg, err := Load()
	if err != nil || !cfg.MCPServers["docs"].Enabled || cfg.Active != Default.Active {
		t.Fatalf("standalone settings with default model: %v, %v", cfg, err)
	}
	if _, err := os.Stat(Path()); !os.IsNotExist(err) {
		t.Fatalf("loading created main settings: %v", err)
	}
	for _, data := range []string{`{}`, `{"mcp_servers":{}}`, `{"mcpServers":{"docs":{"command":"run","typo":true}}}`, `{"mcpServers":{"docs":{"url":"ftp://example.com"}}}`} {
		writeSettingsFixture(t, MCPPath(), data)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), MCPPath()) {
			t.Fatalf("invalid standalone file must identify its path: %v", err)
		}
	}
	writeSettingsFixture(t, MCPPath(), `{"mcpServers":{}}`)
	cfg, err = Load()
	if err != nil || len(cfg.MCPServers) != 0 {
		t.Fatalf("empty standalone file returned services: %v, %v", cfg, err)
	}
	if _, err := SaveChanges(t.Context(), *cfg, *cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(MCPPath()); err != nil {
		t.Fatal(err)
	}
	cfg, err = Load()
	if err != nil || len(cfg.MCPServers) != 0 {
		t.Fatalf("missing standalone file returned services: %v, %v", cfg, err)
	}
}

func TestDuplicateMCPAliasIsRejected(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	writeSettingsFixture(t, MCPPath(), `{"mcpServers":{"peer":{"command":"first","enabled":false},"peer":{"command":"second","enabled":true}}}`)
	if err := ReadMCPFiles(t.Context(), "", true).UserErr; err == nil || !strings.Contains(err.Error(), `duplicate JSON key "peer"`) {
		t.Fatalf("ambiguous MCP alias: %v", err)
	}
}

func TestMCPRejectsConflictingNormalizedSettings(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tc := range []struct{ name, definition, key string }{
		{"case-insensitive headers", `{"url":"https://example.org","headers":{"X-Team":"first","x-team":"second"}}`, "X-Team"},
		{"trimmed environment names", `{"command":"worker","env":{"TEAM":"first"," TEAM ":"second"}}`, "TEAM"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeSettingsFixture(t, MCPPath(), `{"mcpServers":{"peer":`+tc.definition+`}}`)
			err := ReadMCPFiles(t.Context(), "", true).UserErr
			if err == nil || !strings.Contains(err.Error(), tc.key) || strings.Contains(err.Error(), "first") || strings.Contains(err.Error(), "second") {
				t.Fatalf("conflicting settings must identify the key without echoing values: %v", err)
			}
		})
	}
}

func TestMCPRejectsUnsendableHeaderValues(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, value := range []string{`first\u000bsecond`, `first\u007fsecond`} {
		writeSettingsFixture(t, MCPPath(), `{"mcpServers":{"peer":{"url":"https://example.org","headers":{"X-Team":"`+value+`"}}}}`)
		err := ReadMCPFiles(t.Context(), "", true).UserErr
		if err == nil || !strings.Contains(err.Error(), "X-Team") || strings.Contains(err.Error(), "first") {
			t.Fatalf("expected error identifying the header: %v", err)
		}
	}
}

func TestMainConfigRejectsInlineMCP(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	writeSettingsFixture(t, Path(), `{"mcp_servers":{"old":{"command":"old"}}}`)
	for _, standalone := range []bool{false, true} {
		if standalone {
			writeSettingsFixture(t, MCPPath(), `{"mcpServers":{}}`)
		}
		for _, requireMCP := range []bool{true, false} {
			if _, err := LoadForRole(requireMCP); err == nil || !strings.Contains(err.Error(), `unknown field "mcp_servers"`) {
				t.Fatalf("standalone=%t requireMCP=%t: %v", standalone, requireMCP, err)
			}
		}
	}
}

func TestSaveWritesUserMCPSeparately(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := Default.Clone()
	cfg.MCPServers = map[string]MCPServerConfig{
		"on":  {Command: "a", Enabled: true},
		"off": {Command: "b", Enabled: false},
	}
	if err := Save(cfg); err != nil {
		t.Fatal(err)
	}
	main, err := os.ReadFile(Path())
	if err != nil {
		t.Fatal(err)
	}
	var host Config
	if err := json.Unmarshal(main, &host); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(MCPPath())
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("MCP config permissions: %v, %v", info, err)
	}
	loaded, err := Load()
	if err != nil || !sameSettingsJSON(loaded.MCPServers, cfg.MCPServers) {
		t.Fatalf("MCP settings round trip: %v, %v", loaded, err)
	}
}

func TestSavingSettingsPreservesIndependentFileEdits(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := Default.Clone()
	cfg.MCPServers = map[string]MCPServerConfig{"docs": {Command: "original", Enabled: true}}
	if err := Save(cfg); err != nil {
		t.Fatal(err)
	}
	before, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	editedMCP := `{"mcpServers":{"external":{"command":"external"}}}`
	writeSettingsFixture(t, MCPPath(), editedMCP)
	next := before.Clone()
	next.AutoCompactPercent = 61
	// A GUI form can round-trip omitted optional fields as empty collections.
	docs := next.MCPServers["docs"]
	docs.Env, docs.Args = map[string]string{}, []string{}
	next.MCPServers["docs"] = docs
	if _, err := SaveChanges(t.Context(), *before, next); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(MCPPath())
	if err != nil || string(data) != editedMCP {
		t.Fatalf("model save overwrote external MCP edits: %s, %v", data, err)
	}
	if err := os.Remove(MCPPath()); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveChanges(t.Context(), *before, next); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(MCPPath()); !os.IsNotExist(err) {
		t.Fatal("model save resurrected a deleted MCP file")
	}
	editedMain := `{"auto_compact_percent":72}`
	writeSettingsFixture(t, Path(), editedMain)
	remove := before.Clone()
	remove.MCPServers = nil
	writeSettingsFixture(t, MCPPath(), editedMCP)
	if _, err := SaveChanges(t.Context(), *before, remove); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(Path())
	if err != nil || string(data) != editedMain {
		t.Fatalf("MCP save overwrote external main edits: %s, %v", data, err)
	}
	reloaded, err := Load()
	if err != nil || len(reloaded.MCPServers) != 1 || reloaded.MCPServers["external"].Command != "external" {
		t.Fatalf("deleting an already removed service lost the concurrent addition: %v, %v", reloaded, err)
	}
	empty := reloaded.Clone()
	empty.MCPServers = nil
	if _, err := SaveChanges(t.Context(), *reloaded, empty); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(); err != nil || len(got.MCPServers) != 0 {
		t.Fatalf("deleting last service: %v, %v", got, err)
	}
}

func TestMCPChangesMergeAcrossWindowsAndRejectDivergentEdits(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	writeSettingsFixture(t, MCPPath(), `{"mcpServers":{"base":{"command":"base"}}}`)
	base, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	left, right := base.Clone(), base.Clone()
	left.MCPServers["docs"] = MCPServerConfig{Command: "docs"}
	right.MCPServers["notes"] = MCPServerConfig{Command: "notes"}
	right.AutoCompactPercent = 67
	if _, err := SaveChanges(t.Context(), *base, left); err != nil {
		t.Fatal(err)
	}
	committed, err := SaveChanges(t.Context(), *base, right)
	if err != nil || len(committed.MCPServers) != 3 || committed.MCPServers["docs"].Command != "docs" {
		t.Fatalf("two independent additions: %v, %v", committed.MCPServers, err)
	}
	if _, err := SaveChanges(t.Context(), *base, left); err != nil {
		t.Fatalf("repeating the original addition: %v", err)
	}
	fresh, err := Load()
	if err != nil || !sameSettingsJSON(fresh.MCPServers, committed.MCPServers) || fresh.AutoCompactPercent != 67 {
		t.Fatalf("reopened settings disagree with save: %v, %v", fresh, err)
	}
	first, second := fresh.Clone(), fresh.Clone()
	delete(first.MCPServers, "docs")
	second.MCPServers["docs"] = MCPServerConfig{Command: "modified"}
	delete(second.MCPServers, "base")
	second.AutoCompactPercent = 71
	if _, err := SaveChanges(t.Context(), *fresh, first); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveChanges(t.Context(), *fresh, second); err == nil || !strings.Contains(err.Error(), "docs") {
		t.Fatalf("changing a concurrently deleted server must identify the conflict: %v", err)
	}
	got, err := Load()
	if err != nil || !sameSettingsJSON(got.MCPServers, first.MCPServers) || got.AutoCompactPercent != 67 {
		t.Fatalf("rejected change partially committed: %v, %v", got, err)
	}
}

func TestFailedMCPSavePreservesMainConfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const original = `{"auto_compact_percent":65}`
	writeSettingsFixture(t, Path(), original)
	before, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(MCPPath(), 0700); err != nil {
		t.Fatal(err)
	}
	next := before.Clone()
	next.MCPServers = map[string]MCPServerConfig{"docs": {Command: "new"}}
	next.AutoCompactPercent = 55
	if _, err := SaveChanges(t.Context(), *before, next); err == nil {
		t.Fatal("saving to a directory succeeded")
	}
	main, err := os.ReadFile(Path())
	if err != nil || string(main) != original {
		t.Fatalf("failed MCP save changed main settings: %s, %v", main, err)
	}
}

func TestRoleSettingsSaveSkipsUnselectedUserMCP(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const invalidMCP = `{"mcpServers":42}`
	writeSettingsFixture(t, MCPPath(), invalidMCP)
	before, err := LoadForRole(false)
	if err != nil {
		t.Fatal(err)
	}
	changed := before.Clone()
	changed.AutoCompactPercent = 66
	// The management client constructs a fresh configuration from exposed fields.
	payload, err := json.Marshal(changed)
	if err != nil {
		t.Fatal(err)
	}
	var request Config
	if err := json.Unmarshal(payload, &request); err != nil {
		t.Fatal(err)
	}
	committed, err := SaveChanges(t.Context(), *before, request)
	if err != nil {
		t.Fatalf("saving a host setting opened an unused MCP source: %v", err)
	}
	// The view returned by the management API can be edited again.
	again := committed.Clone()
	again.AutoCompactPercent = 67
	if _, err := SaveChanges(t.Context(), committed, again); err != nil {
		t.Fatal(err)
	}
	if err := Save(again); err != nil {
		t.Fatal(err)
	}
	host, err := LoadForRole(false)
	if err != nil || host.AutoCompactPercent != 67 || len(host.MCPServers) != 0 {
		t.Fatalf("saved host settings: %v, %v", host, err)
	}
	file, err := os.ReadFile(MCPPath())
	if err != nil || string(file) != invalidMCP {
		t.Fatalf("unselected MCP definition changed: %s %v", file, err)
	}
	if _, err := Load(); err == nil {
		t.Fatal("the default host must diagnose its invalid MCP source")
	}
}

func TestUserMCPFileSizeLimit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const original = `{"mcpServers":{"a":{"command":"example"}}}`
	writeSettingsFixture(t, MCPPath(), original)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	next := cfg.Clone()
	server := next.MCPServers["a"]
	server.Args = []string{strings.Repeat("a", maxMCPBytes)}
	next.MCPServers["a"] = server
	if _, err := SaveChanges(t.Context(), *cfg, next); err == nil {
		t.Fatal("oversized MCP settings saved")
	}
	if got, err := os.ReadFile(MCPPath()); err != nil || string(got) != original {
		t.Fatalf("previous file changed: %v", err)
	}
	writeSettingsFixture(t, MCPPath(), original+strings.Repeat(" ", maxMCPBytes))
	if err := ReadMCPFiles(t.Context(), "", true).UserErr; !errors.Is(err, fs.ErrFileTooLarge) {
		t.Fatalf("oversized read: %v", err)
	}
}

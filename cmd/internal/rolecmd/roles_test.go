package rolecmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoleListCountsByModeAndSource(t *testing.T) {
	project, home := t.TempDir(), t.TempDir()
	t.Chdir(project)
	t.Setenv("HOME", home)
	for _, root := range []string{project, home} {
		dir := filepath.Join(root, ".nekocode", "roles", "reader")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "role.yaml"), []byte("schema_version: 2\nid: reader\ninstructions: Read\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(project, ".nekocode", "roles", "broken"), 0700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Run(t.Context(), []string{"list"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"5 total (Standard: 4, Super: 1)", "Standard builtin packages (2)\n  builtin/coder", "\n  builtin/explore", "Standard user packages (1)\n  user/reader", "Standard project packages (1)\n  project/reader", "Super built-in (1)\n  builtin/executor", "Discovery errors (1)\n  project/broken"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
}

func TestRoleLaunchApprovalCLI(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	t.Setenv("HOME", t.TempDir())
	dir := filepath.Join(root, ".nekocode", "roles", "reader")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"role.yaml":  "schema_version: 2\nid: reader\ninstructions: Review\nmcp: [{use: self/docs, tools: [lookup]}]\n",
		".mcp.json":  `{"mcpServers":{"docs":{"command":"./reader.exe"}}}`,
		"reader.exe": "offline fixture",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0700); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"mcp-approve", "project/reader", "self/docs", "--as", "delegated"}
	var out bytes.Buffer
	if err := Run(t.Context(), args, &out); err != nil {
		t.Fatal(err)
	}
	_, digest, ok := strings.Cut(strings.TrimSpace(out.String()), "Fingerprint: ")
	if !ok || len(digest) != 64 {
		t.Fatalf("preview %q", out.String())
	}
	out.Reset()
	if err := Run(t.Context(), append(args, "--fingerprint", digest), &out); err != nil || !strings.Contains(out.String(), "Approved.") {
		t.Fatalf("approve: %q, %v", out.String(), err)
	}
	if err := Run(t.Context(), []string{"mcp-approve", "project/reader", "self/unknown"}, &out); err == nil {
		t.Fatal("approved undeclared service")
	}
	if err := Run(t.Context(), []string{"mcp-login", "project/reader", "self/docs"}, &out); err == nil {
		t.Fatal("OAuth login accepted a stdio service")
	}
}

func TestLogoutRoleSourceWithoutServer(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(root, ".nekocode", "roles", "reader")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "role.yaml"), []byte("schema_version: 2\nid: reader\ninstructions: Read\nmcp: [{use: self/docs, tools: [read]}, {use: user/docs, tools: [read]}, {use: project/docs, tools: [read]}]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, base := range []string{dir, filepath.Join(home, ".nekocode"), filepath.Join(root, ".nekocode")} {
		if err := os.MkdirAll(base, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, ".mcp.json"), []byte(`{"mcpServers":{"docs":{"enabled":false,"url":"https://offline.invalid/mcp"}}}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, ref := range []string{"self/docs", "user/docs", "project/docs"} {
		var out bytes.Buffer
		if err := Run(t.Context(), []string{"mcp-logout", "project/reader", ref}, &out); err != nil || !strings.Contains(out.String(), "removed") {
			t.Fatalf("%s: %q, %v", ref, out.String(), err)
		}
	}
}

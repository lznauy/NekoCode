package lspcore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDefaultSpecsInvariants(t *testing.T) {
	seen := map[string]string{}
	for lang, s := range DefaultSpecs() {
		if s.Command == "" || s.LanguageID == "" || len(s.Extensions) == 0 {
			t.Errorf("lang %q: incomplete spec %+v", lang, s)
		}
		for _, ext := range s.Extensions {
			if prev, dup := seen[ext]; dup {
				t.Errorf("extension %q claimed by both %q and %q", ext, prev, lang)
			}
			seen[ext] = lang
		}
	}
	for _, ext := range []string{".mts", ".cts"} {
		if seen[ext] != "typescript" {
			t.Errorf("no TypeScript server for %s", ext)
		}
	}
	if seen[".go"] != "go" || seen[".rs"] != "rust" || seen[".cpp"] != "cpp" || seen[".cs"] != "csharp" {
		t.Errorf("unexpected routing: %v", seen)
	}
}

func TestExtensionRouting(t *testing.T) {
	m := NewManager(t.TempDir(), map[string]ServerSpec{
		"elixir": {Command: "no-such-elixir-ls-xyz", LanguageID: "elixir", Extensions: []string{".ex", ".exs"}, InstallHint: "mix archive.install"},
	})
	defer m.Close()

	if _, err := m.resolve(t.Context(), "a.ex"); !errors.As(err, new(*notInstalledError)) {
		t.Fatalf("configured-but-missing language should yield notInstalledError, got %v", err)
	}
	_, err := m.resolve(t.Context(), "a.go")
	if err == nil || !strings.Contains(err.Error(), "no language server") {
		t.Fatalf("unconfigured extension should report no server, got %v", err)
	}
}

func TestResolveDeadlineDuringStartup(t *testing.T) {
	const marker = "NEKOCODE_TEST_SLOW_LSP_INIT"
	if os.Getenv(marker) == "1" {
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	command, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager(t.TempDir(), map[string]ServerSpec{"go": {
		Command: command, Args: []string{"-test.run=^TestResolveDeadlineDuringStartup$"},
		LanguageID: "go", Extensions: []string{".go"}, Env: map[string]string{marker: "1"},
	}})
	defer m.Close()
	for i := 0; i < 2; i++ {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		result := make(chan error, 1)
		go func() { _, err := m.resolve(ctx, "a.go"); result <- err }()
		select {
		case err := <-result:
			cancel()
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("request %d: %v", i, err)
			}
		case <-time.After(4 * time.Second):
			cancel()
			t.Fatalf("request %d blocked on server startup after its deadline", i)
		}
	}
}

func TestDocumentLanguage(t *testing.T) {
	for _, tt := range []struct{ language, path, want string }{
		{"typescript", "view.tsx", "typescriptreact"}, {"typescript", "view.jsx", "javascriptreact"},
		{"typescript", "view.JS", "javascript"}, {"typescript", "main.mjs", "javascript"},
		{"typescript", "main.cjs", "javascript"}, {"typescript", "view.ts", "typescript"},
		{"cpp", "app.c", "c"}, {"cpp", "app.C", "cpp"}, {"cpp", "app.cpp", "cpp"},
		{"custom", "app.tsx", "custom"},
	} {
		if got := documentLanguage(tt.language, tt.path); got != tt.want {
			t.Errorf("language for %s: got %s, want %s", tt.path, got, tt.want)
		}
	}
}

func TestHoverRestartsExitedServer(t *testing.T) {
	const marker = "NEKOCODE_TEST_HOVER_SERVER"
	if os.Getenv(marker) == "1" {
		var server *conn
		opened := false
		server = newConn(os.Stdout, func(method string, _ json.RawMessage) {
			if method == "textDocument/didOpen" {
				opened = true
			}
		}, func(id json.RawMessage, method string, _ json.RawMessage) {
			switch method {
			case "initialize":
				_ = server.reply(id, map[string]any{"capabilities": map[string]any{"hoverProvider": true}})
			case "textDocument/hover":
				if opened {
					_ = server.reply(id, map[string]any{"contents": strconv.Itoa(os.Getpid())})
				} else {
					_ = server.reply(id, map[string]any{"contents": "document was never opened"})
				}
			default:
				_ = server.reply(id, nil)
			}
		})
		server.readLoop(os.Stdin)
		os.Exit(0)
	}
	command, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	path := filepath.Join(root, "test.go")
	if err := os.WriteFile(path, []byte("package sample\n"), 0600); err != nil {
		t.Fatal(err)
	}
	m := NewManager(root, map[string]ServerSpec{"go": {
		Command: command, Args: []string{"-test.run=^TestHoverRestartsExitedServer$"},
		LanguageID: "go", Extensions: []string{".go"}, Env: map[string]string{marker: "1"},
	}})
	defer m.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	first, err := m.Hover(ctx, path, 1, "sample")
	if err != nil {
		t.Fatal(err)
	}
	old := m.clients["go"]
	if first != strconv.Itoa(old.cmd.Process.Pid) {
		t.Fatalf("first hover did not open its source document: %q", first)
	}
	if err := old.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-old.conn.closed:
	case <-ctx.Done():
		t.Fatal("test server did not disconnect")
	}
	var group sync.WaitGroup
	pids := make(chan string, 4)
	for range cap(pids) {
		group.Go(func() {
			pid, err := m.Hover(ctx, path, 1, "sample")
			if err != nil {
				t.Errorf("hover after server exit: %v", err)
				return
			}
			pids <- pid
		})
	}
	group.Wait()
	close(pids)
	for pid := range pids {
		if pid == first || pid != strconv.Itoa(m.clients["go"].cmd.Process.Pid) {
			t.Errorf("concurrent requests did not share the replacement: old=%q reply=%q", first, pid)
		}
	}
}

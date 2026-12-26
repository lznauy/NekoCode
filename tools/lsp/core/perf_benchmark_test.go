package lspcore

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBenchMockLSPHelper(t *testing.T) {
	const marker = "NEKOCODE_BENCH_MOCK_LSP"
	if os.Getenv(marker) != "1" {
		return
	}
	var server *conn
	server = newConn(os.Stdout, func(method string, params json.RawMessage) {
		if method == "textDocument/didOpen" || method == "textDocument/didChange" {
			var p struct {
				TextDocument struct {
					URI     string `json:"uri"`
					Version int    `json:"version"`
				} `json:"textDocument"`
			}
			_ = json.Unmarshal(params, &p)
			// Simulate a fast real server publishing diagnostics in ~2ms.
			go func(uri string, ver int) {
				time.Sleep(2 * time.Millisecond)
				_ = server.notify("textDocument/publishDiagnostics", map[string]any{
					"uri":         uri,
					"version":     ver,
					"diagnostics": []any{},
				})
			}(p.TextDocument.URI, p.TextDocument.Version)
		}
	}, func(id json.RawMessage, method string, params json.RawMessage) {
		switch method {
		case "initialize":
			_ = server.reply(id, map[string]any{
				"capabilities": map[string]any{
					"hoverProvider":      true,
					"referencesProvider": true,
				},
			})
		case "textDocument/hover":
			_ = server.reply(id, map[string]any{"contents": "func helper()"})
		case "textDocument/references":
			var p struct {
				TextDocument struct {
					URI string `json:"uri"`
				} `json:"textDocument"`
			}
			_ = json.Unmarshal(params, &p)
			_ = server.reply(id, []map[string]any{{
				"uri": p.TextDocument.URI,
				"range": map[string]any{
					"start": map[string]any{"line": 2, "character": 5},
					"end":   map[string]any{"line": 2, "character": 11},
				},
			}})
		default:
			_ = server.reply(id, nil)
		}
	})
	server.readLoop(os.Stdin)
	os.Exit(0)
}

func newBenchLSPManager(b *testing.B, root string) *Manager {
	b.Helper()
	exe, err := os.Executable()
	if err != nil {
		b.Fatal(err)
	}
	return NewManager(root, map[string]ServerSpec{
		"go": {
			Command:    exe,
			Args:       []string{"-test.run=^TestBenchMockLSPHelper$"},
			LanguageID: "go",
			Extensions: []string{".go"},
			Env:        map[string]string{"NEKOCODE_BENCH_MOCK_LSP": "1"},
		},
	})
}

func BenchmarkRealLSPDiagnosticsWait(b *testing.B) {
	root := b.TempDir()
	path := filepath.Join(root, "app.go")
	mgr := newBenchLSPManager(b, root)
	defer mgr.Close()

	ctx := context.Background()
	if err := os.WriteFile(path, []byte("package app\n\nfunc helper() {}\n"), 0644); err != nil {
		b.Fatal(err)
	}
	// Warm up server process startup.
	if _, err := mgr.Diagnostics(ctx, path); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	iter := 0
	for b.Loop() {
		iter++
		b.StopTimer()
		content := fmt.Sprintf("package app\n\nfunc helper() { _ = %d }\n", iter)
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		if _, err := mgr.Diagnostics(ctx, path); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRealLSPEnsureSyncedParallel(b *testing.B) {
	root := b.TempDir()
	path := filepath.Join(root, "big.go")
	var sb strings.Builder
	sb.WriteString("package app\n\nfunc helper() {}\n")
	for i := 0; i < 4000; i++ {
		fmt.Fprintf(&sb, "// filler line %d with realistic source code content\n", i)
	}
	if err := os.WriteFile(path, []byte(sb.String()), 0644); err != nil {
		b.Fatal(err)
	}
	mgr := newBenchLSPManager(b, root)
	defer mgr.Close()

	ctx := context.Background()
	if _, err := mgr.Hover(ctx, path, 3, "helper"); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := mgr.Hover(ctx, path, 3, "helper"); err != nil {
					b.Error(err)
				}
			}()
		}
		wg.Wait()
	}
}

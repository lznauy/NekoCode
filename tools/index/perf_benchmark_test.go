package index

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/tools/index/internal/indexer"
)

func indexRepoRoot(b *testing.B) string {
	b.Helper()
	wd, err := os.Getwd()
	if err != nil {
		b.Fatal(err)
	}
	return filepath.Dir(filepath.Dir(wd))
}

func BenchmarkRealIndexFullBuild(b *testing.B) {
	root := indexRepoRoot(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		dbPath := filepath.Join(b.TempDir(), "index.db")
		idx, err := indexer.NewIndexer(dbPath)
		if err != nil {
			b.Fatal(err)
		}
		b.StartTimer()

		g, err := idx.IndexAll(root)
		if err != nil || len(g.Nodes) == 0 {
			b.Fatalf("IndexAll failed: %v", err)
		}

		b.StopTimer()
		_ = idx.Close()
	}
}

func BenchmarkRealIndexColdStartNoChanges(b *testing.B) {
	root := indexRepoRoot(b)
	dbPath := filepath.Join(b.TempDir(), "index.db")
	idx, err := indexer.NewIndexer(dbPath)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := idx.IndexAll(root); err != nil {
		b.Fatal(err)
	}
	if err := idx.Close(); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		idx, err := indexer.NewIndexer(dbPath)
		if err != nil {
			b.Fatal(err)
		}
		b.StartTimer()

		g, err := idx.LoadOrBuild(root)
		if err != nil || len(g.Nodes) == 0 {
			b.Fatalf("LoadOrBuild failed: %v", err)
		}

		b.StopTimer()
		_ = idx.Close()
	}
}

func BenchmarkRealIndexBatchUpdate30Files(b *testing.B) {
	root := indexRepoRoot(b)
	var targets []string
	_ = filepath.WalkDir(filepath.Join(root, "tools"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		targets = append(targets, p)
		if len(targets) >= 30 {
			return filepath.SkipAll
		}
		return nil
	})
	baseContents := make([][]byte, len(targets))
	for i, p := range targets {
		data, err := os.ReadFile(p)
		if err != nil {
			b.Fatal(err)
		}
		baseContents[i] = data
	}

	dbPath := filepath.Join(b.TempDir(), "index.db")
	idx, err := indexer.NewIndexer(dbPath)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = idx.Close() }()
	g, err := idx.IndexAll(root)
	if err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for iter := 1; iter <= b.N; iter++ {
		changes := make([]indexer.FileChange, len(targets))
		suffix := fmt.Sprintf("\n// bench-iter-%d\n", iter)
		for i, p := range targets {
			buf := make([]byte, len(baseContents[i])+len(suffix))
			copy(buf, baseContents[i])
			copy(buf[len(baseContents[i]):], suffix)
			changes[i] = indexer.FileChange{Path: p, Content: buf}
		}
		if err := idx.ApplyChanges(g, root, changes); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRealIndexQueries(b *testing.B) {
	root := indexRepoRoot(b)
	dbPath := filepath.Join(b.TempDir(), "index.db")
	idx, err := indexer.NewIndexer(dbPath)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = idx.Close() }()
	g, err := idx.IndexAll(root)
	if err != nil {
		b.Fatal(err)
	}

	b.Run("FindNodesByName_Exact", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if len(g.FindNodesByName("NewManager")) == 0 {
				b.Fatal("expected hits")
			}
		}
	})
	b.Run("FindNodesByName_Substring", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if len(g.FindNodesByName("Execute")) == 0 {
				b.Fatal("expected hits")
			}
		}
	})
	b.Run("QueryDeps", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_ = g.QueryDeps("tools/executor")
		}
	})
	b.Run("QueryFile", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if len(g.QueryFile("executor")) == 0 {
				b.Fatal("expected files")
			}
		}
	})
}

//go:build unix

package indexer

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"nekocode/internal/testutil"
)

func TestReloadRemovesSourceReplacedBySocket(t *testing.T) {
	dir := t.TempDir()
	idx, err := NewIndexer(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, idx.Close)
	for _, name := range []string{"stay.go", "old.go"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("package p"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := idx.LoadOrBuild(dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "old.go")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// A relative address keeps this test within the Unix socket path limit.
	t.Chdir(dir)
	listener, err := net.Listen("unix", "old.go")
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Cleanup(t, listener.Close)
	g, err := idx.LoadOrBuild(dir)
	if err != nil {
		t.Fatal(err)
	}
	if g.HasFileInfo(path) || !g.HasFileInfo(filepath.Join(dir, "stay.go")) {
		t.Fatal("expected only the remaining regular file in the index")
	}
}

package db

import (
	"context"
	"fmt"

	graphpkg "nekocode/tools/index/internal/graph"
	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"
)

func (d *DB) writeTransaction(write func(*sqlite.Conn) error) (err error) {
	conn, err := d.pool.Take(context.Background())
	if err != nil {
		return err
	}
	defer d.pool.Put(conn)
	end, err := sqlitex.ImmediateTransaction(conn)
	if err != nil {
		return err
	}
	defer end(&err)
	return write(conn)
}

// ReplaceFile commits a file's symbols, edges and hash atomically. All writes
// share one connection and reuse its prepared statements across files.
func (d *DB) ReplaceFile(path, hash, lang string, nodes []*graphpkg.Node, edges []*graphpkg.Edge) error {
	return d.writeTransaction(func(conn *sqlite.Conn) error {
		if err := deleteFile(conn, path); err != nil {
			return fmt.Errorf("delete old file: %w", err)
		}
		for _, n := range nodes {
			if err := saveNode(conn, n); err != nil {
				return fmt.Errorf("save node: %w", err)
			}
		}
		for _, e := range edges {
			if err := saveEdge(conn, e); err != nil {
				return fmt.Errorf("save edge: %w", err)
			}
		}
		return saveFile(conn, path, hash, lang)
	})
}

// ReplaceGraph publishes a complete rebuild, including its format version and
// full-text entries, in one transaction. Readers can keep using the old graph
// until the replacement commits.
func (d *DB) ReplaceGraph(g *graphpkg.Graph, version string) error {
	return d.writeTransaction(func(conn *sqlite.Conn) error {
		if err := clearGraph(conn); err != nil {
			return err
		}
		for _, node := range g.Nodes {
			if err := saveNode(conn, node); err != nil {
				return err
			}
		}
		for _, edge := range g.Edges {
			if err := saveEdge(conn, edge); err != nil {
				return err
			}
		}
		for file := range g.Files() {
			if err := saveFile(conn, file.Path, file.ContentHash, file.Language); err != nil {
				return err
			}
		}
		return setMetadata(conn, "index_version", version)
	})
}

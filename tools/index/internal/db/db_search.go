package db

import (
	"context"
	"fmt"

	graphpkg "nekocode/tools/index/internal/graph"
)

// SearchFTS performs a full-text search on node names, signatures, and docs.
func (d *DB) SearchFTS(query string, limit int) ([]*graphpkg.Node, error) {
	if limit <= 0 {
		limit = 20
	}
	conn, err := d.pool.Take(context.Background())
	if err != nil {
		return nil, err
	}
	defer d.pool.Put(conn)

	stmt, _, err := conn.PrepareTransient(`
		SELECT n.id, n.name, n.kind, n.file, n.line, n.end_line, n.pkg_path, n.signature, n.doc, n.visibility
		FROM nodes_fts fts
		JOIN nodes n ON n.id = fts.rowid
		WHERE nodes_fts MATCH ?
		ORDER BY rank
		LIMIT ?
	`)
	if err != nil {
		return nil, fmt.Errorf("fts search: %w", err)
	}
	defer func() { _ = stmt.Finalize() }()

	stmt.BindText(1, query)
	stmt.BindInt64(2, int64(limit))

	var nodes []*graphpkg.Node
	for {
		hasRow, err := stmt.Step()
		if err != nil {
			return nil, fmt.Errorf("fts step: %w", err)
		}
		if !hasRow {
			break
		}
		nodes = append(nodes, scanNode(stmt))
	}
	return nodes, nil
}

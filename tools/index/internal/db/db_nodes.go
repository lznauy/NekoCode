package db

import (
	"context"

	graphpkg "nekocode/tools/index/internal/graph"

	"zombiezen.com/go/sqlite"
)

// SaveNode inserts or updates a node.
func (d *DB) SaveNode(n *graphpkg.Node) error {
	conn, err := d.pool.Take(context.Background())
	if err != nil {
		return err
	}
	defer d.pool.Put(conn)
	return saveNode(conn, n)
}

func saveNode(conn *sqlite.Conn, n *graphpkg.Node) error {
	stmt, err := conn.Prepare(`
		INSERT INTO nodes (id, name, kind, file, line, end_line, pkg_path, signature, doc, visibility)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name=excluded.name, kind=excluded.kind, file=excluded.file,
			line=excluded.line, end_line=excluded.end_line, pkg_path=excluded.pkg_path,
			signature=excluded.signature, doc=excluded.doc, visibility=excluded.visibility
	`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Reset() }()
	stmt.BindInt64(1, n.ID)
	stmt.BindText(2, n.Name)
	stmt.BindText(3, string(n.Kind))
	stmt.BindText(4, n.File)
	stmt.BindInt64(5, int64(n.Line))
	stmt.BindInt64(6, int64(n.EndLine))
	stmt.BindText(7, n.PkgPath)
	stmt.BindText(8, n.Signature)
	stmt.BindText(9, n.Doc)
	stmt.BindText(10, n.Visibility)
	_, err = stmt.Step()
	return err
}

func insertNodeFresh(stmt *sqlite.Stmt, n *graphpkg.Node) error {
	stmt.BindInt64(1, n.ID)
	stmt.BindText(2, n.Name)
	stmt.BindText(3, string(n.Kind))
	stmt.BindText(4, n.File)
	stmt.BindInt64(5, int64(n.Line))
	stmt.BindInt64(6, int64(n.EndLine))
	stmt.BindText(7, n.PkgPath)
	stmt.BindText(8, n.Signature)
	stmt.BindText(9, n.Doc)
	stmt.BindText(10, n.Visibility)
	_, err := stmt.Step()
	resetErr := stmt.Reset()
	if err != nil {
		return err
	}
	return resetErr
}

// SaveEdge inserts an edge.
func (d *DB) SaveEdge(e *graphpkg.Edge) error {
	conn, err := d.pool.Take(context.Background())
	if err != nil {
		return err
	}
	defer d.pool.Put(conn)
	return saveEdge(conn, e)
}

func saveEdge(conn *sqlite.Conn, e *graphpkg.Edge) error {
	stmt, err := conn.Prepare(`
		INSERT INTO edges (id, from_id, to_id, kind, file, line, callee_name, import_path)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return err
	}
	return insertEdgeStmt(stmt, e)
}

func insertEdgeStmt(stmt *sqlite.Stmt, e *graphpkg.Edge) error {
	stmt.BindInt64(1, e.ID)
	stmt.BindInt64(2, e.FromID)
	if e.ToID != 0 {
		stmt.BindInt64(3, e.ToID)
	} else {
		stmt.BindNull(3)
	}
	stmt.BindText(4, string(e.Kind))
	stmt.BindText(5, e.File)
	stmt.BindInt64(6, int64(e.Line))
	stmt.BindText(7, e.CalleeName)
	stmt.BindText(8, e.ImportPath)
	_, err := stmt.Step()
	resetErr := stmt.Reset()
	if err != nil {
		return err
	}
	return resetErr
}

// NodeCount returns the number of indexed nodes.
func (d *DB) NodeCount() int {
	conn, err := d.pool.Take(context.Background())
	if err != nil {
		return 0
	}
	defer d.pool.Put(conn)

	stmt, _, err := conn.PrepareTransient("SELECT COUNT(*) FROM nodes")
	if err != nil {
		return 0
	}
	defer func() { _ = stmt.Finalize() }()

	if hasRow, _ := stmt.Step(); hasRow {
		return stmt.ColumnInt(0)
	}
	return 0
}

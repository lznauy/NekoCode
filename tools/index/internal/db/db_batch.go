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

// BatchTx executes multiple per-file operations inside one outer SQLite
// transaction using per-file savepoints so a single failing file rolls back
// cleanly while all earlier successful files in the batch commit in one fsync.
type BatchTx struct {
	conn *sqlite.Conn
}

// RunBatch opens one outer transaction. Earlier successful per-file savepoints
// are committed even if a later step returns an error, matching independent
// per-file commit semantics at single-transaction speed. committed reports
// whether the outer transaction actually committed to SQLite so callers can
// keep in-memory state consistent if COMMIT fails or rolls back.
func (d *DB) RunBatch(fn func(tx *BatchTx) error) (committed bool, err error) {
	conn, err := d.pool.Take(context.Background())
	if err != nil {
		return false, err
	}
	defer d.pool.Put(conn)
	if err := sqlitex.ExecuteTransient(conn, "BEGIN IMMEDIATE", nil); err != nil {
		return false, err
	}
	finished := false
	defer func() {
		if !finished && !conn.AutocommitEnabled() {
			_ = sqlitex.ExecuteTransient(conn, "ROLLBACK", nil)
		}
	}()
	runErr := fn(&BatchTx{conn: conn})
	if !conn.AutocommitEnabled() {
		if commitErr := sqlitex.ExecuteTransient(conn, "COMMIT", nil); commitErr != nil {
			if !conn.AutocommitEnabled() {
				_ = sqlitex.ExecuteTransient(conn, "ROLLBACK", nil)
			}
			finished = true
			if runErr != nil {
				return false, runErr
			}
			return false, commitErr
		}
		finished = true
		return true, runErr
	}
	finished = true
	return false, runErr
}

func (b *BatchTx) withSavepoint(fn func(conn *sqlite.Conn) error) error {
	if err := sqlitex.ExecuteTransient(b.conn, "SAVEPOINT sp_file", nil); err != nil {
		return err
	}
	if err := fn(b.conn); err != nil {
		_ = sqlitex.ExecuteTransient(b.conn, "ROLLBACK TO SAVEPOINT sp_file", nil)
		_ = sqlitex.ExecuteTransient(b.conn, "RELEASE SAVEPOINT sp_file", nil)
		return err
	}
	return sqlitex.ExecuteTransient(b.conn, "RELEASE SAVEPOINT sp_file", nil)
}

func (b *BatchTx) GetFileHash(path string) string {
	stmt, err := b.conn.Prepare("SELECT content_hash FROM files WHERE path = ?;")
	if err != nil {
		return ""
	}
	defer func() { _ = stmt.Reset() }()
	stmt.BindText(1, path)
	if hasRow, err := stmt.Step(); err != nil || !hasRow {
		return ""
	}
	return stmt.ColumnText(0)
}

func (b *BatchTx) DeleteFile(path string) error {
	return b.withSavepoint(func(conn *sqlite.Conn) error {
		return deleteFile(conn, path)
	})
}

func (b *BatchTx) ReplaceFile(path, hash, lang string, mtimeNS, size int64, nodes []*graphpkg.Node, edges []*graphpkg.Edge) error {
	return b.withSavepoint(func(conn *sqlite.Conn) error {
		return replaceFileOnConn(conn, path, hash, lang, mtimeNS, size, nodes, edges)
	})
}

func replaceFileOnConn(conn *sqlite.Conn, path, hash, lang string, mtimeNS, size int64, nodes []*graphpkg.Node, edges []*graphpkg.Edge) error {
	if err := deleteFile(conn, path); err != nil {
		return fmt.Errorf("delete old file: %w", err)
	}
	nodeStmt, err := conn.Prepare(`
		INSERT INTO nodes (id, name, kind, file, line, end_line, pkg_path, signature, doc, visibility)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name=excluded.name, kind=excluded.kind, file=excluded.file,
			line=excluded.line, end_line=excluded.end_line, pkg_path=excluded.pkg_path,
			signature=excluded.signature, doc=excluded.doc, visibility=excluded.visibility
	`)
	if err != nil {
		return fmt.Errorf("prepare node insert: %w", err)
	}
	for _, n := range nodes {
		if err := insertNodeFresh(nodeStmt, n); err != nil {
			return fmt.Errorf("save node: %w", err)
		}
	}
	edgeStmt, err := conn.Prepare(`
		INSERT INTO edges (id, from_id, to_id, kind, file, line, callee_name, import_path)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return fmt.Errorf("prepare edge insert: %w", err)
	}
	for _, e := range edges {
		if err := insertEdgeStmt(edgeStmt, e); err != nil {
			return fmt.Errorf("save edge: %w", err)
		}
	}
	return saveFileWithStat(conn, path, hash, lang, mtimeNS, size)
}

// ReplaceFile commits a file's symbols, edges and hash atomically. All writes
// share one connection and reuse its prepared statements across files.
func (d *DB) ReplaceFile(path, hash, lang string, nodes []*graphpkg.Node, edges []*graphpkg.Edge) error {
	return d.writeTransaction(func(conn *sqlite.Conn) error {
		return replaceFileOnConn(conn, path, hash, lang, 0, 0, nodes, edges)
	})
}

// ReplaceGraph publishes a complete rebuild, including its format version and
// full-text entries, in one transaction. Readers can keep using the old graph
// until the replacement commits.
func (d *DB) ReplaceGraph(g *graphpkg.Graph, version string) error {
	return d.writeTransaction(func(conn *sqlite.Conn) error {
		// Drop FTS triggers and secondary indexes during bulk rebuild, then
		// rebuild FTS5 and recreate indexes once inside the same atomic transaction.
		if err := sqlitex.ExecScript(conn, `
			DROP TRIGGER IF EXISTS nodes_ai;
			DROP TRIGGER IF EXISTS nodes_ad;
			DROP TRIGGER IF EXISTS nodes_au;
			DROP INDEX IF EXISTS idx_nodes_name;
			DROP INDEX IF EXISTS idx_nodes_file;
			DROP INDEX IF EXISTS idx_nodes_kind;
			DROP INDEX IF EXISTS idx_edges_from;
			DROP INDEX IF EXISTS idx_edges_to;
			DROP INDEX IF EXISTS idx_edges_kind;
		`); err != nil {
			return err
		}
		if err := clearGraph(conn); err != nil {
			return err
		}
		nodeStmt, err := conn.Prepare(`
			INSERT INTO nodes (id, name, kind, file, line, end_line, pkg_path, signature, doc, visibility)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`)
		if err != nil {
			return err
		}
		for _, node := range g.Nodes {
			if err := insertNodeFresh(nodeStmt, node); err != nil {
				return err
			}
		}
		edgeStmt, err := conn.Prepare(`
			INSERT INTO edges (id, from_id, to_id, kind, file, line, callee_name, import_path)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		`)
		if err != nil {
			return err
		}
		for _, edge := range g.Edges {
			if err := insertEdgeStmt(edgeStmt, edge); err != nil {
				return err
			}
		}
		for file := range g.Files() {
			if err := saveFileWithStat(conn, file.Path, file.ContentHash, file.Language, file.MtimeNS, file.Size); err != nil {
				return err
			}
		}
		if err := sqlitex.ExecScript(conn, `
			INSERT INTO nodes_fts(nodes_fts) VALUES('rebuild');
			CREATE TRIGGER nodes_ai AFTER INSERT ON nodes BEGIN
				INSERT INTO nodes_fts(rowid, name, signature, doc)
				VALUES (new.id, new.name, new.signature, new.doc);
			END;
			CREATE TRIGGER nodes_ad AFTER DELETE ON nodes BEGIN
				INSERT INTO nodes_fts(nodes_fts, rowid, name, signature, doc)
				VALUES ('delete', old.id, old.name, old.signature, old.doc);
			END;
			CREATE TRIGGER nodes_au AFTER UPDATE ON nodes BEGIN
				INSERT INTO nodes_fts(nodes_fts, rowid, name, signature, doc)
				VALUES ('delete', old.id, old.name, old.signature, old.doc);
				INSERT INTO nodes_fts(rowid, name, signature, doc)
				VALUES (new.id, new.name, new.signature, new.doc);
			END;
			CREATE INDEX idx_nodes_name ON nodes(name);
			CREATE INDEX idx_nodes_file ON nodes(file);
			CREATE INDEX idx_nodes_kind ON nodes(kind);
			CREATE INDEX idx_edges_from ON edges(from_id);
			CREATE INDEX idx_edges_to ON edges(to_id);
			CREATE INDEX idx_edges_kind ON edges(kind);
		`); err != nil {
			return err
		}
		return setMetadata(conn, "index_version", version)
	})
}

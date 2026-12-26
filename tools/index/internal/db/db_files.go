package db

import (
	"context"

	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"
)

// SaveFile records a file's content hash.
func (d *DB) SaveFile(path, hash, lang string) error {
	conn, err := d.pool.Take(context.Background())
	if err != nil {
		return err
	}
	defer d.pool.Put(conn)
	return saveFile(conn, path, hash, lang)
}

func saveFile(conn *sqlite.Conn, path, hash, lang string) error {
	return saveFileWithStat(conn, path, hash, lang, 0, 0)
}

func saveFileWithStat(conn *sqlite.Conn, path, hash, lang string, mtimeNS, size int64) error {
	stmt, err := conn.Prepare(`
		INSERT INTO files (path, content_hash, language, mtime_ns, size)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET
			content_hash=excluded.content_hash,
			language=excluded.language,
			mtime_ns=excluded.mtime_ns,
			size=excluded.size
	`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Reset() }()
	stmt.BindText(1, path)
	stmt.BindText(2, hash)
	stmt.BindText(3, lang)
	stmt.BindInt64(4, mtimeNS)
	stmt.BindInt64(5, size)
	_, err = stmt.Step()
	return err
}

// GetFileHash returns the stored content hash for a file.
func (d *DB) GetFileHash(path string) string {
	conn, err := d.pool.Take(context.Background())
	if err != nil {
		return ""
	}
	defer d.pool.Put(conn)

	stmt, _, err := conn.PrepareTransient("SELECT content_hash FROM files WHERE path = ?;")
	if err != nil {
		return ""
	}
	defer func() { _ = stmt.Finalize() }()

	stmt.BindText(1, path)
	if hasRow, err := stmt.Step(); err != nil || !hasRow {
		return ""
	}
	return stmt.ColumnText(0)
}

// LoadFileHashes returns the indexed file hash map from the database.
func (d *DB) LoadFileHashes() (map[string]string, error) {
	conn, err := d.pool.Take(context.Background())
	if err != nil {
		return nil, err
	}
	defer d.pool.Put(conn)

	stmt, _, err := conn.PrepareTransient("SELECT path, content_hash FROM files;")
	if err != nil {
		return nil, err
	}
	defer func() { _ = stmt.Finalize() }()

	out := make(map[string]string)
	for {
		hasRow, err := stmt.Step()
		if err != nil {
			return nil, err
		}
		if !hasRow {
			break
		}
		out[stmt.ColumnText(0)] = stmt.ColumnText(1)
	}
	return out, nil
}

// DeleteFile removes a file and all its nodes/edges.
func (d *DB) DeleteFile(path string) (err error) {
	conn, err := d.pool.Take(context.Background())
	if err != nil {
		return err
	}
	defer d.pool.Put(conn)

	endFn, err := sqlitex.ImmediateTransaction(conn)
	if err != nil {
		return err
	}
	defer endFn(&err)

	return deleteFile(conn, path)
}

func deleteFile(conn *sqlite.Conn, path string) error {
	// Keep named incoming references so unchanged callers can bind to a new
	// target after this file is replaced. Anonymous edges still cascade away.
	// Split OR into two indexed deletes so SQLite uses idx_edges_from and idx_edges_to
	// instead of full-scanning the edges table.
	if err := sqlitex.Execute(conn, `UPDATE edges SET to_id = NULL
        WHERE to_id IN (SELECT id FROM nodes WHERE file = ?)
        AND (COALESCE(callee_name, '') <> '' OR COALESCE(import_path, '') <> '')`,
		&sqlitex.ExecOptions{Args: []any{path}}); err != nil {
		return err
	}
	if err := sqlitex.Execute(conn, `DELETE FROM edges WHERE from_id IN (SELECT id FROM nodes WHERE file = ?)`,
		&sqlitex.ExecOptions{Args: []any{path}}); err != nil {
		return err
	}
	if err := sqlitex.Execute(conn, `DELETE FROM edges WHERE to_id IN (SELECT id FROM nodes WHERE file = ?)`,
		&sqlitex.ExecOptions{Args: []any{path}}); err != nil {
		return err
	}
	if err := sqlitex.Execute(conn, "DELETE FROM nodes WHERE file = ?",
		&sqlitex.ExecOptions{Args: []any{path}}); err != nil {
		return err
	}
	return sqlitex.Execute(conn, "DELETE FROM files WHERE path = ?",
		&sqlitex.ExecOptions{Args: []any{path}})
}

// FileCount returns the number of indexed files.
func (d *DB) FileCount() int {
	conn, err := d.pool.Take(context.Background())
	if err != nil {
		return 0
	}
	defer d.pool.Put(conn)

	stmt, _, err := conn.PrepareTransient("SELECT COUNT(*) FROM files")
	if err != nil {
		return 0
	}
	defer func() { _ = stmt.Finalize() }()

	if hasRow, _ := stmt.Step(); hasRow {
		return stmt.ColumnInt(0)
	}
	return 0
}

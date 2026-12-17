package db

import (
	"errors"
	"fmt"
	"os"

	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"
)

// DB wraps SQLite operations for the code graph.
type DB struct {
	pool *sqlitex.Pool
}

// OpenDB opens or creates a SQLite database at the given path.
func OpenDB(path string) (*DB, error) {
	if err := initializeSchema(path); err != nil {
		return nil, fmt.Errorf("open index: %w", err)
	}
	pool, err := sqlitex.NewPool(path, sqlitex.PoolOptions{
		PrepareConn: func(conn *sqlite.Conn) error {
			return sqlitex.ExecuteTransient(conn, "PRAGMA foreign_keys = ON", nil)
		},
	})
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}
	return &DB{pool: pool}, nil
}

// Check the on-disk format before opening the pool, which enables WAL and
// changes the database header. Only a new, empty database can be initialized.
func initializeSchema(path string) (err error) {
	// A writable connection can checkpoint an old WAL when closed, even
	// without executing any SQL writes. Inspect existing files read-only.
	info, err := os.Stat(path)
	if err == nil && info.Size() != 0 {
		conn, err := sqlite.OpenConn(path, sqlite.OpenReadOnly)
		if err != nil {
			return err
		}
		current, checkErr := checkSchema(conn)
		if err := errors.Join(checkErr, conn.Close()); err != nil || current {
			return err
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	conn, err := sqlite.OpenConn(path, sqlite.OpenReadWrite|sqlite.OpenCreate)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	end, err := sqlitex.ImmediateTransaction(conn)
	if err != nil {
		return err
	}
	defer end(&err)
	// Another opener may have initialized the database while we waited.
	if current, err := checkSchema(conn); err != nil || current {
		return err
	}
	if err := sqlitex.ExecScript(conn, schemaSQL); err != nil {
		return err
	}
	return sqlitex.ExecuteTransient(conn, fmt.Sprintf("PRAGMA user_version = %d", schemaVersion), nil)
}

// checkSchema returns false without error only for a fresh database.
func checkSchema(conn *sqlite.Conn) (bool, error) {
	var version int
	var hasSchema bool
	err := sqlitex.ExecuteTransient(conn, "SELECT user_version, EXISTS (SELECT 1 FROM sqlite_schema) FROM pragma_user_version", &sqlitex.ExecOptions{
		ResultFunc: func(stmt *sqlite.Stmt) error {
			version, hasSchema = stmt.ColumnInt(0), stmt.ColumnBool(1)
			return nil
		},
	})
	if err != nil {
		return false, err
	}
	if version == schemaVersion && hasSchema {
		return true, nil
	}
	if version == 0 && !hasSchema {
		return false, nil
	}
	return false, fmt.Errorf("unsupported index schema version %d; run /index rebuild", version)
}

// Close closes the database.
func (d *DB) Close() error {
	return d.pool.Close()
}

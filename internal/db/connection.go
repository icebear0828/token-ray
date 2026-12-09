package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"sync"

	sqlite3 "github.com/mattn/go-sqlite3"
)

const readPoolSize = 4

type DB struct {
	conn     *sql.DB
	readConn *sql.DB

	offsetMu       sync.RWMutex
	offsetLoaded   bool
	offsets        map[string]int64
	offsetGen      uint64
	offsetWriters  int
	offsetConflict bool
}

type sqliteConnector struct {
	dsn    string
	driver *sqlite3.SQLiteDriver
}

func (c *sqliteConnector) Connect(_ context.Context) (driver.Conn, error) {
	return c.driver.Open(c.dsn)
}

func (c *sqliteConnector) Driver() driver.Driver {
	return c.driver
}

func openSQLitePool(dsn string, pragmas []string, maxOpen int) *sql.DB {
	drv := &sqlite3.SQLiteDriver{
		ConnectHook: func(sc *sqlite3.SQLiteConn) error {
			for _, stmt := range pragmas {
				if _, err := sc.Exec(stmt, nil); err != nil {
					return err
				}
			}
			return nil
		},
	}
	pool := sql.OpenDB(&sqliteConnector{dsn: dsn, driver: drv})
	pool.SetMaxOpenConns(maxOpen)
	pool.SetMaxIdleConns(maxOpen)
	return pool
}

func isInMemoryDSN(dsn string) bool {
	trimmed := strings.TrimSpace(dsn)
	if trimmed == "" || trimmed == ":memory:" {
		return true
	}
	lower := strings.ToLower(trimmed)
	return strings.Contains(lower, ":memory:") || strings.Contains(lower, "mode=memory")
}

func New(dsn string) (*DB, error) {
	// Enforce single write connection to prevent concurrent write locks in WAL mode.
	// WAL + NORMAL is safe against corruption and avoids an fsync per commit;
	// temp_store=MEMORY and a 64MB page cache cut disk reads on large databases.
	writePragmas := []string{
		"PRAGMA busy_timeout=5000",
		"PRAGMA journal_mode=WAL",
		"PRAGMA synchronous=NORMAL",
		"PRAGMA temp_store=MEMORY",
		"PRAGMA cache_size=-64000",
	}
	conn := openSQLitePool(dsn, writePragmas, 1)

	if err := initSchema(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}

	readConn := conn
	if !isInMemoryDSN(dsn) {
		readPragmas := []string{
			"PRAGMA busy_timeout=5000",
			"PRAGMA query_only=ON",
			"PRAGMA temp_store=MEMORY",
			"PRAGMA cache_size=-64000",
		}
		readConn = openSQLitePool(dsn, readPragmas, readPoolSize)
		if err := readConn.Ping(); err != nil {
			_ = readConn.Close()
			_ = conn.Close()
			return nil, err
		}
	}

	return &DB{conn: conn, readConn: readConn}, nil
}

func (d *DB) Close() error {
	var firstErr error
	if d.readConn != nil && d.readConn != d.conn {
		firstErr = d.readConn.Close()
	}
	if d.conn != nil {
		if err := d.conn.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

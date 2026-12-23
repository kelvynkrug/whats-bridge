// Package store is the only owner of the daemon's SQLite database (wa.db): messages,
// chats, contacts, group members, media, send drafts, sends, the audit trail and call
// metrics. No other package opens the database directly.
//
// Writes go through a single connection, so goroutines never race for the write lock and
// never see SQLITE_BUSY from this process. Reads use a separate pool of read-only
// connections that, in WAL mode, run concurrently with the writer.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// readerConns is how many read-only connections run queries at the same time.
const readerConns = 4

// Store is the persistence layer. It is safe for concurrent use.
type Store struct {
	w *sql.DB
	r *sql.DB
	// now is the clock used where the original implementation called Date.now() inside the store.
	now func() time.Time
}

// querier is what both *sql.DB and *sql.Tx offer, so helpers run inside or outside a
// transaction.
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// DSN builds the modernc.org/sqlite data source name with the pragmas every connection
// needs. The "file:" prefix is left out on purpose so paths with spaces work unescaped.
func DSN(path string, extra ...string) string {
	dsn := path + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	for _, e := range extra {
		dsn += "&" + e
	}
	return dsn
}

// Open opens (and creates, if needed) the database at path. Call Migrate before use.
func Open(path string) (*Store, error) {
	// secure_delete zeroes what a delete frees, so a deleted message is gone from the file too.
	w, err := sql.Open("sqlite", DSN(path, "_txlock=immediate", "_pragma=secure_delete(1)"))
	if err != nil {
		return nil, fmt.Errorf("open writer: %w", err)
	}
	w.SetMaxOpenConns(1)
	w.SetMaxIdleConns(1)
	w.SetConnMaxLifetime(0)
	w.SetConnMaxIdleTime(0)
	if err := w.Ping(); err != nil {
		_ = w.Close()
		return nil, fmt.Errorf("open writer: %w", err)
	}

	readDSN := path + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=query_only(1)"
	r, err := sql.Open("sqlite", readDSN)
	if err != nil {
		_ = w.Close()
		return nil, fmt.Errorf("open reader: %w", err)
	}
	r.SetMaxOpenConns(readerConns)
	r.SetMaxIdleConns(readerConns)
	if err := r.Ping(); err != nil {
		_ = w.Close()
		_ = r.Close()
		return nil, fmt.Errorf("open reader: %w", err)
	}
	return &Store{w: w, r: r, now: time.Now}, nil
}

// Close closes both pools. No method works afterwards.
func (s *Store) Close() error {
	return errors.Join(s.r.Close(), s.w.Close())
}

// tx runs fn inside a write transaction (BEGIN IMMEDIATE), committing on success.
func (s *Store) tx(fn func(tx *sql.Tx) error) error {
	tx, err := s.w.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// nowMs is the store clock in epoch milliseconds.
func (s *Store) nowMs() int64 { return s.now().UnixMilli() }

// b2i converts a boolean to the 0/1 the schema stores.
func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// changes returns how many rows an Exec touched.
func changes(res sql.Result) (int, error) {
	n, err := res.RowsAffected()
	return int(n), err
}

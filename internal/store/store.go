// Package store keeps issues, reports, builds and keys in one SQLite file, and symbol files beside it.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // The driver.
)

const (
	ownerOnly     = 0o700
	ownerOnlyFile = 0o600
	secretBytes   = 32
	fileName      = "kaput.sqlite"
	symbolsPath   = "symbols"
	sessionLife   = 30 * 24 * time.Hour
)

//go:embed schema.sql
var schema string

// ErrNotFound means there is no such row, or it has expired.
var ErrNotFound = errors.New("not found")

// Store is the database and the symbol files.
type Store struct {
	db *sql.DB
	// reader cannot write: it runs the SQL a person asks.
	reader    *sql.DB
	directory string
	now       func() time.Time
}

// Open opens the data in a directory, creating it when absent.
func Open(ctx context.Context, directory string) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(directory, symbolsPath), ownerOnly); err != nil {
		return nil, fmt.Errorf("make data directory %q: %w", directory, err)
	}
	pragmas := url.Values{"_pragma": {
		"busy_timeout(5000)", "journal_mode(WAL)", "synchronous(NORMAL)", "foreign_keys(ON)",
	}, "_txlock": {"immediate"}}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(directory, fileName)+"?"+pragmas.Encode())
	if err != nil {
		return nil, fmt.Errorf("open database in %q: %w", directory, err)
	}
	//nolint:gocritic // Embedded compile-time schema.sql.
	if _, err := db.ExecContext(ctx, schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("create schema: %w", err)
	}
	if err := migrate(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate schema: %w", err)
	}
	readOnly := url.Values{"_pragma": {"busy_timeout(5000)", "query_only(ON)"}, "mode": {"ro"}}
	reader, err := sql.Open("sqlite", "file:"+filepath.Join(directory, fileName)+"?"+readOnly.Encode())
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open database in %q to read: %w", directory, err)
	}
	return &Store{db: db, reader: reader, directory: directory, now: time.Now}, nil
}

func hasColumn(ctx context.Context, db *sql.DB, table, column string) (bool, error) {
	var exists bool
	err := db.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM pragma_table_info(?) WHERE name IS ?)", table, column).
		Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("check %s.%s: %w", table, column, err)
	}
	return exists, nil
}

func migrate(ctx context.Context, db *sql.DB) error {
	hasSource, err := hasColumn(ctx, db, "builds", "source")
	if err != nil {
		return err
	}
	if !hasSource {
		if _, err := db.ExecContext(ctx,
			"ALTER TABLE builds ADD COLUMN source TEXT NOT NULL DEFAULT 'app'"); err != nil {
			return fmt.Errorf("add builds.source: %w", err)
		}
	}
	hasContext, err := hasColumn(ctx, db, "reports", "context")
	if err != nil {
		return err
	}
	if !hasContext {
		if _, err := db.ExecContext(ctx,
			"ALTER TABLE reports ADD COLUMN context TEXT NOT NULL DEFAULT ''"); err != nil {
			return fmt.Errorf("add reports.context: %w", err)
		}
	}
	return nil
}

// Close closes the database.
func (s *Store) Close() error { return errors.Join(s.reader.Close(), s.db.Close()) }

const (
	queryTimeout = 10 * time.Second
	maxRows      = 2000
)

// Table is what a query answered.
type Table struct {
	Columns []string `json:"columns"`
	Rows    [][]any  `json:"rows"`
	// Cut says there were more rows than are here.
	Cut bool `json:"cut"`
}

// Query runs a person's SQL on a connection that cannot write, for a few seconds at most.
func (s *Store) Query(ctx context.Context, query string) (*Table, error) {
	ctx, cancel := context.WithTimeout(ctx, queryTimeout)
	defer cancel()
	//nolint:gocritic // Runs user read-only SQL on mode=ro with query_only(ON).
	rows, err := s.reader.QueryContext(ctx, query)
	if err != nil {
		return nil, &QueryError{err}
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, &QueryError{err}
	}
	table := &Table{Columns: columns, Rows: [][]any{}}
	for rows.Next() {
		if len(table.Rows) == maxRows {
			table.Cut = true
			break
		}
		values, into := make([]any, len(columns)), make([]any, len(columns))
		for i := range values {
			into[i] = &values[i]
		}
		if err := rows.Scan(into...); err != nil {
			return nil, &QueryError{err}
		}
		for i, value := range values {
			if raw, ok := value.([]byte); ok {
				values[i] = string(raw)
			}
		}
		table.Rows = append(table.Rows, values)
	}
	if err := rows.Err(); err != nil {
		return nil, &QueryError{err}
	}
	return table, nil
}

// QueryError is what SQLite said of a person's SQL.
type QueryError struct{ cause error }

func (e *QueryError) Error() string { return e.cause.Error() }

func (e *QueryError) Unwrap() error { return e.cause }

// Backup writes a copy of the database, replacing the last one.
func (s *Store) Backup(ctx context.Context) (string, error) {
	path := filepath.Join(s.directory, "kaput.backup.sqlite")
	building := path + ".building"
	if err := os.RemoveAll(building); err != nil {
		return "", fmt.Errorf("remove unfinished backup %q: %w", building, err)
	}
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", building); err != nil {
		return "", fmt.Errorf("copy database: %w", err)
	}
	if err := os.Rename(building, path); err != nil {
		return "", fmt.Errorf("name backup %q: %w", path, err)
	}
	return path, nil
}

func (s *Store) transact(ctx context.Context, change func(tx *sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	if err := change(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func missing(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func newSecret(prefix string) string {
	raw := make([]byte, secretBytes)
	// The system's random source does not fail.
	_, _ = rand.Read(raw)
	return prefix + base64.RawURLEncoding.EncodeToString(raw)
}

func digest(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// NewSession signs a browser in.
func (s *Store) NewSession(ctx context.Context) (string, time.Time, error) {
	token, expires := newSecret("kaput_session_"), s.now().Add(sessionLife)
	if _, err := s.db.ExecContext(ctx, "INSERT INTO sessions VALUES (?, ?)", digest(token), expires.Unix()); err != nil {
		return "", time.Time{}, fmt.Errorf("save session: %w", err)
	}
	return token, expires, nil
}

// IsSession says whether a browser is signed in.
func (s *Store) IsSession(ctx context.Context, token string) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM sessions WHERE token IS ? AND expires > ?)",
		digest(token), s.now().Unix()).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("look for session: %w", err)
	}
	return found, nil
}

// EndSession signs a browser out.
func (s *Store) EndSession(ctx context.Context, token string) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token IS ?", digest(token)); err != nil {
		return fmt.Errorf("end session: %w", err)
	}
	return nil
}

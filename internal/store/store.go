// Package store is imc's database layer: SQLite for a single node,
// Postgres for several pods sharing one database. Times are unix
// milliseconds (BIGINT) so both dialects compare them the same way.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "github.com/lib/pq"
	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a row doesn't exist (or isn't the caller's).
var ErrNotFound = errors.New("not found")

// Store wraps the database handle.
type Store struct {
	db      *sql.DB
	dialect string // "sqlite" | "postgres"
}

// Open connects and migrates. dsn: a postgres:// URL, or a SQLite path /
// "file:" DSN.
func Open(ctx context.Context, dsn string) (*Store, error) {
	dialect, driver := "sqlite", "sqlite"
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		dialect, driver = "postgres", "postgres"
	} else {
		if !strings.HasPrefix(dsn, "file:") {
			dsn = "file:" + dsn
		}
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		dsn += sep + "_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"
	}
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, err
	}
	if dialect == "sqlite" {
		// One writer at a time; avoids SQLITE_BUSY between goroutines.
		db.SetMaxOpenConns(1)
	}
	s := &Store{db: db, dialect: dialect}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Dialect returns "sqlite" or "postgres".
func (s *Store) Dialect() string { return s.dialect }

// q rewrites "?" placeholders to "$n" for Postgres.
func (s *Store) q(query string) string {
	if s.dialect != "postgres" {
		return query
	}
	var b strings.Builder
	n := 0
	for _, r := range query {
		if r == '?' {
			n++
			fmt.Fprintf(&b, "$%d", n)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (s *Store) exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return s.db.ExecContext(ctx, s.q(query), args...)
}

func (s *Store) query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return s.db.QueryContext(ctx, s.q(query), args...)
}

func (s *Store) queryRow(ctx context.Context, query string, args ...any) *sql.Row {
	return s.db.QueryRowContext(ctx, s.q(query), args...)
}

func scanErr(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// Now is the clock in unix ms (a var so tests can move it).
var Now = func() int64 { return time.Now().UnixMilli() }

func (s *Store) migrate(ctx context.Context) error {
	blob, serial := "BLOB", "INTEGER PRIMARY KEY AUTOINCREMENT"
	if s.dialect == "postgres" {
		blob, serial = "BYTEA", "BIGSERIAL PRIMARY KEY"
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS users (
			id TEXT PRIMARY KEY,
			email TEXT NOT NULL UNIQUE,
			password_hash TEXT NOT NULL,
			role TEXT NOT NULL DEFAULT 'member',
			created_at BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS sessions (
			token_hash TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			created_at BIGINT NOT NULL,
			expires_at BIGINT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_user ON sessions (user_id)`,
		`CREATE TABLE IF NOT EXISTS login_limits (
			bucket TEXT PRIMARY KEY,
			window_start BIGINT NOT NULL,
			count INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS settings (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS audit (
			seq ` + serial + `,
			user_id TEXT NOT NULL DEFAULT '',
			actor_email TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL,
			target TEXT NOT NULL DEFAULT '',
			created_at BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS apps (
			id TEXT PRIMARY KEY,
			owner_id TEXT NOT NULL DEFAULT '',
			name TEXT NOT NULL,
			webhook_url TEXT NOT NULL DEFAULT '',
			webhook_secret TEXT NOT NULL DEFAULT '',
			disabled INTEGER NOT NULL DEFAULT 0,
			created_at BIGINT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_apps_owner ON apps (owner_id)`,
		`CREATE TABLE IF NOT EXISTS api_keys (
			id TEXT PRIMARY KEY,
			app_id TEXT NOT NULL,
			name TEXT NOT NULL DEFAULT '',
			key_hash TEXT NOT NULL UNIQUE,
			key_prefix TEXT NOT NULL,
			created_at BIGINT NOT NULL,
			last_used_at BIGINT NOT NULL DEFAULT 0,
			revoked_at BIGINT NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS idx_api_keys_app ON api_keys (app_id)`,
		`CREATE TABLE IF NOT EXISTS accounts (
			id TEXT PRIMARY KEY,
			app_id TEXT NOT NULL,
			owner TEXT NOT NULL DEFAULT '',
			channel TEXT NOT NULL,
			external_id TEXT NOT NULL,
			credentials TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'active',
			sync_cursor TEXT NOT NULL DEFAULT '',
			last_message_at BIGINT NOT NULL DEFAULT 0,
			created_at BIGINT NOT NULL,
			updated_at BIGINT NOT NULL,
			UNIQUE (channel, external_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_accounts_app_owner ON accounts (app_id, owner)`,
		`CREATE INDEX IF NOT EXISTS idx_accounts_status ON accounts (status)`,
		`CREATE TABLE IF NOT EXISTS leases (
			account_id TEXT PRIMARY KEY,
			holder TEXT NOT NULL,
			expires_at BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS pods (
			id TEXT PRIMARY KEY,
			heartbeat_at BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS chats (
			account_id TEXT NOT NULL,
			chat_id TEXT NOT NULL,
			context_token TEXT NOT NULL DEFAULT '',
			updated_at BIGINT NOT NULL,
			PRIMARY KEY (account_id, chat_id)
		)`,
		`CREATE TABLE IF NOT EXISTS events (
			seq ` + serial + `,
			id TEXT NOT NULL UNIQUE,
			app_id TEXT NOT NULL,
			type TEXT NOT NULL,
			seq_key TEXT NOT NULL,
			dedupe_key TEXT UNIQUE,
			payload TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'pending',
			attempts INTEGER NOT NULL DEFAULT 0,
			next_attempt_at BIGINT NOT NULL,
			claimed_by TEXT NOT NULL DEFAULT '',
			claimed_until BIGINT NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			created_at BIGINT NOT NULL,
			delivered_at BIGINT NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS idx_events_pending ON events (status, next_attempt_at)`,
		`CREATE INDEX IF NOT EXISTS idx_events_seq_key ON events (seq_key, status, seq)`,
		`CREATE TABLE IF NOT EXISTS media (
			id TEXT PRIMARY KEY,
			app_id TEXT NOT NULL,
			account_id TEXT NOT NULL DEFAULT '',
			content_type TEXT NOT NULL DEFAULT '',
			filename TEXT NOT NULL DEFAULT '',
			size BIGINT NOT NULL,
			data ` + blob + ` NOT NULL,
			created_at BIGINT NOT NULL,
			expires_at BIGINT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_media_expires ON media (expires_at)`,
		`CREATE TABLE IF NOT EXISTS login_sessions (
			id TEXT PRIMARY KEY,
			app_id TEXT NOT NULL,
			owner TEXT NOT NULL DEFAULT '',
			channel TEXT NOT NULL,
			qrcode TEXT NOT NULL,
			qrcode_img TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'wait',
			account_id TEXT NOT NULL DEFAULT '',
			created_at BIGINT NOT NULL,
			expires_at BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS links (
			token TEXT PRIMARY KEY,
			app_id TEXT NOT NULL,
			account_id TEXT NOT NULL,
			data TEXT NOT NULL DEFAULT '',
			chat_id TEXT NOT NULL DEFAULT '',
			used_at BIGINT NOT NULL DEFAULT 0,
			created_at BIGINT NOT NULL,
			expires_at BIGINT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_links_expires ON links (expires_at)`,
	}
	for _, st := range stmts {
		if _, err := s.db.ExecContext(ctx, st); err != nil {
			return fmt.Errorf("%w\n%s", err, st)
		}
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

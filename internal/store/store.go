// Package store holds everything Shyup keeps in Postgres. All input validation lives here,
// so REST, MCP, the CLI and the web board follow the same rules.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// InputError is bad input from a caller. Shown to them as-is (HTTP 400, MCP tool error, CLI message).
type InputError struct{ msg string }

func (e *InputError) Error() string { return e.msg }

// NotFoundError is a task that doesn't exist (HTTP 404).
type NotFoundError struct{ msg string }

func (e *NotFoundError) Error() string { return e.msg }

func inputErrorf(format string, args ...any) error { return &InputError{fmt.Sprintf(format, args...)} }

// IsCallerError reports whether err's message is meant for the caller, not the server log.
func IsCallerError(err error) bool {
	var input *InputError
	var missing *NotFoundError
	return errors.As(err, &input) || errors.As(err, &missing)
}

type Store struct{ pool *pgxpool.Pool }

// Open connects to Postgres and applies pending migrations.
func Open(ctx context.Context, url string) (*Store, error) {
	if url == "" {
		return nil, inputErrorf("Set DATABASE_URL first, e.g. postgres://user:password@localhost:5432/shyup")
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		// pgx's own error can quote the connection string.
		return nil, inputErrorf("DATABASE_URL isn't a valid Postgres connection string")
	}
	// Works behind transaction poolers such as PgBouncer, which break named prepared statements.
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeCacheDescribe
	cfg.AfterConnect = func(_ context.Context, conn *pgx.Conn) error {
		conn.TypeMap().RegisterType(&pgtype.Type{
			Name: "timestamptz", OID: pgtype.TimestamptzOID, Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC},
		})
		return nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	s := &Store{pool}
	if err := s.migrate(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("open database: %w", err)
	}
	return s, nil
}

func (s *Store) Close() { s.pool.Close() }

func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Files are applied once each, in name order. Append new ones; never edit old ones.
//
//go:embed migrations/*.sql
var migrations embed.FS

const migrationLock = 7_490_001 // any constant; keeps two processes from migrating at once

func (s *Store) migrate(ctx context.Context) error {
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", migrationLock); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
			name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
			return err
		}
		for _, file := range files {
			name := strings.TrimPrefix(file, "migrations/")
			var done bool
			err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE name = $1)", name).Scan(&done)
			if err != nil {
				return err
			}
			if done {
				continue
			}
			sql, err := migrations.ReadFile(file)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return fmt.Errorf("migration %s: %w", name, err)
			}
			if _, err := tx.Exec(ctx, "INSERT INTO schema_migrations (name) VALUES ($1)", name); err != nil {
				return err
			}
		}
		return nil
	})
}

func isDuplicate(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func newSecret() string {
	raw := make([]byte, 24)
	rand.Read(raw) // never fails
	return base64.RawURLEncoding.EncodeToString(raw)
}

// Tokens, sign-in links and sessions are stored only as hashes. They're long and random,
// so a plain SHA-256 is enough.
func hash(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

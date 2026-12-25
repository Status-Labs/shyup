package store

import (
	"context"
	"errors"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
)

// A name is who a token or user acts as, e.g. "ben" or "claude@wemail". It's recorded on everything they do.
var namePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9@._-]{0,63}$`)

type Token struct {
	Name       string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
}

// CreateToken returns the new token. Only its hash is stored, so it can't be shown again.
func (s *Store) CreateToken(ctx context.Context, name string) (string, error) {
	if !namePattern.MatchString(name) {
		return "", inputErrorf("Token name must be 1-64 characters: letters, digits, @ . _ -")
	}
	token := "sy_" + newSecret()
	_, err := s.pool.Exec(ctx, "INSERT INTO tokens (name, hash) VALUES ($1, $2)", name, hash(token))
	if isDuplicate(err) {
		return "", inputErrorf("A token named %q already exists", name)
	}
	return token, err
}

// Authenticate returns the name the token acts as, or "" if it's unknown or revoked.
func (s *Store) Authenticate(ctx context.Context, token string) (string, error) {
	var name string
	err := s.pool.QueryRow(ctx, "UPDATE tokens SET last_used_at = now() WHERE hash = $1 AND revoked_at IS NULL RETURNING name",
		hash(token)).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return name, err
}

func (s *Store) ListTokens(ctx context.Context) ([]Token, error) {
	rows, _ := s.pool.Query(ctx, "SELECT name, created_at, last_used_at, revoked_at FROM tokens ORDER BY name, id")
	return collect(rows, pgx.RowToStructByPos[Token])
}

func (s *Store) RevokeToken(ctx context.Context, name string) error {
	tag, err := s.pool.Exec(ctx, "UPDATE tokens SET revoked_at = now() WHERE name = $1 AND revoked_at IS NULL", name)
	if err == nil && tag.RowsAffected() == 0 {
		return inputErrorf("No active token named %q", name)
	}
	return err
}

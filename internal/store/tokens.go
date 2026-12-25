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
func (w *Workspace) CreateToken(ctx context.Context, name string) (string, error) {
	if !namePattern.MatchString(name) {
		return "", inputErrorf("Token name must be 1-64 characters: letters, digits, @ . _ -")
	}
	token := "sy_" + newSecret()
	_, err := w.pool.Exec(ctx, "INSERT INTO tokens (workspace_id, name, hash) VALUES ($1, $2, $3)", w.id, name, hash(token))
	if isDuplicate(err) {
		return "", inputErrorf("A token named %q already exists", name)
	}
	return token, err
}

// Authenticate returns the token's workspace and the name it acts as, or nil if it's unknown or revoked.
func (s *Store) Authenticate(ctx context.Context, token string) (*Workspace, string, error) {
	w := &Workspace{pool: s.pool}
	var name string
	err := s.pool.QueryRow(ctx, `UPDATE tokens t SET last_used_at = now() FROM workspaces w
		WHERE t.hash = $1 AND t.revoked_at IS NULL AND w.id = t.workspace_id RETURNING w.id, w.slug, w.name, t.name`,
		hash(token)).Scan(&w.id, &w.Slug, &w.Name, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	return w, name, nil
}

func (w *Workspace) ListTokens(ctx context.Context) ([]Token, error) {
	rows, _ := w.pool.Query(ctx, "SELECT name, created_at, last_used_at, revoked_at FROM tokens WHERE workspace_id = $1 ORDER BY name, id", w.id)
	return collect(rows, pgx.RowToStructByPos[Token])
}

func (w *Workspace) RevokeToken(ctx context.Context, name string) error {
	tag, err := w.pool.Exec(ctx, "UPDATE tokens SET revoked_at = now() WHERE workspace_id = $1 AND name = $2 AND revoked_at IS NULL", w.id, name)
	if err == nil && tag.RowsAffected() == 0 {
		return inputErrorf("No active token named %q", name)
	}
	return err
}

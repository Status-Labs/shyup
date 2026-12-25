package store

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Workspace is one team's projects, tasks, tokens and members. Everything in it is reached
// through this type, so a query can't forget which workspace it's for. Get one from
// Authenticate, Session or FindWorkspace.
type Workspace struct {
	id   int64
	Slug string
	Name string
	pool *pgxpool.Pool
}

var slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,38}$`)

func (s *Store) CreateWorkspace(ctx context.Context, slug, name string) (*Workspace, error) {
	if !slugPattern.MatchString(slug) {
		return nil, inputErrorf("Workspace slug must be 2-39 characters: lowercase letters, digits and -, like \"acme\"")
	}
	name, err := requiredText(Input{"name": name}, "name", 80)
	if err != nil {
		return nil, err
	}
	w := &Workspace{Slug: slug, Name: name, pool: s.pool}
	err = s.pool.QueryRow(ctx, "INSERT INTO workspaces (slug, name) VALUES ($1, $2) RETURNING id", slug, name).Scan(&w.id)
	if isDuplicate(err) {
		return nil, inputErrorf("A workspace %q already exists", slug)
	}
	return w, err
}

func (s *Store) ListWorkspaces(ctx context.Context) ([]*Workspace, error) {
	rows, _ := s.pool.Query(ctx, "SELECT id, slug, name FROM workspaces ORDER BY slug")
	return collect(rows, s.scanWorkspace)
}

func (s *Store) scanWorkspace(row pgx.CollectableRow) (*Workspace, error) {
	w := &Workspace{pool: s.pool}
	return w, row.Scan(&w.id, &w.Slug, &w.Name)
}

// FindWorkspace returns the workspace with this slug. An empty slug means the only one there is.
func (s *Store) FindWorkspace(ctx context.Context, slug string) (*Workspace, error) {
	all, err := s.ListWorkspaces(ctx)
	if err != nil {
		return nil, err
	}
	if slug == "" && len(all) == 1 {
		return all[0], nil
	}
	slugs := make([]string, len(all))
	for i, w := range all {
		if w.Slug == slug {
			return w, nil
		}
		slugs[i] = w.Slug
	}
	if slug == "" {
		return nil, inputErrorf("Say which workspace with --workspace: %s", strings.Join(slugs, ", "))
	}
	return nil, inputErrorf("No workspace %q. Workspaces: %s", slug, strings.Join(slugs, ", "))
}

// Session is a signed-in person looking at one workspace.
type Session struct {
	Workspace *Workspace
	Name      string       // who they are in it
	Others    []*Workspace // the other workspaces they can switch to
}

// Session returns nil if the secret is unknown or has expired.
func (s *Store) Session(ctx context.Context, secret string) (*Session, error) {
	rows, _ := s.pool.Query(ctx, `SELECT w.id, w.slug, w.name, m.name, m.workspace_id = s.workspace_id
		FROM sessions s JOIN members m ON m.user_id = s.user_id JOIN workspaces w ON w.id = m.workspace_id
		WHERE s.hash = $1 AND s.expires_at > now() ORDER BY w.name, w.id`, hash(secret))
	session := &Session{}
	_, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) {
		w := &Workspace{pool: s.pool}
		var name string
		var current bool
		err := row.Scan(&w.id, &w.Slug, &w.Name, &name, &current)
		if current {
			session.Workspace, session.Name = w, name
		} else {
			session.Others = append(session.Others, w)
		}
		return struct{}{}, err
	})
	if err != nil || session.Workspace == nil {
		return nil, err
	}
	return session, nil
}

// SwitchWorkspace moves a session to another workspace its user is in.
func (s *Store) SwitchWorkspace(ctx context.Context, secret, slug string) error {
	var moved int64
	err := s.pool.QueryRow(ctx, `UPDATE sessions s SET workspace_id = m.workspace_id
		FROM members m JOIN workspaces w ON w.id = m.workspace_id
		WHERE s.hash = $1 AND s.expires_at > now() AND m.user_id = s.user_id AND w.slug = $2 RETURNING w.id`,
		hash(secret), strings.ToValidUTF8(strings.ReplaceAll(slug, "\x00", ""), "")).Scan(&moved)
	if errors.Is(err, pgx.ErrNoRows) {
		return inputErrorf("You're not in that workspace")
	}
	return err
}

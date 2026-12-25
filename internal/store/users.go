package store

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// People sign in to the web board with an emailed link. Agents use tokens instead (tokens.go).

const (
	loginLinkFor = 15 * time.Minute
	resendAfter  = time.Minute
	SessionFor   = 30 * 24 * time.Hour
)

type User struct {
	Name      string
	Email     string
	CreatedAt time.Time
}

var emailPattern = regexp.MustCompile(`^[^\s@<>]+@[^\s@<>]+\.[^\s@<>]+$`)

func normalizeEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

// AddUser lets someone sign in to this workspace. The same email can be in several.
func (w *Workspace) AddUser(ctx context.Context, name, email string) (User, error) {
	user := User{Name: name, Email: normalizeEmail(email)}
	if !namePattern.MatchString(name) {
		return user, inputErrorf("Name must be 1-64 characters: letters, digits, @ . _ -")
	}
	if !storable(user.Email) || !emailPattern.MatchString(user.Email) {
		return user, inputErrorf("%q isn't an email address", email)
	}
	err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		var id int64
		err := tx.QueryRow(ctx, `INSERT INTO users (email) VALUES ($1)
			ON CONFLICT (email) DO UPDATE SET email = excluded.email RETURNING id`, user.Email).Scan(&id)
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx, "INSERT INTO members (workspace_id, user_id, name) VALUES ($1, $2, $3) RETURNING created_at",
			w.id, id, name).Scan(&user.CreatedAt)
	})
	if isDuplicate(err) {
		return user, inputErrorf("A user named %s or with email %s already exists", name, user.Email)
	}
	return user, err
}

func (w *Workspace) ListUsers(ctx context.Context) ([]User, error) {
	rows, _ := w.pool.Query(ctx, `SELECT m.name, u.email, m.created_at FROM members m JOIN users u ON u.id = m.user_id
		WHERE m.workspace_id = $1 ORDER BY m.name`, w.id)
	return collect(rows, pgx.RowToStructByPos[User])
}

// RemoveUser also signs them out of this workspace. Their name stays on past tasks and comments.
func (w *Workspace) RemoveUser(ctx context.Context, name string) error {
	return pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		var id int64
		err := tx.QueryRow(ctx, "DELETE FROM members WHERE workspace_id = $1 AND name = $2 RETURNING user_id", w.id, name).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return inputErrorf("No user named %s", name)
		}
		if err != nil {
			return err
		}
		// Forget the email address once they're in no workspace at all.
		_, err = tx.Exec(ctx, "DELETE FROM users WHERE id = $1 AND NOT EXISTS (SELECT 1 FROM members WHERE user_id = $1)", id)
		return err
	})
}

// CreateLoginLink makes a one-time sign-in secret for the user with this email. It returns ""
// for unknown emails, or if a link was made in the last minute, so callers can answer the same
// way every time and not reveal who has an account.
func (s *Store) CreateLoginLink(ctx context.Context, email string) (secret, address string, err error) {
	address = normalizeEmail(email)
	if !storable(address) {
		return "", "", nil
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var userID int64
		// The lock makes simultaneous requests for one user take turns, so only the first makes a link.
		err := tx.QueryRow(ctx, "SELECT id FROM users WHERE email = $1 FOR UPDATE", address).Scan(&userID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		candidate := newSecret()
		tag, err := tx.Exec(ctx, `INSERT INTO login_links (hash, user_id, created_at, expires_at)
			SELECT $1, $2, clock_timestamp(), clock_timestamp() + $3::interval
			WHERE NOT EXISTS (SELECT 1 FROM login_links WHERE user_id = $2 AND created_at > clock_timestamp() - $4::interval)`,
			hash(candidate), userID, loginLinkFor, resendAfter)
		if err == nil && tag.RowsAffected() == 1 {
			secret = candidate
		}
		return err
	})
	return secret, address, err
}

// RedeemLoginLink uses up a link and starts a session. It returns the session secret, or "" if
// the link is wrong, expired or already used.
func (s *Store) RedeemLoginLink(ctx context.Context, secret string) (string, error) {
	session := newSecret()
	// Starts in the first workspace they joined.
	tag, err := s.pool.Exec(ctx, `WITH link AS (
			UPDATE login_links SET used_at = now() WHERE hash = $1 AND used_at IS NULL AND expires_at > now() RETURNING user_id
		) INSERT INTO sessions (hash, user_id, workspace_id, expires_at)
		SELECT $2, m.user_id, m.workspace_id, now() + $3::interval FROM link JOIN members m USING (user_id)
		ORDER BY m.created_at, m.workspace_id LIMIT 1`,
		hash(secret), hash(session), SessionFor)
	if err != nil || tag.RowsAffected() == 0 {
		return "", err
	}
	return session, nil
}

func (s *Store) EndSession(ctx context.Context, session string) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM sessions WHERE hash = $1", hash(session))
	return err
}

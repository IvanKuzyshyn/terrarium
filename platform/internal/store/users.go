package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ErrExists is returned when a row to create is already there.
var ErrExists = errors.New("already exists")

type User struct {
	Name         string
	PasswordHash *string // nil: cannot log in with a password
	Admin        bool
	Disabled     bool
	// SessionEpoch is the generation of web sessions that is valid now.
	SessionEpoch int
	CreatedAt    time.Time
}

const userColumns = `u.name, u.password_hash, u.is_admin, u.disabled_at IS NOT NULL, u.session_epoch, u.created_at`

func scanUser(row pgx.CollectableRow) (User, error) {
	var u User
	err := row.Scan(&u.Name, &u.PasswordHash, &u.Admin, &u.Disabled, &u.SessionEpoch, &u.CreatedAt)
	return u, err
}

func (s *Store) oneUser(ctx context.Context, sql string, args ...any) (User, error) {
	rows, _ := s.pool.Query(ctx, sql, args...)
	u, err := pgx.CollectExactlyOneRow(rows, scanUser)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

// User returns a user, disabled or not.
func (s *Store) User(ctx context.Context, name string) (User, error) {
	return s.oneUser(ctx, `SELECT `+userColumns+` FROM users u WHERE u.name = $1`, name)
}

func (s *Store) Users(ctx context.Context) ([]User, error) {
	rows, _ := s.pool.Query(ctx, `SELECT `+userColumns+` FROM users u ORDER BY u.name`)
	return pgx.CollectRows(rows, scanUser)
}

// AddUser creates a user with a password. A user from before there were passwords gets this one and
// keeps their runs; any other existing user is ErrExists.
func (s *Store) AddUser(ctx context.Context, name, passwordHash string, admin bool) error {
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO users AS u (name, password_hash, is_admin) VALUES ($1, $2, $3)
		ON CONFLICT (name) DO UPDATE SET password_hash = EXCLUDED.password_hash, is_admin = EXCLUDED.is_admin
		WHERE u.password_hash IS NULL AND u.disabled_at IS NULL`, name, passwordHash, admin)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrExists
	}
	return err
}

// SetPassword replaces the password and ends the user's web sessions.
func (s *Store) SetPassword(ctx context.Context, name, passwordHash string) error {
	return s.execOne(ctx, `UPDATE users SET password_hash = $2, session_epoch = session_epoch + 1 WHERE name = $1`, name, passwordHash)
}

// DisableUser also ends the user's web sessions and deletes their API tokens, so that nothing works
// again when the user is enabled.
func (s *Store) DisableUser(ctx context.Context, name string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE users SET disabled_at = coalesce(disabled_at, now()), session_epoch = session_epoch + 1 WHERE name = $1`, name)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		_, err = tx.Exec(ctx, `DELETE FROM api_tokens WHERE user_name = $1`, name)
		return err
	})
}

func (s *Store) EnableUser(ctx context.Context, name string) error {
	return s.execOne(ctx, `UPDATE users SET disabled_at = NULL WHERE name = $1`, name)
}

func (s *Store) execOne(ctx context.Context, sql string, args ...any) error {
	tag, err := s.pool.Exec(ctx, sql, args...)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// knownBrowser is how long a session's row is kept to recognise the browser that had it.
const knownBrowser = "90 days"

// CreateSession starts a web session for a user as read before their credentials were checked: if
// their sessions were ended meanwhile, this one is invalid from the start.
func (s *Store) CreateSession(ctx context.Context, u User, tokenHash []byte, lifetime time.Duration) (expiresAt time.Time, err error) {
	if _, err := s.pool.Exec(ctx, `DELETE FROM web_sessions WHERE created_at < now() - $1::interval`, knownBrowser); err != nil {
		return time.Time{}, err
	}
	err = s.pool.QueryRow(ctx, `
		INSERT INTO web_sessions (token_hash, user_name, epoch, expires_at) VALUES ($1, $2, $3, now() + $4)
		RETURNING expires_at`, tokenHash, u.Name, u.SessionEpoch, lifetime).Scan(&expiresAt)
	return expiresAt, err
}

func (s *Store) UserBySession(ctx context.Context, tokenHash []byte) (User, error) {
	return s.oneUser(ctx, `
		SELECT `+userColumns+` FROM web_sessions w JOIN users u ON u.name = w.user_name
		WHERE w.token_hash = $1 AND w.expires_at > now() AND w.epoch = u.session_epoch AND u.disabled_at IS NULL`, tokenHash)
}

func (s *Store) EndSession(ctx context.Context, tokenHash []byte) error {
	_, err := s.pool.Exec(ctx, `UPDATE web_sessions SET expires_at = now() WHERE token_hash = $1 AND expires_at > now()`, tokenHash)
	return err
}

// HadSession tells whether the token was once a session of this user, ended or not.
func (s *Store) HadSession(ctx context.Context, name string, tokenHash []byte) (bool, error) {
	var had bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM web_sessions WHERE token_hash = $1 AND user_name = $2)`, tokenHash, name).Scan(&had)
	return had, err
}

// APIToken is a token without its secret, which is not stored.
type APIToken struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
}

const tokenColumns = `id, name, created_at, last_used_at, expires_at`

// CreateAPIToken creates a token that never expires if lifetime is nil. ErrNotFound: the user has been
// disabled.
func (s *Store) CreateAPIToken(ctx context.Context, user, name string, tokenHash []byte, lifetime *time.Duration) (APIToken, error) {
	if _, err := s.pool.Exec(ctx, `DELETE FROM api_tokens WHERE expires_at <= now()`); err != nil {
		return APIToken{}, err
	}
	// The lock makes this wait for a DisableUser in progress, whose delete would miss the new row.
	rows, _ := s.pool.Query(ctx, `
		INSERT INTO api_tokens (user_name, name, token_hash, expires_at)
		SELECT name, $2, $3, now() + $4::interval FROM users WHERE name = $1 AND disabled_at IS NULL FOR SHARE
		RETURNING `+tokenColumns, user, name, tokenHash, lifetime)
	t, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[APIToken])
	if errors.Is(err, pgx.ErrNoRows) {
		return APIToken{}, ErrNotFound
	}
	return t, err
}

// APITokens returns the user's working tokens, newest first.
func (s *Store) APITokens(ctx context.Context, user string) ([]APIToken, error) {
	rows, _ := s.pool.Query(ctx, `
		SELECT `+tokenColumns+` FROM api_tokens
		WHERE user_name = $1 AND (expires_at IS NULL OR expires_at > now()) ORDER BY created_at DESC, id`, user)
	return pgx.CollectRows(rows, pgx.RowToStructByPos[APIToken])
}

func (s *Store) DeleteAPIToken(ctx context.Context, user string, id uuid.UUID) error {
	return s.execOne(ctx, `DELETE FROM api_tokens WHERE user_name = $1 AND id = $2`, user, id)
}

// UserByAPIToken also records the use, at most once a minute because clients poll.
func (s *Store) UserByAPIToken(ctx context.Context, tokenHash []byte) (User, error) {
	u, err := s.oneUser(ctx, `
		SELECT `+userColumns+` FROM api_tokens t JOIN users u ON u.name = t.user_name
		WHERE t.token_hash = $1 AND (t.expires_at IS NULL OR t.expires_at > now()) AND u.disabled_at IS NULL`, tokenHash)
	if err != nil {
		return User{}, err
	}
	_, err = s.pool.Exec(ctx, `
		UPDATE api_tokens SET last_used_at = now()
		WHERE token_hash = $1 AND (last_used_at IS NULL OR last_used_at < now() - interval '1 minute')`, tokenHash)
	return u, err
}

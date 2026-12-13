// Package auth holds sessions, the authentication middleware and the login
// and logout handlers.
package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"github.com/Whide1/stremio-ncore-addon/src/server-go/internal/user"
)

const (
	// CookieName is the name of the session cookie.
	CookieName = "session"
	// SessionDuration is the lifetime of a new or refreshed session.
	SessionDuration = 20 * 24 * time.Hour
	// RefreshThreshold is the remaining lifetime under which a session is extended.
	RefreshThreshold = 10 * 24 * time.Hour
)

// Session is a row of the sessions table.
type Session struct {
	ID        string
	UserID    int64
	ExpiresAt time.Time
}

// Sessions stores sessions. Now nil means time.Now.
type Sessions struct {
	DB  *sql.DB
	Now func() time.Time
}

func (s *Sessions) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// SessionID returns the session row id for a token: lowercase hex SHA-256.
func SessionID(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Create stores a new session for the token. expires_at is unix milliseconds.
func (s *Sessions) Create(ctx context.Context, token string, userID int64) (Session, error) {
	sess := Session{
		ID:        SessionID(token),
		UserID:    userID,
		ExpiresAt: s.now().Add(SessionDuration).Truncate(time.Millisecond),
	}
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO sessions (id, user_id, expires_at) VALUES (?, ?, ?)`,
		sess.ID, sess.UserID, sess.ExpiresAt.UnixMilli())
	if err != nil {
		return Session{}, err
	}
	return sess, nil
}

// Validate returns the session and its user, or nil, nil, nil when the
// session is missing or expired (expired rows are deleted). A valid session
// with less than RefreshThreshold left is extended to now + SessionDuration.
func (s *Sessions) Validate(ctx context.Context, token string) (*Session, *user.User, error) {
	id := SessionID(token)
	var sess Session
	var expMS int64
	err := s.DB.QueryRowContext(ctx,
		`SELECT id, user_id, expires_at FROM sessions WHERE id = ?`, id).
		Scan(&sess.ID, &sess.UserID, &expMS)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	sess.ExpiresAt = time.UnixMilli(expMS)
	now := s.now()
	if !now.Before(sess.ExpiresAt) {
		if err := s.Invalidate(ctx, id); err != nil {
			return nil, nil, err
		}
		return nil, nil, nil
	}
	if !now.Before(sess.ExpiresAt.Add(-RefreshThreshold)) {
		sess.ExpiresAt = now.Add(SessionDuration).Truncate(time.Millisecond)
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE sessions SET expires_at = ? WHERE id = ?`, sess.ExpiresAt.UnixMilli(), id); err != nil {
			return nil, nil, err
		}
	}
	u, err := user.Store{DB: s.DB}.ByID(ctx, sess.UserID)
	if err != nil {
		return nil, nil, err
	}
	if u == nil {
		return nil, nil, nil
	}
	return &sess, u, nil
}

// Invalidate deletes the session row with the given id.
func (s *Sessions) Invalidate(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)
	return err
}

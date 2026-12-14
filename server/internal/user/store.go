package user

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Querier is satisfied by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type Store struct{ DB *sql.DB }

const selectUser = `SELECT id, username, role, preferred_language, preferred_resolutions, token FROM users`

type scanner interface{ Scan(dest ...any) error }

func scanUser(s scanner) (*User, error) {
	var u User
	var res string
	if err := s.Scan(&u.ID, &u.Username, &u.Role, &u.PreferredLanguage, &res, &u.Token); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(res), &u.PreferredResolutions); err != nil {
		return nil, err
	}
	return &u, nil
}

func one(q Querier, ctx context.Context, where string, arg any) (*User, error) {
	u, err := scanUser(q.QueryRowContext(ctx, selectUser+" WHERE "+where+" = ?", arg))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return u, err
}

func (s Store) ByID(ctx context.Context, id int64) (*User, error) {
	return one(s.DB, ctx, "id", id)
}

func (s Store) ByUsername(ctx context.Context, name string) (*User, error) {
	return one(s.DB, ctx, "username", name)
}

func (s Store) ByToken(ctx context.Context, token string) (*User, error) {
	return one(s.DB, ctx, "token", token)
}

func (s Store) List(ctx context.Context) ([]User, error) {
	rows, err := s.DB.QueryContext(ctx, selectUser+" ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	users := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, *u)
	}
	return users, rows.Err()
}

// Authenticate returns nil, nil on unknown user or wrong password.
func (s Store) Authenticate(ctx context.Context, username, password string) (*User, error) {
	var hash string
	err := s.DB.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE username = ?`, username).Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !CheckPassword(hash, password) {
		return nil, nil
	}
	return s.ByUsername(ctx, username)
}

func encodeResolutions(r []Resolution) (string, error) {
	if r == nil {
		r = []Resolution{}
	}
	b, err := json.Marshal(r)
	return string(b), err
}

func (s Store) Create(ctx context.Context, q Querier, u NewUser, role Role) (*User, error) {
	hash, err := HashPassword(u.Password)
	if err != nil {
		return nil, err
	}
	res, err := encodeResolutions(u.PreferredResolutions)
	if err != nil {
		return nil, err
	}
	token := NewToken()
	r, err := q.ExecContext(ctx,
		`INSERT INTO users (username, password_hash, role, preferred_resolutions, preferred_language, token, token_rotated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		u.Username, hash, string(role), res, string(u.PreferredLanguage), token, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	id, err := r.LastInsertId()
	if err != nil {
		return nil, err
	}
	return one(q, ctx, "id", id)
}

// UpdateProfile returns nil, nil when the user does not exist.
func (s Store) UpdateProfile(ctx context.Context, id int64, p Profile) (*User, error) {
	res, err := encodeResolutions(p.PreferredResolutions)
	if err != nil {
		return nil, err
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE users SET username = ?, preferred_language = ?, preferred_resolutions = ?, token_rotated_at = ? WHERE id = ?`,
		p.Username, string(p.PreferredLanguage), res, time.Now().Unix(), id); err != nil {
		return nil, err
	}
	return s.ByID(ctx, id)
}

func (s Store) UpdatePassword(ctx context.Context, id int64, password string) error {
	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	_, err = s.DB.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, hash, id)
	return err
}

func (s Store) RotateToken(ctx context.Context, id int64) (string, error) {
	token := NewToken()
	_, err := s.DB.ExecContext(ctx, `UPDATE users SET token = ?, token_rotated_at = ? WHERE id = ?`,
		token, time.Now().Unix(), id)
	return token, err
}

func (s Store) Delete(ctx context.Context, id int64) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, id)
	return err
}

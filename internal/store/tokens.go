package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"
)

// Token is an API credential. Hash is the hex SHA-256 of the token value;
// the value itself is never stored.
type Token struct {
	ID         string
	Hash       string
	Name       string
	Kind       string
	Role       string
	Scopes     []string
	Selector   string
	ExpiresAt  time.Time
	RevokedAt  time.Time
	LastUsedAt time.Time
}

// InsertToken stores t with a new ID and returns it.
func (s *Store) InsertToken(ctx context.Context, t Token) (Token, error) {
	id := uuid.NewV4()
	t.ID = id.String()
	if t.Selector == "" {
		t.Selector = "*"
	}
	_, err := s.w.ExecContext(ctx, `INSERT INTO tokens
		(id, hash, name, kind, role, scopes, selector, expires_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.Hash, t.Name, t.Kind, t.Role, strings.Join(t.Scopes, " "), t.Selector, nullMS(t.ExpiresAt), ms(s.now()))
	if err != nil {
		return Token{}, fmt.Errorf("insert token: %w", err)
	}
	return t, nil
}

// TokenByHash returns the token with hash, or ErrNotFound.
func (s *Store) TokenByHash(ctx context.Context, hash string) (Token, error) {
	var t Token
	var scopes string
	var exp, rev, used sql.NullInt64
	err := s.r.QueryRowContext(ctx, `SELECT id, hash, name, kind, role, scopes, selector,
		expires_at, revoked_at, last_used_at FROM tokens WHERE hash = ?`, hash).
		Scan(&t.ID, &t.Hash, &t.Name, &t.Kind, &t.Role, &scopes, &t.Selector, &exp, &rev, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, ErrNotFound
	}
	if err != nil {
		return Token{}, fmt.Errorf("read token: %w", err)
	}
	t.Scopes = strings.Fields(scopes)
	t.ExpiresAt, t.RevokedAt, t.LastUsedAt = fromMS(exp), fromMS(rev), fromMS(used)
	return t, nil
}

// TouchToken records a use of the token.
func (s *Store) TouchToken(ctx context.Context, id string, at time.Time) error {
	if _, err := s.w.ExecContext(ctx, `UPDATE tokens SET last_used_at = ? WHERE id = ?`, ms(at), id); err != nil {
		return fmt.Errorf("touch token: %w", err)
	}
	return nil
}

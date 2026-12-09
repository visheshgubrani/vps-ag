package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"uuid"
)

// Server is the single server row.
type Server struct {
	ID          string
	Name        string
	PublicIP    string
	NetworkPool string
	APIPort     int
}

// EnsureServer returns the server row, creating it with name if missing.
func (s *Store) EnsureServer(ctx context.Context, name string) (Server, error) {
	srv, err := s.Server(ctx)
	if !errors.Is(err, ErrNotFound) {
		return srv, err
	}
	id := uuid.NewV4()
	if _, err := s.w.ExecContext(ctx,
		`INSERT INTO server (id, name, created_at) VALUES (?, ?, ?)`, id.String(), name, ms(s.now())); err != nil {
		return Server{}, fmt.Errorf("insert server: %w", err)
	}
	return s.Server(ctx)
}

// Server returns the server row, or ErrNotFound before install.
func (s *Store) Server(ctx context.Context) (Server, error) {
	var srv Server
	var ip sql.NullString
	err := s.r.QueryRowContext(ctx,
		`SELECT id, name, public_ip, network_pool, api_port FROM server LIMIT 1`).
		Scan(&srv.ID, &srv.Name, &ip, &srv.NetworkPool, &srv.APIPort)
	if errors.Is(err, sql.ErrNoRows) {
		return Server{}, ErrNotFound
	}
	if err != nil {
		return Server{}, fmt.Errorf("read server: %w", err)
	}
	srv.PublicIP = ip.String
	return srv, nil
}

// SetAPIPort stores the port the daemon listens on.
func (s *Store) SetAPIPort(ctx context.Context, port int) error {
	if _, err := s.w.ExecContext(ctx, `UPDATE server SET api_port = ?`, port); err != nil {
		return fmt.Errorf("set api port: %w", err)
	}
	return nil
}

// ReadAPIPort reads the stored API port without migrating or writing, so
// preflight can run against an installed server and change nothing.
// ErrNotFound means no port is stored.
func ReadAPIPort(ctx context.Context, path string) (int, error) {
	q := url.Values{}
	q.Set("mode", "ro")
	q.Add("_pragma", "busy_timeout(5000)")
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return 0, fmt.Errorf("open state db: %w", err)
	}
	defer func() { _ = db.Close() }()
	// A DB without the server table was never set up: it stores no port.
	var tables int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'server'`).Scan(&tables); err != nil {
		return 0, fmt.Errorf("read api port: %w", err)
	}
	if tables == 0 {
		return 0, ErrNotFound
	}
	var port int
	if err := db.QueryRowContext(ctx, `SELECT api_port FROM server LIMIT 1`).Scan(&port); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrNotFound
		}
		return 0, fmt.Errorf("read api port: %w", err)
	}
	return port, nil
}

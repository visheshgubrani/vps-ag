package store

import (
	"context"
	"database/sql"
	"fmt"
)

// ServingRoute is a route whose environment has a runtime generation.
type ServingRoute struct {
	Host       string
	Service    string
	Port       int
	ActiveOpID string
}

// ServingRoutes returns every route Caddy should serve, sorted by host: each
// one belongs to an environment with containers running (active_op_id set).
func (s *Store) ServingRoutes(ctx context.Context) ([]ServingRoute, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT r.host, r.service, r.port, e.active_op_id
		FROM routes r JOIN environments e ON e.id = r.env_id
		WHERE e.active_op_id IS NOT NULL AND r.port IS NOT NULL ORDER BY r.host`)
	if err != nil {
		return nil, fmt.Errorf("read routes: %w", err)
	}
	defer rows.Close()
	var out []ServingRoute
	for rows.Next() {
		var r ServingRoute
		if err := rows.Scan(&r.Host, &r.Service, &r.Port, &r.ActiveOpID); err != nil {
			return nil, fmt.Errorf("read routes: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Environments returns every environment, sorted by app and name.
func (s *Store) Environments(ctx context.Context) ([]Environment, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT e.id, a.name, e.name, e.subnet, e.current_release_id, e.active_op_id
		FROM environments e JOIN apps a ON a.id = e.app_id ORDER BY a.name, e.name`)
	if err != nil {
		return nil, fmt.Errorf("read environments: %w", err)
	}
	defer rows.Close()
	var out []Environment
	for rows.Next() {
		var e Environment
		var rel, op sql.NullString
		if err := rows.Scan(&e.ID, &e.App, &e.Name, &e.Subnet, &rel, &op); err != nil {
			return nil, fmt.Errorf("read environments: %w", err)
		}
		e.CurrentReleaseID, e.ActiveOpID = rel.String, op.String
		out = append(out, e)
	}
	return out, rows.Err()
}

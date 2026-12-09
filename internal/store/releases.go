package store

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"

	"github.com/visheshgubrani/kajo/internal/api"
)

// NewRelease is a release to record once its images exist (D025).
type NewRelease struct {
	EnvID        string
	OpID         string
	Images       map[string]string // service → image ID
	Config       string            // resolved manifest, JSON
	ConfigSchema int
	GitSHA       string
	Source       string
	Actor        api.Actor
}

// Release is a recorded release.
type Release struct {
	ID           string
	EnvID        string
	Seq          int
	State        api.ReleaseState
	Images       map[string]string
	Config       string
	ConfigSchema int
	GitSHA       string
	OpID         string
	CreatedAt    time.Time
}

// InsertRelease records a pending release with the environment's next
// sequence number and links it to the operation that built it.
func (s *Store) InsertRelease(ctx context.Context, n NewRelease) (Release, error) {
	images, err := json.Marshal(n.Images, json.Deterministic(true))
	if err != nil {
		return Release{}, fmt.Errorf("encode images: %w", err)
	}
	id := uuid.NewV7()
	now := s.now()
	r := Release{
		ID: id.String(), EnvID: n.EnvID, State: api.ReleasePending, Images: n.Images, Config: n.Config,
		ConfigSchema: n.ConfigSchema, GitSHA: n.GitSHA, OpID: n.OpID, CreatedAt: now.UTC().Truncate(time.Millisecond),
	}
	err = s.Tx(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(seq), 0) + 1 FROM releases WHERE env_id = ?`,
			n.EnvID).Scan(&r.Seq); err != nil {
			return fmt.Errorf("next release number: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO releases (id, env_id, seq, state, images, config, config_schema,
			git_sha, source, actor_token_id, actor_name, actor_kind, op_id, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.ID, r.EnvID, r.Seq, r.State, string(images), r.Config, r.ConfigSchema, nullStr(n.GitSHA), n.Source,
			nullStr(n.Actor.TokenID), nullStr(n.Actor.Name), nullStr(n.Actor.Kind), r.OpID, ms(now)); err != nil {
			return fmt.Errorf("insert release: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE operations SET release_id = ? WHERE id = ?`, r.ID, r.OpID); err != nil {
			return fmt.Errorf("link release to operation: %w", err)
		}
		return nil
	})
	if err != nil {
		return Release{}, err
	}
	return r, nil
}

// Release returns the release with id, or ErrNotFound.
func (s *Store) Release(ctx context.Context, id string) (Release, error) {
	var r Release
	var images string
	var sha sql.NullString
	var created int64
	err := s.r.QueryRowContext(ctx, `SELECT id, env_id, seq, state, images, config, config_schema, git_sha, op_id, created_at
		FROM releases WHERE id = ?`, id).
		Scan(&r.ID, &r.EnvID, &r.Seq, &r.State, &images, &r.Config, &r.ConfigSchema, &sha, &r.OpID, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Release{}, ErrNotFound
	}
	if err != nil {
		return Release{}, fmt.Errorf("read release: %w", err)
	}
	if err := json.Unmarshal([]byte(images), &r.Images); err != nil {
		return Release{}, fmt.Errorf("decode images of release %s: %w", id, err)
	}
	r.GitSHA, r.CreatedAt = sha.String, time.UnixMilli(created).UTC()
	return r, nil
}

// FailRelease marks a pending release failed.
func (s *Store) FailRelease(ctx context.Context, id string) error {
	if _, err := s.w.ExecContext(ctx, `UPDATE releases SET state = ? WHERE id = ? AND state = ?`,
		api.ReleaseFailed, id, api.ReleasePending); err != nil {
		return fmt.Errorf("fail release: %w", err)
	}
	return nil
}

// Route is one host an environment serves.
type Route struct {
	Host    string
	Service string
	Kind    api.RouteKind
	Port    int
}

// HostOwner is the environment holding a host.
type HostOwner struct {
	Host string
	App  string
	Env  string
}

// DomainTakenError says another environment already holds a host.
type DomainTakenError struct {
	HostOwner
}

func (e *DomainTakenError) Error() string {
	return fmt.Sprintf("%s is routed to %s/%s", e.Host, e.App, e.Env)
}

// HostTaken returns the first of hosts that an environment other than
// app/env holds, or ErrNotFound if none is.
func (s *Store) HostTaken(ctx context.Context, app, env string, hosts []string) (HostOwner, error) {
	return hostTaken(ctx, s.r, app, env, hosts)
}

type rowsQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func hostTaken(ctx context.Context, q rowsQuerier, app, env string, hosts []string) (HostOwner, error) {
	if len(hosts) == 0 {
		return HostOwner{}, ErrNotFound
	}
	args := []any{app, env}
	for _, h := range hosts {
		args = append(args, h)
	}
	rows, err := q.QueryContext(ctx, `SELECT r.host, a.name, e.name FROM routes r
		JOIN environments e ON e.id = r.env_id JOIN apps a ON a.id = e.app_id
		WHERE NOT (a.name = ? AND e.name = ?) AND r.host IN (?`+strings.Repeat(", ?", len(hosts)-1)+`)
		ORDER BY r.host LIMIT 1`, args...)
	if err != nil {
		return HostOwner{}, fmt.Errorf("read route owners: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return HostOwner{}, fmt.Errorf("read route owners: %w", err)
		}
		return HostOwner{}, ErrNotFound
	}
	var o HostOwner
	if err := rows.Scan(&o.Host, &o.App, &o.Env); err != nil {
		return HostOwner{}, fmt.Errorf("read route owners: %w", err)
	}
	return o, nil
}

// SwitchRelease makes a release current in one transaction (D025): the
// release becomes healthy, the operation becomes the runtime generation,
// and the environment's routes are replaced. A host another environment
// holds returns *DomainTakenError and changes nothing.
func (s *Store) SwitchRelease(ctx context.Context, envID, releaseID, opID string, routes []Route) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		var app, env string
		if err := tx.QueryRowContext(ctx, `SELECT a.name, e.name FROM environments e JOIN apps a ON a.id = e.app_id
			WHERE e.id = ?`, envID).Scan(&app, &env); err != nil {
			return fmt.Errorf("read environment: %w", err)
		}
		hosts := make([]string, 0, len(routes))
		for _, r := range routes {
			hosts = append(hosts, r.Host)
		}
		owner, err := hostTaken(ctx, tx, app, env, hosts)
		if err == nil {
			return &DomainTakenError{owner}
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM routes WHERE env_id = ?`, envID); err != nil {
			return fmt.Errorf("replace routes: %w", err)
		}
		for _, r := range routes {
			if _, err := tx.ExecContext(ctx, `INSERT INTO routes (host, env_id, service, kind, port) VALUES (?, ?, ?, ?, ?)`,
				r.Host, envID, r.Service, r.Kind, r.Port); err != nil {
				return fmt.Errorf("insert route %s: %w", r.Host, err)
			}
		}
		res, err := tx.ExecContext(ctx, `UPDATE releases SET state = ? WHERE id = ? AND env_id = ? AND state = ?`,
			api.ReleaseHealthy, releaseID, envID, api.ReleasePending)
		if err != nil {
			return fmt.Errorf("mark release healthy: %w", err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return fmt.Errorf("release %s is not pending in environment %s", releaseID, envID)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE environments SET current_release_id = ?, active_op_id = ? WHERE id = ?`,
			releaseID, opID, envID); err != nil {
			return fmt.Errorf("switch environment: %w", err)
		}
		return nil
	})
}

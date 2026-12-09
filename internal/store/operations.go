package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/netip"
	"time"
	"uuid"

	"github.com/visheshgubrani/kajo/internal/api"
)

// Operation is one recorded unit of change.
type Operation struct {
	ID           string
	Kind         api.OpKind
	EnvID        string
	App          string
	Env          string
	LockKey      string
	State        api.OpState
	Steps        []api.Step
	ErrorCode    api.Code
	ErrorMessage string
	Actor        api.Actor
	ReleaseID    string
	Result       string // JSON, or empty
	StartedAt    time.Time
	FinishedAt   time.Time
}

// LockedError is returned when another running operation holds the lock.
type LockedError struct {
	Holder Operation
}

func (e *LockedError) Error() string { return "locked by operation " + e.Holder.ID }

// NewOp describes an operation to start.
type NewOp struct {
	Kind  api.OpKind
	App   string
	Env   string
	Actor api.Actor
	// CreateEnv creates the app and environment, with a subnet from the
	// server's pool, when they don't exist yet.
	CreateEnv bool
}

// envLockKey is the lock key for operations that change an environment.
func envLockKey(envID string) string { return "env:" + envID }

// StartOp inserts a running operation holding its environment's lock. A first
// deploy creates the app, environment and subnet in the same transaction, so
// of two racing first deploys one gets *LockedError.
func (s *Store) StartOp(ctx context.Context, n NewOp) (Operation, error) {
	id := uuid.NewV7()
	now := s.now()
	op := Operation{
		ID: id.String(), Kind: n.Kind, App: n.App, Env: n.Env,
		State: api.OpRunning, Steps: []api.Step{}, Actor: n.Actor, StartedAt: now.UTC().Truncate(time.Millisecond),
	}
	err := s.Tx(ctx, func(tx *sql.Tx) error {
		envID, err := envID(ctx, tx, n.App, n.Env)
		if errors.Is(err, ErrNotFound) && n.CreateEnv {
			envID, err = createEnv(ctx, tx, n.App, n.Env, now)
		}
		if err != nil {
			return err
		}
		op.EnvID, op.LockKey = envID, envLockKey(envID)
		// Writes are serialized, so this check and the insert below can't
		// interleave with another writer; the partial unique index backs it up.
		holder, err := runningOpByLock(ctx, tx, op.LockKey)
		if err == nil {
			return &LockedError{Holder: holder}
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO operations
			(id, kind, env_id, lock_key, state, actor_token_id, actor_name, actor_kind, started_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			op.ID, op.Kind, op.EnvID, op.LockKey, op.State, op.Actor.TokenID, op.Actor.Name, op.Actor.Kind, ms(now))
		if err != nil {
			return fmt.Errorf("insert operation: %w", err)
		}
		return nil
	})
	if err != nil {
		return Operation{}, err
	}
	return op, nil
}

func envID(ctx context.Context, q querier, app, env string) (string, error) {
	var id string
	err := q.QueryRowContext(ctx, `SELECT e.id FROM environments e JOIN apps a ON a.id = e.app_id
		WHERE a.name = ? AND e.name = ?`, app, env).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("read environment: %w", err)
	}
	return id, nil
}

func createEnv(ctx context.Context, tx *sql.Tx, app, env string, now time.Time) (string, error) {
	var appID string
	err := tx.QueryRowContext(ctx, `SELECT id FROM apps WHERE name = ?`, app).Scan(&appID)
	if errors.Is(err, sql.ErrNoRows) {
		u := uuid.NewV4()
		appID = u.String()
		if _, err := tx.ExecContext(ctx, `INSERT INTO apps (id, name, created_at) VALUES (?, ?, ?)`,
			appID, app, ms(now)); err != nil {
			return "", fmt.Errorf("insert app: %w", err)
		}
	} else if err != nil {
		return "", fmt.Errorf("read app: %w", err)
	}
	subnet, err := allocateSubnet(ctx, tx)
	if err != nil {
		return "", err
	}
	u := uuid.NewV4()
	if _, err := tx.ExecContext(ctx, `INSERT INTO environments (id, app_id, name, subnet, created_at)
		VALUES (?, ?, ?, ?, ?)`, u.String(), appID, env, subnet, ms(now)); err != nil {
		return "", fmt.Errorf("insert environment: %w", err)
	}
	return u.String(), nil
}

// allocateSubnet picks the lowest free /24 in the server's network pool.
func allocateSubnet(ctx context.Context, tx *sql.Tx) (string, error) {
	var poolStr string
	if err := tx.QueryRowContext(ctx, `SELECT network_pool FROM server LIMIT 1`).Scan(&poolStr); err != nil {
		return "", fmt.Errorf("read network pool: %w", err)
	}
	pool, err := netip.ParsePrefix(poolStr)
	if err != nil || !pool.Addr().Is4() || pool.Bits() > 24 {
		return "", fmt.Errorf("network pool %q must be an IPv4 prefix of /24 or larger", poolStr)
	}
	rows, err := tx.QueryContext(ctx, `SELECT subnet FROM environments`)
	if err != nil {
		return "", fmt.Errorf("read subnets: %w", err)
	}
	defer rows.Close()
	used := map[string]bool{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return "", fmt.Errorf("read subnets: %w", err)
		}
		used[s] = true
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("read subnets: %w", err)
	}
	if sub, ok := freeSubnet(pool, used); ok {
		return sub, nil
	}
	return "", fmt.Errorf("network pool %s has no free /24 left", pool)
}

// freeSubnet returns the lowest /24 inside pool that is not in used.
func freeSubnet(pool netip.Prefix, used map[string]bool) (string, bool) {
	b := pool.Masked().Addr().As4()
	base := binary.BigEndian.Uint32(b[:])
	n := uint32(1) << (24 - pool.Bits())
	for i := range n {
		var a [4]byte
		binary.BigEndian.PutUint32(a[:], base+i<<8)
		p := netip.PrefixFrom(netip.AddrFrom4(a), 24).String()
		if !used[p] {
			return p, true
		}
	}
	return "", false
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

const opColumns = `o.id, o.kind, coalesce(o.env_id, ''), coalesce(a.name, ''), coalesce(e.name, ''),
	coalesce(o.lock_key, ''), o.state, o.steps, coalesce(o.error_code, ''), coalesce(o.error_message, ''),
	coalesce(o.actor_token_id, ''), coalesce(o.actor_name, ''), coalesce(o.actor_kind, ''),
	coalesce(o.release_id, ''), coalesce(o.result, ''), o.started_at, o.finished_at
	FROM operations o LEFT JOIN environments e ON e.id = o.env_id LEFT JOIN apps a ON a.id = e.app_id`

func scanOp(row interface{ Scan(...any) error }) (Operation, error) {
	var op Operation
	var steps string
	var started int64
	var finished sql.NullInt64
	err := row.Scan(&op.ID, &op.Kind, &op.EnvID, &op.App, &op.Env, &op.LockKey, &op.State, &steps,
		&op.ErrorCode, &op.ErrorMessage, &op.Actor.TokenID, &op.Actor.Name, &op.Actor.Kind,
		&op.ReleaseID, &op.Result, &started, &finished)
	if err != nil {
		return Operation{}, err
	}
	if err := json.Unmarshal([]byte(steps), &op.Steps); err != nil {
		return Operation{}, fmt.Errorf("decode steps of %s: %w", op.ID, err)
	}
	op.StartedAt = time.UnixMilli(started).UTC()
	op.FinishedAt = fromMS(finished)
	return op, nil
}

func runningOpByLock(ctx context.Context, q querier, key string) (Operation, error) {
	op, err := scanOp(q.QueryRowContext(ctx, `SELECT `+opColumns+` WHERE o.lock_key = ? AND o.state = 'running'`, key))
	if errors.Is(err, sql.ErrNoRows) {
		return Operation{}, ErrNotFound
	}
	if err != nil {
		return Operation{}, fmt.Errorf("read lock holder: %w", err)
	}
	return op, nil
}

// Op returns the operation with id, or ErrNotFound.
func (s *Store) Op(ctx context.Context, id string) (Operation, error) {
	op, err := scanOp(s.r.QueryRowContext(ctx, `SELECT `+opColumns+` WHERE o.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Operation{}, ErrNotFound
	}
	if err != nil {
		return Operation{}, fmt.Errorf("read operation: %w", err)
	}
	return op, nil
}

// SetOpSteps replaces the operation's steps.
func (s *Store) SetOpSteps(ctx context.Context, id string, steps []api.Step) error {
	b, err := json.Marshal(steps)
	if err != nil {
		return fmt.Errorf("encode steps: %w", err)
	}
	if _, err := s.w.ExecContext(ctx, `UPDATE operations SET steps = ? WHERE id = ?`, string(b), id); err != nil {
		return fmt.Errorf("update steps: %w", err)
	}
	return nil
}

// SetOpResult records the operation's result, as JSON.
func (s *Store) SetOpResult(ctx context.Context, id, result string) error {
	if _, err := s.w.ExecContext(ctx, `UPDATE operations SET result = ? WHERE id = ?`, result, id); err != nil {
		return fmt.Errorf("update operation result: %w", err)
	}
	return nil
}

// FinishOp records the final state of a running operation, which frees its lock.
func (s *Store) FinishOp(ctx context.Context, id string, state api.OpState, code api.Code, msg string) error {
	if _, err := s.w.ExecContext(ctx, `UPDATE operations
		SET state = ?, error_code = ?, error_message = ?, finished_at = ? WHERE id = ? AND state = 'running'`,
		state, nullStr(string(code)), nullStr(msg), ms(s.now()), id); err != nil {
		return fmt.Errorf("finish operation: %w", err)
	}
	return nil
}

// FailRunningOps marks every running operation failed and returns their IDs.
// It runs at boot, when no operation can still be running.
func (s *Store) FailRunningOps(ctx context.Context, msg string) ([]string, error) {
	var ids []string
	err := s.Tx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM operations WHERE state = 'running'`)
		if err != nil {
			return fmt.Errorf("read running operations: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return fmt.Errorf("read running operations: %w", err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read running operations: %w", err)
		}
		_, err = tx.ExecContext(ctx, `UPDATE operations SET state = 'failed', error_code = ?, error_message = ?,
			finished_at = ? WHERE state = 'running'`, api.CodeInternal, msg, ms(s.now()))
		if err != nil {
			return fmt.Errorf("fail running operations: %w", err)
		}
		return nil
	})
	return ids, err
}

// LiveOpIDs returns the operations whose containers must be kept: every
// environment's runtime generation and every running operation.
func (s *Store) LiveOpIDs(ctx context.Context) (map[string]bool, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT active_op_id FROM environments WHERE active_op_id IS NOT NULL
		UNION SELECT id FROM operations WHERE state = 'running'`)
	if err != nil {
		return nil, fmt.Errorf("read live operations: %w", err)
	}
	defer rows.Close()
	live := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("read live operations: %w", err)
		}
		live[id] = true
	}
	return live, rows.Err()
}

// Environment is one (app, environment) pair.
type Environment struct {
	ID               string
	App              string
	Name             string
	Subnet           string
	CurrentReleaseID string
	ActiveOpID       string
}

// Env returns the named environment, or ErrNotFound.
func (s *Store) Env(ctx context.Context, app, env string) (Environment, error) {
	e := Environment{App: app, Name: env}
	var rel, op sql.NullString
	err := s.r.QueryRowContext(ctx, `SELECT e.id, e.subnet, e.current_release_id, e.active_op_id
		FROM environments e JOIN apps a ON a.id = e.app_id WHERE a.name = ? AND e.name = ?`, app, env).
		Scan(&e.ID, &e.Subnet, &rel, &op)
	if errors.Is(err, sql.ErrNoRows) {
		return Environment{}, ErrNotFound
	}
	if err != nil {
		return Environment{}, fmt.Errorf("read environment: %w", err)
	}
	e.CurrentReleaseID, e.ActiveOpID = rel.String, op.String
	return e, nil
}

// LastOp returns the environment's most recent operation of kind, or ErrNotFound.
func (s *Store) LastOp(ctx context.Context, envID string, kind api.OpKind) (Operation, error) {
	op, err := scanOp(s.r.QueryRowContext(ctx, `SELECT `+opColumns+`
		WHERE o.env_id = ? AND o.kind = ? ORDER BY o.started_at DESC, o.id DESC LIMIT 1`, envID, kind))
	if errors.Is(err, sql.ErrNoRows) {
		return Operation{}, ErrNotFound
	}
	if err != nil {
		return Operation{}, fmt.Errorf("read last operation: %w", err)
	}
	return op, nil
}

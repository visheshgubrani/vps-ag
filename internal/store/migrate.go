package store

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

//go:embed migrations/*.sql
var embeddedFS embed.FS

func mustSub(f fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(f, dir)
	if err != nil {
		panic(err) // the embed pattern guarantees the directory
	}
	return sub
}

const keepSnapshots = 3

type migration struct {
	version int
	sql     string
}

// loadMigrations reads NNNN_name.sql files from fsys, sorted by version.
func loadMigrations(fsys fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("read migrations: %w", err)
	}
	var out []migration
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || path.Ext(name) != ".sql" {
			continue
		}
		num, _, _ := strings.Cut(name, "_")
		v, err := strconv.Atoi(num)
		if err != nil {
			return nil, fmt.Errorf("migration %s: name must start with a number", name)
		}
		b, err := fs.ReadFile(fsys, name)
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", name, err)
		}
		out = append(out, migration{version: v, sql: string(b)})
	}
	slices.SortFunc(out, func(a, b migration) int { return a.version - b.version })
	return out, nil
}

func (s *Store) appliedVersions(ctx context.Context) (map[int]bool, error) {
	var n int
	err := s.w.QueryRowContext(ctx,
		`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'`).Scan(&n)
	if err != nil {
		return nil, fmt.Errorf("read schema version: %w", err)
	}
	applied := map[int]bool{}
	if n == 0 {
		return applied, nil
	}
	rows, err := s.w.QueryContext(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("read schema version: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			return nil, fmt.Errorf("read schema version: %w", err)
		}
		applied[v] = true
	}
	return applied, rows.Err()
}

// migrate applies pending migrations in one transaction, after snapshotting
// the database. Applied versions this binary doesn't know are skipped, so an
// older daemon keeps running on a newer schema.
func (s *Store) migrate(ctx context.Context, fsys fs.FS, snapshotDir string) error {
	all, err := loadMigrations(fsys)
	if err != nil {
		return err
	}
	applied, err := s.appliedVersions(ctx)
	if err != nil {
		return err
	}
	var pending []migration
	for _, m := range all {
		if !applied[m.version] {
			pending = append(pending, m)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	// A database with nothing applied yet is empty; a copy of it saves nothing.
	if snapshotDir != "" && len(applied) > 0 {
		if err := s.snapshot(ctx, snapshotDir); err != nil {
			return err
		}
	}
	return s.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL)`); err != nil {
			return fmt.Errorf("create schema_migrations: %w", err)
		}
		for _, m := range pending {
			if _, err := tx.ExecContext(ctx, m.sql); err != nil {
				return fmt.Errorf("apply migration %04d: %w", m.version, err)
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
				m.version, ms(s.now())); err != nil {
				return fmt.Errorf("record migration %04d: %w", m.version, err)
			}
		}
		return nil
	})
}

// snapshot writes a VACUUM INTO copy of the database to dir and keeps the
// newest keepSnapshots copies.
func (s *Store) snapshot(ctx context.Context, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create snapshot dir: %w", err)
	}
	name := filepath.Join(dir, "state-"+s.now().UTC().Format("20060102T150405.000000000Z")+".db")
	// VACUUM INTO accepts an existing empty file, which lets the copy start
	// out with 0600 instead of the umask's mode.
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // G304: path comes from daemon config
	if err != nil {
		return fmt.Errorf("create snapshot: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("create snapshot: %w", err)
	}
	if _, err := s.w.ExecContext(ctx, `VACUUM INTO ?`, name); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("snapshot state db: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("prune snapshots: %w", err)
	}
	var snaps []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "state-") && strings.HasSuffix(e.Name(), ".db") {
			snaps = append(snaps, e.Name())
		}
	}
	slices.Sort(snaps)
	for len(snaps) > keepSnapshots {
		if err := os.Remove(filepath.Join(dir, snaps[0])); err != nil {
			return fmt.Errorf("prune snapshots: %w", err)
		}
		snaps = snaps[1:]
	}
	return nil
}

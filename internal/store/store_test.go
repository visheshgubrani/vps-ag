package store_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	_ "modernc.org/sqlite"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/store"
)

func open(t *testing.T, dir string, migrations fstest.MapFS) (*store.Store, error) {
	t.Helper()
	opts := store.Options{Path: filepath.Join(dir, "state.db"), SnapshotDir: filepath.Join(dir, "snapshots")}
	if migrations != nil {
		opts.Migrations = migrations
	}
	return store.Open(t.Context(), opts)
}

func newStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := open(t, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.EnsureServer(t.Context(), "test"); err != nil {
		t.Fatal(err)
	}
	return s
}

func snapshots(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dir, "snapshots"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("snapshot %s mode %v, want 0600", e.Name(), info.Mode().Perm())
		}
		names = append(names, e.Name())
	}
	return names
}

func tables(t *testing.T, dir string) map[string]bool {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(t.Context(), `SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out[n] = true
	}
	return out
}

func TestMigrationsSnapshotOnlyWhenPending(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	one := fstest.MapFS{"0001_a.sql": {Data: []byte("CREATE TABLE a (x INTEGER);")}}
	two := fstest.MapFS{"0001_a.sql": one["0001_a.sql"], "0002_b.sql": {Data: []byte("CREATE TABLE b (x INTEGER);")}}
	for i, m := range []fstest.MapFS{one, one, two} {
		s, err := open(t, dir, m)
		if err != nil {
			t.Fatal(err)
		}
		_ = s.Close()
		want := 0 // an empty database and a run with nothing pending get no snapshot
		if i == 2 {
			want = 1
		}
		if n := len(snapshots(t, dir)); n != want {
			t.Errorf("open %d: snapshots = %d, want %d", i, n, want)
		}
	}
}

func TestMigrationsKeepLastThreeSnapshots(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	m := fstest.MapFS{}
	for i, name := range []string{"0001_a.sql", "0002_b.sql", "0003_c.sql", "0004_d.sql", "0005_e.sql"} {
		m[name] = &fstest.MapFile{Data: []byte("CREATE TABLE t" + string(rune('a'+i)) + " (x INTEGER);")}
		s, err := open(t, dir, m)
		if err != nil {
			t.Fatal(err)
		}
		_ = s.Close()
	}
	if n := len(snapshots(t, dir)); n != 3 {
		t.Errorf("snapshots = %d, want 3", n)
	}
}

func TestFailedMigrationLeavesDBUnchanged(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	good := fstest.MapFS{"0001_a.sql": {Data: []byte("CREATE TABLE a (x INTEGER);")}}
	s, err := open(t, dir, good)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	before := tables(t, dir)

	bad := fstest.MapFS{
		"0001_a.sql": good["0001_a.sql"],
		"0002_b.sql": {Data: []byte("CREATE TABLE b (x INTEGER);")},
		"0003_c.sql": {Data: []byte("CREATE TABLE c (x INTEGER); THIS IS NOT SQL;")},
	}
	if _, err := open(t, dir, bad); err == nil {
		t.Fatal("open with a broken migration succeeded")
	}
	after := tables(t, dir)
	if len(after) != len(before) || after["b"] || after["c"] {
		t.Errorf("tables changed: before %v, after %v", before, after)
	}
}

func TestUnknownNewerMigrationStarts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	newer := fstest.MapFS{
		"0001_a.sql": {Data: []byte("CREATE TABLE a (x INTEGER);")},
		"0002_b.sql": {Data: []byte("ALTER TABLE a ADD COLUMN y INTEGER;")},
	}
	s, err := open(t, dir, newer)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	older := fstest.MapFS{"0001_a.sql": newer["0001_a.sql"]}
	s, err = open(t, dir, older)
	if err != nil {
		t.Fatalf("older daemon on newer schema: %v", err)
	}
	_ = s.Close()
	if n := len(snapshots(t, dir)); n != 0 {
		t.Errorf("snapshots = %d, want 0", n)
	}
}

func deploy(app string) store.NewOp {
	return store.NewOp{Kind: api.OpDeploy, App: app, Env: "production", CreateEnv: true}
}

func TestStartOpLocksEnvironment(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	ctx := t.Context()
	first, err := s.StartOp(ctx, deploy("shop"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.StartOp(ctx, deploy("shop"))
	locked, ok := errors.AsType[*store.LockedError](err)
	if !ok || locked.Holder.ID != first.ID {
		t.Fatalf("second deploy err = %v, want LockedError naming %s", err, first.ID)
	}
	if _, err := s.StartOp(ctx, deploy("blog")); err != nil {
		t.Errorf("deploy to another app should not be locked: %v", err)
	}
	if err := s.FinishOp(ctx, first.ID, api.OpFailed, api.CodeBuildFailed, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartOp(ctx, deploy("shop")); err != nil {
		t.Errorf("deploy after the holder finished: %v", err)
	}
}

func TestRacingFirstDeploys(t *testing.T) {
	t.Parallel()
	for range 20 {
		s := newStore(t)
		var wg sync.WaitGroup
		errs := make([]error, 8)
		for i := range errs {
			wg.Go(func() { _, errs[i] = s.StartOp(t.Context(), deploy("new-app")) })
		}
		wg.Wait()
		ok, locked := 0, 0
		for _, err := range errs {
			switch _, isLocked := errors.AsType[*store.LockedError](err); {
			case err == nil:
				ok++
			case isLocked:
				locked++
			default:
				t.Fatalf("unexpected error: %v", err)
			}
		}
		if ok != 1 || locked != len(errs)-1 {
			t.Fatalf("ok=%d locked=%d, want exactly one winner", ok, locked)
		}
	}
}

func TestFailRunningOpsFreesLocks(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	ctx := context.WithoutCancel(t.Context())
	op, err := s.StartOp(ctx, deploy("shop"))
	if err != nil {
		t.Fatal(err)
	}
	ids, err := s.FailRunningOps(ctx, "interrupted")
	if err != nil || len(ids) != 1 || ids[0] != op.ID {
		t.Fatalf("FailRunningOps = %v, %v", ids, err)
	}
	got, err := s.Op(ctx, op.ID)
	if err != nil || got.State != api.OpFailed || got.FinishedAt.IsZero() {
		t.Errorf("op after boot = %+v, %v", got, err)
	}
	if got.StartedAt.Location() != time.UTC {
		t.Errorf("times must be UTC")
	}
	if _, err := s.StartOp(ctx, deploy("shop")); err != nil {
		t.Errorf("lock not freed: %v", err)
	}
}

func TestSubnetsAreUnique(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	seen := map[string]bool{}
	for i := range 100 {
		app := "app-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		if _, err := s.StartOp(t.Context(), deploy(app)); err != nil {
			t.Fatalf("env %d: %v", i, err)
		}
		env, err := s.Env(t.Context(), app, "production")
		if err != nil {
			t.Fatal(err)
		}
		if seen[env.Subnet] {
			t.Fatalf("subnet %s reused", env.Subnet)
		}
		seen[env.Subnet] = true
	}
}

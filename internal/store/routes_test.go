package store_test

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/visheshgubrani/kajo/internal/store"
)

func TestServingRoutesSkipEnvironmentsWithoutContainers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := open(t, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.EnsureServer(t.Context(), "test"); err != nil {
		t.Fatal(err)
	}
	serving, err := s.StartOp(t.Context(), deploy("shop"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.StartOp(t.Context(), deploy("blog")); err != nil {
		t.Fatal(err)
	}
	blog, err := s.Env(t.Context(), "blog", "production")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "state.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE environments SET active_op_id = ? WHERE id = ?`, []any{serving.ID, serving.EnvID}},
		{`INSERT INTO routes (host, env_id, service, kind, port) VALUES (?, ?, 'web', 'custom', 8080)`, []any{"shop.test", serving.EnvID}},
		{`INSERT INTO routes (host, env_id, service, kind, port) VALUES (?, ?, 'api', 'custom', 9000)`, []any{"api.shop.test", serving.EnvID}},
		{`INSERT INTO routes (host, env_id, service, kind, port) VALUES (?, ?, 'web', 'custom', 80)`, []any{"blog.test", blog.ID}},
	} {
		if _, err := db.ExecContext(t.Context(), q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ServingRoutes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []store.ServingRoute{
		{Host: "api.shop.test", Service: "api", Port: 9000, ActiveOpID: serving.ID},
		{Host: "shop.test", Service: "web", Port: 8080, ActiveOpID: serving.ID},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("serving routes (-want +got):\n%s", diff)
	}
	envs, err := s.Environments(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(envs) != 2 || envs[0].App != "blog" || envs[1].App != "shop" || envs[1].ActiveOpID != serving.ID {
		t.Errorf("environments = %+v", envs)
	}
}

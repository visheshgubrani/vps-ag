package store_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/store"
)

func release(t *testing.T, s *store.Store, op store.Operation) store.Release {
	t.Helper()
	r, err := s.InsertRelease(t.Context(), store.NewRelease{
		EnvID: op.EnvID, OpID: op.ID, Images: map[string]string{"web": "sha256:abc"},
		Config: `{"version":1}`, ConfigSchema: 1, GitSHA: "deadbeef", Source: "upload",
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestSwitchReleaseMakesItCurrent(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	op, err := s.StartOp(t.Context(), deploy("shop"))
	if err != nil {
		t.Fatal(err)
	}
	r := release(t, s, op)
	if r.Seq != 1 || r.State != api.ReleasePending {
		t.Fatalf("release = %+v", r)
	}
	routes := []store.Route{{Host: "shop.test", Service: "web", Kind: api.RouteCustom, Port: 8080}}
	if err := s.SwitchRelease(t.Context(), op.EnvID, r.ID, op.ID, routes); err != nil {
		t.Fatal(err)
	}
	env, err := s.Env(t.Context(), "shop", "production")
	if err != nil {
		t.Fatal(err)
	}
	if env.CurrentReleaseID != r.ID || env.ActiveOpID != op.ID {
		t.Errorf("environment = %+v", env)
	}
	got, err := s.Release(t.Context(), r.ID)
	if err != nil || got.State != api.ReleaseHealthy || got.Images["web"] != "sha256:abc" {
		t.Errorf("release = %+v, %v", got, err)
	}
	row, err := s.Op(t.Context(), op.ID)
	if err != nil || row.ReleaseID != r.ID {
		t.Errorf("op release = %q, %v", row.ReleaseID, err)
	}
	serving, err := s.ServingRoutes(t.Context())
	if err != nil || len(serving) != 1 || serving[0].Port != 8080 {
		t.Errorf("serving = %+v, %v", serving, err)
	}
	// A second release gets the next number.
	if err := s.FinishOp(t.Context(), op.ID, api.OpSucceeded, "", ""); err != nil {
		t.Fatal(err)
	}
	op2, err := s.StartOp(t.Context(), deploy("shop"))
	if err != nil {
		t.Fatal(err)
	}
	if r2 := release(t, s, op2); r2.Seq != 2 {
		t.Errorf("second release seq = %d", r2.Seq)
	}
}

func TestSwitchReleaseRejectsTakenDomain(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	shop, err := s.StartOp(t.Context(), deploy("shop"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SwitchRelease(t.Context(), shop.EnvID, release(t, s, shop).ID, shop.ID,
		[]store.Route{{Host: "shop.test", Service: "web", Kind: api.RouteCustom, Port: 80}}); err != nil {
		t.Fatal(err)
	}
	blog, err := s.StartOp(t.Context(), deploy("blog"))
	if err != nil {
		t.Fatal(err)
	}
	if o, err := s.HostTaken(t.Context(), "blog", "production", []string{"blog.test", "shop.test"}); err != nil || o.App != "shop" {
		t.Errorf("HostTaken = %+v, %v", o, err)
	}
	if _, err := s.HostTaken(t.Context(), "shop", "production", []string{"shop.test"}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("an app's own host counts as taken: %v", err)
	}
	r := release(t, s, blog)
	err = s.SwitchRelease(t.Context(), blog.EnvID, r.ID, blog.ID,
		[]store.Route{{Host: "shop.test", Service: "web", Kind: api.RouteCustom, Port: 80}})
	if taken, ok := errors.AsType[*store.DomainTakenError](err); !ok || taken.App != "shop" {
		t.Fatalf("err = %v, want DomainTakenError naming shop", err)
	}
	env, _ := s.Env(t.Context(), "blog", "production")
	got, _ := s.Release(t.Context(), r.ID)
	if env.CurrentReleaseID != "" || env.ActiveOpID != "" || got.State != api.ReleasePending {
		t.Errorf("a rejected switch changed state: env %+v, release %s", env, got.State)
	}
	if err := s.FailRelease(t.Context(), r.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Release(t.Context(), r.ID); got.State != api.ReleaseFailed {
		t.Errorf("release state = %s, want failed", got.State)
	}
}

func TestLastOpIsTheNewestOfItsKind(t *testing.T) {
	t.Parallel()
	s := newStore(t)
	first, err := s.StartOp(t.Context(), deploy("shop"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FinishOp(t.Context(), first.ID, api.OpFailed, api.CodeBuildFailed, "boom"); err != nil {
		t.Fatal(err)
	}
	second, err := s.StartOp(t.Context(), deploy("shop"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.LastOp(t.Context(), second.EnvID, api.OpDeploy)
	if err != nil || got.ID != second.ID || got.State != api.OpRunning {
		t.Errorf("LastOp = %+v, %v; want the running second deploy", got, err)
	}
	if _, err := s.LastOp(t.Context(), "no-such-env", api.OpDeploy); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown env: %v", err)
	}
}

func TestReadAPIPort(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.db")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadAPIPort(t.Context(), empty); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("empty DB: %v, want ErrNotFound", err)
	}
	garbage := filepath.Join(dir, "garbage.db")
	if err := os.WriteFile(garbage, []byte("this is not a database, just 32+ bytes of text"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadAPIPort(t.Context(), garbage); err == nil || errors.Is(err, store.ErrNotFound) {
		t.Errorf("garbage DB: %v, want a read error", err)
	}
	path := filepath.Join(dir, "state.db")
	st, err := store.Open(t.Context(), store.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnsureServer(t.Context(), "box"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetAPIPort(t.Context(), 8443); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	if p, err := store.ReadAPIPort(t.Context(), path); err != nil || p != 8443 {
		t.Errorf("installed DB: %d, %v", p, err)
	}
}

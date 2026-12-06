package ops_test

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/docker"
	"github.com/visheshgubrani/kajo/internal/ops"
	"github.com/visheshgubrani/kajo/internal/store"
)

type fakeDocker struct {
	mu         sync.Mutex
	containers []docker.Container
}

func (f *fakeDocker) ListManaged(_ context.Context, role docker.Role) ([]docker.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []docker.Container
	for _, c := range f.containers {
		if c.Labels[docker.LabelRole] == string(role) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *fakeDocker) RemoveContainer(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.containers = slices.DeleteFunc(f.containers, func(c docker.Container) bool { return c.ID == id })
	return nil
}

func (f *fakeDocker) add(id, op string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.containers = append(f.containers, docker.Container{ID: id, Labels: map[string]string{
		docker.LabelManaged: "true", docker.LabelRole: string(docker.RoleApp), docker.LabelOp: op,
	}})
}

func (f *fakeDocker) ids() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.containers {
		out = append(out, c.ID)
	}
	slices.Sort(out)
	return out
}

type harness struct {
	st     *store.Store
	docker *fakeDocker
	runner *ops.Runner
	cfg    ops.Config
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(t.Context(), store.Options{Path: filepath.Join(dir, "state.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.EnsureServer(t.Context(), "test"); err != nil {
		t.Fatal(err)
	}
	h := &harness{st: st, docker: &fakeDocker{}}
	h.cfg = ops.Config{Store: st, Docker: h.docker, LogDir: filepath.Join(dir, "ops"), Logger: slog.New(slog.DiscardHandler)}
	h.serve(t)
	return h
}

// serve starts a runner whose Serve loop stops when the test ends.
func (h *harness) serve(t *testing.T) {
	t.Helper()
	r := ops.New(h.cfg)
	h.runner = r
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() { r.Serve(ctx) })
	t.Cleanup(func() { cancel(); wg.Wait() })
}

func deploy(app string) store.NewOp {
	return store.NewOp{
		Kind: api.OpDeploy, App: app, Env: "production", CreateEnv: true,
		Actor: api.Actor{TokenID: "t1", Name: "owner", Kind: "human"},
	}
}

func follow(t *testing.T, r *ops.Runner, id string) ([]string, api.Operation) {
	t.Helper()
	var lines []string
	op, err := r.Follow(t.Context(), id, func(l api.LogLine) error {
		lines = append(lines, l.Line)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return lines, op
}

func TestOperationSucceedsWithStepsAndLog(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	op, err := h.runner.Start(t.Context(), deploy("shop"), func(ctx context.Context, op *ops.Op) error {
		op.Step(ctx, "build")
		op.Logf("line one\nline two")
		op.Step(ctx, "switch")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	lines, final := follow(t, h.runner, op.ID)
	if diff := cmp.Diff([]string{"==> build", "line one", "line two", "==> switch"}, lines); diff != "" {
		t.Errorf("log (-want +got):\n%s", diff)
	}
	if final.State != api.OpSucceeded || len(final.Steps) != 2 || final.Steps[1].State != api.StepSucceeded {
		t.Errorf("final = %+v", final)
	}
	if final.App != "shop" || final.Env != "production" || final.Actor.Name != "owner" {
		t.Errorf("final = %+v", final)
	}
}

func TestSecondDeployIsLocked(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	release := make(chan struct{})
	first, err := h.runner.Start(t.Context(), deploy("shop"), func(context.Context, *ops.Op) error {
		<-release
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.runner.Start(t.Context(), deploy("shop"), func(context.Context, *ops.Op) error { return nil })
	apiErr, ok := errors.AsType[*api.Error](err)
	if !ok || apiErr.Code != api.CodeDeployLocked || !strings.Contains(apiErr.Message, first.ID) {
		t.Fatalf("second deploy err = %v, want deploy_locked naming %s", err, first.ID)
	}
	other, err := h.runner.Start(t.Context(), deploy("blog"), func(context.Context, *ops.Op) error { return nil })
	if err != nil {
		t.Fatalf("other app: %v", err)
	}
	follow(t, h.runner, other.ID)
	close(release)
	follow(t, h.runner, first.ID)
	if _, err := h.runner.Start(t.Context(), deploy("shop"), func(context.Context, *ops.Op) error { return nil }); err != nil {
		t.Errorf("deploy after the first finished: %v", err)
	}
}

func TestFailedOperationRemovesOnlyItsContainers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.docker.add("other", "some-other-op")
	op, err := h.runner.Start(t.Context(), deploy("shop"), func(ctx context.Context, op *ops.Op) error {
		op.Step(ctx, "health")
		h.docker.add("mine", op.ID)
		return api.Errorf(api.CodeHealthCheckFailed, "web did not become healthy")
	})
	if err != nil {
		t.Fatal(err)
	}
	_, final := follow(t, h.runner, op.ID)
	if final.State != api.OpFailed || final.Error == nil || final.Error.Code != api.CodeHealthCheckFailed {
		t.Errorf("final = %+v", final)
	}
	if final.Steps[0].State != api.StepFailed {
		t.Errorf("step = %+v", final.Steps[0])
	}
	if diff := cmp.Diff([]string{"other"}, h.docker.ids()); diff != "" {
		t.Errorf("containers (-want +got):\n%s", diff)
	}
}

func TestUnexpectedErrorIsInternalWithoutDetails(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	op, err := h.runner.Start(t.Context(), deploy("shop"), func(context.Context, *ops.Op) error {
		return errors.New("dial unix /var/run/docker.sock: secret detail")
	})
	if err != nil {
		t.Fatal(err)
	}
	lines, final := follow(t, h.runner, op.ID)
	if final.Error == nil || final.Error.Code != api.CodeInternal || strings.Contains(final.Error.Message, "secret detail") {
		t.Errorf("final error = %+v", final.Error)
	}
	if strings.Contains(strings.Join(lines, "\n"), "secret detail") {
		t.Errorf("op log has internals: %v", lines)
	}
}

func TestRecoverAfterCrash(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// A crash mid-deploy leaves a running operation and its container.
	crashed, err := h.st.StartOp(t.Context(), deploy("shop"))
	if err != nil {
		t.Fatal(err)
	}
	h.docker.add("crashed-container", crashed.ID)
	h.docker.add("orphan", "op-that-no-longer-exists")

	h.serve(t) // the restarted daemon
	if err := h.runner.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := h.runner.Get(t.Context(), crashed.ID)
	if err != nil || got.State != api.OpFailed {
		t.Errorf("crashed op = %+v, %v", got, err)
	}
	if ids := h.docker.ids(); len(ids) != 0 {
		t.Errorf("containers left: %v", ids)
	}
	if _, err := h.runner.Start(t.Context(), deploy("shop"), func(context.Context, *ops.Op) error { return nil }); err != nil {
		t.Errorf("lock not freed after recovery: %v", err)
	}
}

func TestStartOnMissingEnvIsNotFound(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	n := deploy("ghost")
	n.CreateEnv = false
	_, err := h.runner.Start(t.Context(), n, func(context.Context, *ops.Op) error { return nil })
	if e, ok := errors.AsType[*api.Error](err); !ok || e.Code != api.CodeNotFound {
		t.Errorf("err = %v, want not_found", err)
	}
}

func TestGetUnknownIsNotFound(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, err := h.runner.Get(t.Context(), "nope")
	if e, ok := errors.AsType[*api.Error](err); !ok || e.Code != api.CodeNotFound {
		t.Errorf("err = %v", err)
	}
}

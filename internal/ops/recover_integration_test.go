//go:build integration

package ops_test

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/docker"
	"github.com/visheshgubrani/kajo/internal/ops"
	"github.com/visheshgubrani/kajo/internal/store"
)

const testImage = "alpine:3.22"

func appLabels(op string) map[string]string {
	return map[string]string{docker.LabelManaged: "true", docker.LabelRole: string(docker.RoleApp), docker.LabelOp: op}
}

// startContainer runs a sleeping container with labels.
func startContainer(t *testing.T, mc *client.Client, name string, labels map[string]string) string {
	t.Helper()
	ctx := t.Context()
	pull, err := mc.ImagePull(ctx, testImage, client.ImagePullOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := pull.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	res, err := mc.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name:   name,
		Config: &container.Config{Image: testImage, Cmd: []string{"sleep", "300"}, Labels: labels},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = mc.ContainerRemove(context.Background(), res.ID, client.ContainerRemoveOptions{Force: true})
	})
	if _, err := mc.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		t.Fatal(err)
	}
	return res.ID
}

func exists(t *testing.T, mc *client.Client, id string) bool {
	t.Helper()
	_, err := mc.ContainerInspect(t.Context(), id, client.ContainerInspectOptions{})
	return err == nil
}

// TestRecoverRemovesContainersOfKilledDaemon reproduces the state a SIGKILL
// mid-deploy leaves (a running operation and its container) and boots a
// runner against real Docker.
func TestRecoverRemovesContainersOfKilledDaemon(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	st, err := store.Open(t.Context(), store.Options{Path: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.EnsureServer(t.Context(), "test"); err != nil {
		t.Fatal(err)
	}
	mc, err := client.New(client.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mc.Close() })
	dk, err := docker.New(mc.DaemonHost())
	if err != nil {
		t.Fatal(err)
	}

	crashed, err := st.StartOp(t.Context(), store.NewOp{Kind: api.OpDeploy, App: "itest-recover", Env: "production", CreateEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	// Another environment is serving from a finished deploy's containers.
	served, err := st.StartOp(t.Context(), store.NewOp{Kind: api.OpDeploy, App: "itest-serving", Env: "production", CreateEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.FinishOp(t.Context(), served.ID, api.OpSucceeded, "", ""); err != nil {
		t.Fatal(err)
	}
	h := &harness{dbPath: dbPath}
	h.setActiveOp(t, served.EnvID, served.ID)
	serving := startContainer(t, mc, "kajo-itest-recover-serving", appLabels(served.ID))
	mine := startContainer(t, mc, "kajo-itest-recover-crashed", appLabels(crashed.ID))
	notOurs := startContainer(t, mc, "kajo-itest-recover-not-ours", map[string]string{"example": "x"})

	runner := ops.New(ops.Config{Store: st, Docker: dk, LogDir: filepath.Join(dir, "ops"), Logger: slog.New(slog.DiscardHandler)})
	if err := runner.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	op, err := runner.Get(t.Context(), crashed.ID)
	if err != nil || op.State != api.OpFailed {
		t.Errorf("interrupted op = %+v, %v", op, err)
	}
	if exists(t, mc, mine) {
		t.Error("the crashed deploy's container is still there")
	}
	if !exists(t, mc, serving) {
		t.Error("recovery removed a container that serves an environment")
	}
	if !exists(t, mc, notOurs) {
		t.Error("recovery removed a container kajo does not manage")
	}
}

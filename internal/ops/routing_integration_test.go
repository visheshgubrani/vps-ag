//go:build integration

package ops_test

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json/v2"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/caddy"
	"github.com/visheshgubrani/kajo/internal/docker"
	"github.com/visheshgubrani/kajo/internal/ops"
	"github.com/visheshgubrani/kajo/internal/store"
)

// routing is a state DB, a test Caddy publishing 443 on a loopback port,
// and the app containers a test starts. Its names never collide with a
// production kajo-caddy.
type routing struct {
	t      *testing.T
	mc     *client.Client
	dk     *docker.Client
	st     *store.Store
	dbPath string
	proxy  *caddy.Manager
	caddy  string
	port   int
}

func newRouting(t *testing.T, name string) *routing {
	t.Helper()
	dir := t.TempDir()
	r := &routing{t: t, dbPath: filepath.Join(dir, "state.db"), caddy: "kajo-itest-" + name + "-caddy"}
	var err error
	if r.st, err = store.Open(t.Context(), store.Options{Path: r.dbPath}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.EnsureServer(t.Context(), "test"); err != nil {
		t.Fatal(err)
	}
	if r.mc, err = client.New(client.FromEnv); err != nil {
		t.Fatal(err)
	}
	if r.dk, err = docker.New(r.mc.DaemonHost()); err != nil {
		t.Fatal(err)
	}
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r.port = ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	r.proxy = caddy.New(caddy.Config{
		Docker:         r.dk,
		Logger:         slog.New(slog.DiscardHandler),
		SocketDir:      filepath.Join(dir, "admin"),
		SocketMode:     "0666", // tests run unprivileged; production uses 0600
		Name:           r.caddy,
		Publish:        []docker.Publish{{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: uint16(r.port), ContainerPort: 443}}, //nolint:gosec // a TCP port fits uint16
		InternalIssuer: true,
	})
	if err := os.Mkdir(filepath.Join(dir, "admin"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.cleanup)
	return r
}

func (r *routing) cleanup() {
	ctx := context.Background()
	apps, _ := r.dk.ListManaged(ctx, docker.RoleApp)
	for _, c := range apps {
		if strings.HasPrefix(c.Name, "kajo-itest-") {
			_ = r.dk.RemoveContainer(ctx, c.ID)
		}
	}
	_ = r.dk.RemoveContainer(ctx, r.caddy)
	for _, v := range []string{r.caddy + "-data", r.caddy + "-config"} {
		_, _ = r.mc.VolumeRemove(ctx, v, client.VolumeRemoveOptions{Force: true})
	}
	envs, _ := r.st.Environments(ctx)
	for _, e := range envs {
		_ = r.dk.RemoveNetwork(ctx, docker.NetworkName(e.App, e.Name))
	}
	_ = r.st.Close()
	_ = r.dk.Close()
	_ = r.mc.Close()
}

// serve creates an environment whose finished deploy runs one `web`
// container answering body, routed from host.
func (r *routing) serve(app, host, body string) store.Operation {
	t := r.t
	t.Helper()
	ctx := t.Context()
	op, err := r.st.StartOp(ctx, store.NewOp{Kind: api.OpDeploy, App: app, Env: "production", CreateEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	env, err := r.st.Env(ctx, app, "production")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := ops.NetworkSpec(env)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.dk.EnsureNetwork(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if err := r.dk.EnsureImage(ctx, caddy.Image); err != nil {
		t.Fatal(err)
	}
	_, err = r.dk.RunContainer(ctx, docker.ContainerSpec{
		Name:    "kajo-itest-" + app + "-web",
		Image:   caddy.Image,
		Cmd:     []string{"caddy", "respond", "--listen", ":8080", "--body", body},
		Labels:  map[string]string{docker.LabelRole: string(docker.RoleApp), docker.LabelOp: op.ID},
		Network: spec.Name,
		// The short alias is for traffic inside the app only (C18).
		Aliases:     []string{docker.UpstreamAlias(op.ID, "web"), "web"},
		MemoryBytes: 64 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.FinishOp(ctx, op.ID, api.OpSucceeded, "", ""); err != nil {
		t.Fatal(err)
	}
	r.exec(`UPDATE environments SET active_op_id = ? WHERE id = ?`, op.ID, op.EnvID)
	r.exec(`INSERT INTO routes (host, env_id, service, kind, port) VALUES (?, ?, 'web', 'custom', 8080)`, host, op.EnvID)
	return op
}

func (r *routing) exec(q string, args ...any) {
	r.t.Helper()
	db, err := sql.Open("sqlite", "file:"+r.dbPath+"?_pragma=busy_timeout(5000)")
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(r.t.Context(), q, args...); err != nil {
		r.t.Fatal(err)
	}
}

func (r *routing) restore() {
	r.t.Helper()
	if err := ops.RestoreRouting(r.t.Context(), r.st, r.dk, r.proxy); err != nil {
		r.t.Fatal(err)
	}
}

// get fetches https://host/ through the test Caddy.
func (r *routing) get(host string) (string, error) {
	addr := "127.0.0.1:" + strconv.Itoa(r.port)
	hc := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		// Caddy's internal CA signs the test certificates.
		TLSClientConfig: &tls.Config{ServerName: host, InsecureSkipVerify: true}, //nolint:gosec // test against Caddy's local CA
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}}
	req, err := http.NewRequestWithContext(r.t.Context(), http.MethodGet, "https://"+host+"/", nil)
	if err != nil {
		return "", err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %d", resp.StatusCode)
	}
	return string(b), err
}

// expect waits for host to answer want; certificates are issued
// asynchronously after a load.
func (r *routing) expect(host, want string) {
	r.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var got string
	var err error
	for time.Now().Before(deadline) {
		if got, err = r.get(host); err == nil && got == want {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	r.t.Fatalf("GET %s = %q, %v; want %q", host, got, err, want)
}

// probe runs wget against url from a throwaway container on network and
// returns its exit code.
func (r *routing) probe(network, url string) int {
	t := r.t
	t.Helper()
	ctx := t.Context()
	if err := r.dk.EnsureImage(ctx, testImage); err != nil {
		t.Fatal(err)
	}
	res, err := r.mc.ContainerCreate(ctx, client.ContainerCreateOptions{
		Config:     &container.Config{Image: testImage, Cmd: []string{"wget", "-T", "3", "-q", "-O", "/dev/null", url}},
		HostConfig: &container.HostConfig{NetworkMode: container.NetworkMode(network)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = r.mc.ContainerRemove(context.Background(), res.ID, client.ContainerRemoveOptions{Force: true})
	}()
	wait := r.mc.ContainerWait(ctx, res.ID, client.ContainerWaitOptions{Condition: container.WaitConditionNextExit})
	if _, err := r.mc.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case w := <-wait.Result:
		return int(w.StatusCode)
	case err := <-wait.Error:
		t.Fatal(err)
	}
	return -1
}

func (r *routing) ip(containerName, network string) string {
	r.t.Helper()
	res, err := r.mc.ContainerInspect(r.t.Context(), containerName, client.ContainerInspectOptions{})
	if err != nil {
		r.t.Fatal(err)
	}
	ep, ok := res.Container.NetworkSettings.Networks[network]
	if !ok {
		r.t.Fatalf("%s is not on %s", containerName, network)
	}
	return ep.IPAddress.String()
}

func (r *routing) memoryMB() float64 {
	r.t.Helper()
	res, err := r.mc.ContainerStats(r.t.Context(), r.caddy, client.ContainerStatsOptions{})
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	var s container.StatsResponse
	if err := json.UnmarshalRead(res.Body, &s); err != nil {
		r.t.Fatal(err)
	}
	return float64(s.MemoryStats.Usage-s.MemoryStats.Stats["inactive_file"]) / (1 << 20)
}

func TestCaddyJoinsHundredAppNetworks(t *testing.T) {
	r := newRouting(t, "hundred")
	ctx := t.Context()
	start := time.Now()
	for i := range 100 {
		app := fmt.Sprintf("itest-net-%03d", i)
		if _, err := r.st.StartOp(ctx, store.NewOp{Kind: api.OpDeploy, App: app, Env: "production", CreateEnv: true}); err != nil {
			t.Fatalf("env %d: %v", i, err)
		}
	}
	envs, err := r.st.Environments(ctx)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(envs))
	for _, e := range envs {
		spec, err := ops.NetworkSpec(e)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.dk.EnsureNetwork(ctx, spec); err != nil {
			t.Fatalf("network %d of 100: %v", len(names)+1, err)
		}
		names = append(names, spec.Name)
	}
	networksTook := time.Since(start)
	if err := r.dk.EnsureImage(ctx, caddy.Image); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	if err := r.proxy.Ensure(ctx, names); err != nil {
		t.Fatal(err)
	}
	caddyTook := time.Since(start)
	info, found, err := r.dk.InspectContainer(ctx, r.caddy)
	if err != nil || !found {
		t.Fatalf("caddy container: found=%v %v", found, err)
	}
	raw, err := r.mc.ContainerInspect(ctx, r.caddy, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// Caddy is protected from the OOM killer, so an app dies first (C19).
	if hc := raw.Container.HostConfig; hc.OomScoreAdj != -500 || hc.RestartPolicy.Name != container.RestartPolicyUnlessStopped {
		t.Errorf("caddy oom_score_adj = %d, restart = %q", hc.OomScoreAdj, hc.RestartPolicy.Name)
	}
	joined := map[string]bool{}
	for _, n := range info.Networks {
		joined[n] = true
	}
	for _, n := range names {
		if !joined[n] {
			t.Fatalf("caddy did not join %s", n)
		}
	}
	if err := r.proxy.Sync(ctx, func(context.Context) ([]caddy.Route, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	t.Logf("100 networks created in %s; caddy started and joined all 100 in %s; caddy memory %.1f MB",
		networksTook.Round(time.Millisecond), caddyTook.Round(time.Millisecond), r.memoryMB())
}

func TestRoutingIsolatesApps(t *testing.T) {
	r := newRouting(t, "isolation")
	a := r.serve("itest-rt-a", "a.kajo.test", "app-a")
	r.serve("itest-rt-b", "b.kajo.test", "app-b")
	r.restore()

	// Two apps each have a `web` service; each host reaches its own.
	r.expect("a.kajo.test", "app-a")
	r.expect("b.kajo.test", "app-b")

	netA := docker.NetworkName("itest-rt-a", "production")
	netB := docker.NetworkName("itest-rt-b", "production")
	if code := r.probe(netA, "http://web:8080/"); code != 0 {
		t.Errorf("app a cannot reach its own web service: exit %d", code)
	}
	if code := r.probe(netA, "http://"+r.ip("kajo-itest-itest-rt-b-web", netB)+":8080/"); code == 0 {
		t.Error("app a reached app b's container")
	}
	if code := r.probe(netA, "http://"+docker.UpstreamAlias(a.ID, "web")+":8080/"); code != 0 {
		t.Errorf("per-generation alias does not resolve inside the app: exit %d", code)
	}
	// The admin API listens only on the host socket.
	if code := r.probe(netA, "http://"+r.ip(r.caddy, netA)+":2019/config/"); code == 0 {
		t.Error("caddy's admin API is reachable from an app container")
	}

	// Caddy restarts on its own, with the daemon not running: it resumes
	// its last config (C25).
	if _, err := r.mc.ContainerRestart(t.Context(), r.caddy, client.ContainerRestartOptions{}); err != nil {
		t.Fatal(err)
	}
	r.expect("a.kajo.test", "app-a")
	r.expect("b.kajo.test", "app-b")
}

func TestRestoreRoutingRebuildsCaddyFromState(t *testing.T) {
	r := newRouting(t, "restore")
	r.serve("itest-rs-a", "a.kajo.test", "app-a")
	r.restore()
	r.expect("a.kajo.test", "app-a")

	// A stopped Caddy is started again, not recreated, and reloaded.
	if _, err := r.mc.ContainerStop(t.Context(), r.caddy, client.ContainerStopOptions{}); err != nil {
		t.Fatal(err)
	}
	r.restore()
	r.expect("a.kajo.test", "app-a")

	// With Caddy and its saved config gone, boot rebuilds both from the DB.
	if err := r.dk.RemoveContainer(t.Context(), r.caddy); err != nil {
		t.Fatal(err)
	}
	if _, err := r.mc.VolumeRemove(t.Context(), r.caddy+"-config", client.VolumeRemoveOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	r.serve("itest-rs-b", "b.kajo.test", "app-b")
	r.restore()
	r.expect("a.kajo.test", "app-a")
	r.expect("b.kajo.test", "app-b")
}

//go:build integration

// Package itest is the shared harness for integration tests against local
// Docker: a state DB, a runner, a test Caddy on a loopback port, and the
// deploy and observe services. It builds only with the integration tag.
package itest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"io/fs"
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

	"github.com/moby/moby/client"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/caddy"
	"github.com/visheshgubrani/kajo/internal/deploy"
	"github.com/visheshgubrani/kajo/internal/docker"
	"github.com/visheshgubrani/kajo/internal/observe"
	"github.com/visheshgubrani/kajo/internal/ops"
	"github.com/visheshgubrani/kajo/internal/store"
)

// PublicIP is the documentation address deploys report as the server's.
const PublicIP = "203.0.113.7"

// env is a daemon's deploy machinery against local Docker, with a test
// Caddy publishing 443 on a loopback port.
// Env is one harness; its cleanup removes every Docker object it made.
type Env struct {
	t        *testing.T
	St       *store.Store
	MC       *client.Client
	DK       *docker.Client
	Runner   *ops.Runner
	Deployer *deploy.Service
	Observe  *observe.Service
	Caddy    string
	Port     int
	apps     []string
}

// New starts a harness; name keeps its Docker objects apart.
func New(t *testing.T, name string) *Env {
	t.Helper()
	dir := t.TempDir()
	e := &Env{t: t, Caddy: "kajo-itest-" + name + "-caddy"}
	var err error
	if e.St, err = store.Open(t.Context(), store.Options{Path: filepath.Join(dir, "state.db")}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.St.EnsureServer(t.Context(), "test"); err != nil {
		t.Fatal(err)
	}
	if e.MC, err = client.New(client.FromEnv); err != nil {
		t.Fatal(err)
	}
	if e.DK, err = docker.New(e.MC.DaemonHost()); err != nil {
		t.Fatal(err)
	}
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e.Port = ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	sock := filepath.Join(dir, "admin")
	if err := os.Mkdir(sock, 0o700); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	proxy := caddy.New(caddy.Config{
		Docker: e.DK, Logger: log, SocketDir: sock, SocketMode: "0666", Name: e.Caddy,
		Publish:        []docker.Publish{{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: uint16(e.Port), ContainerPort: 443}}, //nolint:gosec // a TCP port fits uint16
		InternalIssuer: true,
		HTTPSAddr:      "127.0.0.1:" + strconv.Itoa(e.Port),
	})
	e.Runner = ops.New(ops.Config{Store: e.St, Docker: e.DK, LogDir: filepath.Join(dir, "ops"), Logger: log})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.Runner.Serve(ctx); close(done) }()
	e.Observe = observe.New(observe.Config{Store: e.St, Docker: e.DK, Caddy: proxy, Logger: log})
	e.Deployer = deploy.New(deploy.Config{
		Store: e.St, Runner: e.Runner, Docker: e.DK, Caddy: proxy, Logger: log,
		WorkDir: filepath.Join(dir, "builds"),
	})
	t.Cleanup(func() {
		cancel()
		<-done
		e.cleanup()
	})
	return e
}

func (e *Env) cleanup() {
	ctx := context.Background()
	cs, _ := e.DK.ListManaged(ctx, docker.RoleApp)
	for _, c := range cs {
		for _, a := range e.apps {
			if c.Labels[docker.LabelApp] == a {
				_ = e.DK.RemoveContainer(ctx, c.ID)
			}
		}
	}
	_ = e.DK.RemoveContainer(ctx, e.Caddy)
	for _, v := range []string{e.Caddy + "-data", e.Caddy + "-config"} {
		_, _ = e.MC.VolumeRemove(ctx, v, client.VolumeRemoveOptions{Force: true})
	}
	for _, a := range e.apps {
		_ = e.DK.RemoveNetwork(ctx, docker.NetworkName(a, "production"))
		imgs, _ := e.MC.ImageList(ctx, client.ImageListOptions{Filters: client.Filters{}.Add("label", docker.LabelApp+"="+a)})
		for _, img := range imgs.Items {
			_, _ = e.MC.ImageRemove(ctx, img.ID, client.ImageRemoveOptions{Force: true, PruneChildren: true})
		}
	}
	_ = e.St.Close()
	_ = e.DK.Close()
	_ = e.MC.Close()
}

// app copies examples/hello into a temp dir, renamed to name, and applies
// files on top.
// App copies examples/hello into a temp dir, renamed to name, with files
// written on top.
func (e *Env) App(name string, files map[string]string) string {
	e.t.Helper()
	e.apps = append(e.apps, name)
	dir := e.t.TempDir()
	src := filepath.Join("..", "..", "examples", "hello")
	if err := os.CopyFS(dir, os.DirFS(src)); err != nil {
		e.t.Fatal(err)
	}
	m, err := os.ReadFile(filepath.Join(dir, "kajo.yaml")) //nolint:gosec // test temp dir
	if err != nil {
		e.t.Fatal(err)
	}
	files["kajo.yaml"] = cmpOr(files["kajo.yaml"], strings.Replace(string(m), "app: hello", "app: "+name, 1))
	for p, body := range files {
		if err := os.WriteFile(filepath.Join(dir, p), []byte(body), 0o600); err != nil {
			e.t.Fatal(err)
		}
	}
	return dir
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func tarDir(t *testing.T, dir string) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		b, err := os.ReadFile(p) //nolint:gosec // test temp dir
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{Name: filepath.ToSlash(rel), Mode: 0o600, Size: int64(len(b)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err = tw.Write(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = gz.Close()
	return &buf
}

// deploy runs a deploy of dir to completion.
// Deploy runs a deploy of dir to completion.
func (e *Env) Deploy(dir string) (api.Operation, error) {
	e.t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "kajo.yaml")) //nolint:gosec // test temp dir
	if err != nil {
		e.t.Fatal(err)
	}
	m, err := api.ParseManifest(raw)
	if err != nil {
		e.t.Fatal(err)
	}
	id, err := e.Deployer.Accept(e.t.Context(), deploy.Request{
		App: m.App, Env: "production", Manifest: raw, GitSHA: "abc123", PublicIP: PublicIP, Source: tarDir(e.t, dir),
	})
	if err != nil {
		return api.Operation{}, err
	}
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		op, err := e.Runner.Get(e.t.Context(), id)
		if err != nil {
			e.t.Fatal(err)
		}
		if op.State != api.OpRunning {
			return op, nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	e.t.Fatalf("deploy %s did not finish", id)
	return api.Operation{}, nil
}

// MustDeploy deploys dir and fails the test unless it succeeds.
func (e *Env) MustDeploy(dir string) api.Operation {
	e.t.Helper()
	op, err := e.Deploy(dir)
	if err != nil {
		e.t.Fatal(err)
	}
	if op.State != api.OpSucceeded {
		e.t.Fatalf("deploy failed: %+v", op.Error)
	}
	return op
}

// Get fetches https://host/ through the test Caddy.
func (e *Env) Get(host string) (string, error) {
	addr := "127.0.0.1:" + strconv.Itoa(e.Port)
	hc := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{ServerName: host, InsecureSkipVerify: true}, //nolint:gosec // test against Caddy's local CA
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}}
	req, err := http.NewRequestWithContext(e.t.Context(), http.MethodGet, "https://"+host+"/", nil)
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

// Expect waits until host answers with a body containing want.
func (e *Env) Expect(host, want string) {
	e.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var got string
	var err error
	for time.Now().Before(deadline) {
		if got, err = e.Get(host); err == nil && strings.Contains(got, want) {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	e.t.Fatalf("GET %s = %q, %v; want it to contain %q", host, got, err, want)
}

// containers returns the app's containers by service.
// Containers returns the app's containers by service.
func (e *Env) Containers(app string) map[string][]docker.Container {
	e.t.Helper()
	cs, err := e.DK.ListManaged(e.t.Context(), docker.RoleApp)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string][]docker.Container{}
	for _, c := range cs {
		if c.Labels[docker.LabelApp] == app {
			out[c.Labels[docker.LabelService]] = append(out[c.Labels[docker.LabelService]], c)
		}
	}
	return out
}

// Release returns the release with id.
func (e *Env) Release(id string) store.Release {
	e.t.Helper()
	r, err := e.St.Release(e.t.Context(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

//go:build integration

package deploy_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"errors"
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
	"github.com/visheshgubrani/kajo/internal/ops"
	"github.com/visheshgubrani/kajo/internal/store"
)

const testIP = "203.0.113.7"

// env is a daemon's deploy machinery against local Docker, with a test
// Caddy publishing 443 on a loopback port.
type env struct {
	t      *testing.T
	st     *store.Store
	mc     *client.Client
	dk     *docker.Client
	runner *ops.Runner
	svc    *deploy.Service
	caddy  string
	port   int
	apps   []string
}

func newEnv(t *testing.T, name string) *env {
	t.Helper()
	dir := t.TempDir()
	e := &env{t: t, caddy: "kajo-itest-" + name + "-caddy"}
	var err error
	if e.st, err = store.Open(t.Context(), store.Options{Path: filepath.Join(dir, "state.db")}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.EnsureServer(t.Context(), "test"); err != nil {
		t.Fatal(err)
	}
	if e.mc, err = client.New(client.FromEnv); err != nil {
		t.Fatal(err)
	}
	if e.dk, err = docker.New(e.mc.DaemonHost()); err != nil {
		t.Fatal(err)
	}
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e.port = ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	sock := filepath.Join(dir, "admin")
	if err := os.Mkdir(sock, 0o700); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	proxy := caddy.New(caddy.Config{
		Docker: e.dk, Logger: log, SocketDir: sock, SocketMode: "0666", Name: e.caddy,
		Publish:        []docker.Publish{{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: uint16(e.port), ContainerPort: 443}}, //nolint:gosec // a TCP port fits uint16
		InternalIssuer: true,
	})
	e.runner = ops.New(ops.Config{Store: e.st, Docker: e.dk, LogDir: filepath.Join(dir, "ops"), Logger: log})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.runner.Serve(ctx); close(done) }()
	e.svc = deploy.New(deploy.Config{
		Store: e.st, Runner: e.runner, Docker: e.dk, Caddy: proxy, Logger: log,
		WorkDir: filepath.Join(dir, "builds"),
	})
	t.Cleanup(func() {
		cancel()
		<-done
		e.cleanup()
	})
	return e
}

func (e *env) cleanup() {
	ctx := context.Background()
	cs, _ := e.dk.ListManaged(ctx, docker.RoleApp)
	for _, c := range cs {
		for _, a := range e.apps {
			if c.Labels[docker.LabelApp] == a {
				_ = e.dk.RemoveContainer(ctx, c.ID)
			}
		}
	}
	_ = e.dk.RemoveContainer(ctx, e.caddy)
	for _, v := range []string{e.caddy + "-data", e.caddy + "-config"} {
		_, _ = e.mc.VolumeRemove(ctx, v, client.VolumeRemoveOptions{Force: true})
	}
	for _, a := range e.apps {
		_ = e.dk.RemoveNetwork(ctx, docker.NetworkName(a, "production"))
		imgs, _ := e.mc.ImageList(ctx, client.ImageListOptions{Filters: client.Filters{}.Add("label", docker.LabelApp+"="+a)})
		for _, img := range imgs.Items {
			_, _ = e.mc.ImageRemove(ctx, img.ID, client.ImageRemoveOptions{Force: true, PruneChildren: true})
		}
	}
	_ = e.st.Close()
	_ = e.dk.Close()
	_ = e.mc.Close()
}

// app copies examples/hello into a temp dir, renamed to name, and applies
// files on top.
func (e *env) app(name string, files map[string]string) string {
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
func (e *env) deploy(dir string) (api.Operation, error) {
	e.t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "kajo.yaml")) //nolint:gosec // test temp dir
	if err != nil {
		e.t.Fatal(err)
	}
	m, err := api.ParseManifest(raw)
	if err != nil {
		e.t.Fatal(err)
	}
	id, err := e.svc.Accept(e.t.Context(), deploy.Request{
		App: m.App, Env: "production", Manifest: raw, GitSHA: "abc123", PublicIP: testIP, Source: tarDir(e.t, dir),
	})
	if err != nil {
		return api.Operation{}, err
	}
	deadline := time.Now().Add(3 * time.Minute)
	for time.Now().Before(deadline) {
		op, err := e.runner.Get(e.t.Context(), id)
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

func (e *env) mustDeploy(dir string) api.Operation {
	e.t.Helper()
	op, err := e.deploy(dir)
	if err != nil {
		e.t.Fatal(err)
	}
	if op.State != api.OpSucceeded {
		e.t.Fatalf("deploy failed: %+v", op.Error)
	}
	return op
}

func (e *env) get(host string) (string, error) {
	addr := "127.0.0.1:" + strconv.Itoa(e.port)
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

func (e *env) expect(host, want string) {
	e.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var got string
	var err error
	for time.Now().Before(deadline) {
		if got, err = e.get(host); err == nil && strings.Contains(got, want) {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	e.t.Fatalf("GET %s = %q, %v; want it to contain %q", host, got, err, want)
}

// containers returns the app's containers by service.
func (e *env) containers(app string) map[string][]docker.Container {
	e.t.Helper()
	cs, err := e.dk.ListManaged(e.t.Context(), docker.RoleApp)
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

func (e *env) release(id string) store.Release {
	e.t.Helper()
	r, err := e.st.Release(e.t.Context(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func TestDeployExampleHello(t *testing.T) {
	e := newEnv(t, "hello")
	dir := e.app("hello", map[string]string{})
	op := e.mustDeploy(dir)
	host := "web.hello.203-0-113-7.sslip.io"
	if op.Result == nil || len(op.Result.URLs) != 1 || op.Result.URLs[0] != "https://"+host {
		t.Fatalf("result = %+v", op.Result)
	}
	e.expect(host, "hello from kajo")
	r := e.release(op.ReleaseID)
	if r.State != api.ReleaseHealthy || r.Seq != 1 || r.GitSHA != "abc123" || !strings.HasPrefix(r.Images["web"], "sha256:") {
		t.Errorf("release = %+v", r)
	}
	if !strings.Contains(r.Config, `"default_sslip"`) {
		t.Errorf("release config lacks the resolved host: %s", r.Config)
	}
	first := e.containers("hello")["web"]

	// A second deploy replaces the container and removes the previous one.
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("hello again\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	op2 := e.mustDeploy(dir)
	e.expect(host, "hello again")
	if r2 := e.release(op2.ReleaseID); r2.Seq != 2 {
		t.Errorf("second release seq = %d", r2.Seq)
	}
	now := e.containers("hello")["web"]
	if len(now) != 1 || len(first) != 1 || now[0].ID == first[0].ID {
		t.Errorf("containers before %v, after %v; want one new container", first, now)
	}
}

func TestFailedBuildKeepsServing(t *testing.T) {
	e := newEnv(t, "buildfail")
	dir := e.app("itest-buildfail", map[string]string{})
	e.mustDeploy(dir)
	host := "web.itest-buildfail.203-0-113-7.sslip.io"
	e.expect(host, "hello from kajo")
	before := e.containers("itest-buildfail")

	broken := "FROM busybox:1.37\nRUN echo kajo-build-marker && false\n"
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	op, err := e.deploy(dir)
	if err != nil {
		t.Fatal(err)
	}
	if op.State != api.OpFailed || op.Error == nil || op.Error.Code != api.CodeBuildFailed {
		t.Fatalf("op = %+v, want build_failed", op)
	}
	if !strings.Contains(op.Error.Message, "kajo-build-marker") {
		t.Errorf("error lacks the build log tail: %s", op.Error.Message)
	}
	if op.ReleaseID != "" {
		t.Errorf("a failed build recorded release %s", op.ReleaseID)
	}
	e.expect(host, "hello from kajo")
	if after := e.containers("itest-buildfail"); len(after["web"]) != 1 || after["web"][0].ID != before["web"][0].ID {
		t.Errorf("containers changed: before %v, after %v", before, after)
	}
}

const twoServices = `version: 1
app: itest-two
services:
  web:
    port: 8080
    memory: 64M
  api:
    build: {dockerfile: Dockerfile.api}
    port: %d
    memory: 64M
    health: {timeout: 3s}
`

const apiDockerfile = `FROM busybox:1.37
RUN mkdir /www && echo api > /www/index.html
CMD ["sh", "-c", "echo kajo-api-starting; exec httpd -f -p 9090 -h /www"]
`

func TestFailedHealthCheckKeepsServing(t *testing.T) {
	e := newEnv(t, "health")
	dir := e.app("itest-two", map[string]string{"kajo.yaml": fmt.Sprintf(twoServices, 9090), "Dockerfile.api": apiDockerfile})
	good := e.mustDeploy(dir)
	e.expect("web.itest-two.203-0-113-7.sslip.io", "hello from kajo")
	e.expect("api.itest-two.203-0-113-7.sslip.io", "api")
	before := e.containers("itest-two")

	// The api now claims a port it doesn't listen on.
	if err := os.WriteFile(filepath.Join(dir, "kajo.yaml"), []byte(fmt.Sprintf(twoServices, 9091)), 0o600); err != nil {
		t.Fatal(err)
	}
	op, err := e.deploy(dir)
	if err != nil {
		t.Fatal(err)
	}
	if op.State != api.OpFailed || op.Error == nil || op.Error.Code != api.CodeHealthCheckFailed {
		t.Fatalf("op = %+v, want health_check_failed", op)
	}
	if !strings.Contains(op.Error.Message, "kajo-api-starting") || !strings.Contains(op.Error.Message, "api") {
		t.Errorf("error lacks the container log tail: %s", op.Error.Message)
	}
	if r := e.release(op.ReleaseID); r.State != api.ReleaseFailed {
		t.Errorf("release state = %s, want failed", r.State)
	}
	envRow, err := e.st.Env(t.Context(), "itest-two", "production")
	if err != nil {
		t.Fatal(err)
	}
	if envRow.CurrentReleaseID != good.ReleaseID || envRow.ActiveOpID != good.ID {
		t.Errorf("environment switched: %+v", envRow)
	}
	e.expect("web.itest-two.203-0-113-7.sslip.io", "hello from kajo")
	e.expect("api.itest-two.203-0-113-7.sslip.io", "api")
	after := e.containers("itest-two")
	for _, svc := range []string{"web", "api"} {
		if len(after[svc]) != 1 || after[svc][0].ID != before[svc][0].ID {
			t.Errorf("%s containers: before %v, after %v", svc, before[svc], after[svc])
		}
	}
}

func TestSecondAppCannotTakeDomain(t *testing.T) {
	e := newEnv(t, "domain")
	withDomain := func(app string) string {
		return "version: 1\napp: " + app + "\nservices:\n  web:\n    port: 8080\n    memory: 64M\n    domains: [shared.kajo.test]\n"
	}
	first := e.app("itest-dom-a", map[string]string{"kajo.yaml": withDomain("itest-dom-a")})
	e.mustDeploy(first)
	e.expect("shared.kajo.test", "hello from kajo")

	second := e.app("itest-dom-b", map[string]string{"kajo.yaml": withDomain("itest-dom-b")})
	_, err := e.deploy(second)
	apiErr, ok := errors.AsType[*api.Error](err)
	if !ok || apiErr.Code != api.CodeDomainTaken || !strings.Contains(apiErr.Message, "itest-dom-a") {
		t.Fatalf("err = %v, want domain_taken naming itest-dom-a", err)
	}
	if cs := e.containers("itest-dom-b"); len(cs) != 0 {
		t.Errorf("the rejected app started containers: %v", cs)
	}
}

// TestBuildOOM needs root, to set memory.max on the build slice.
func TestBuildOOM(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to set the build slice's memory.max")
	}
	slice := "kajo-itest-build.slice"
	cg := filepath.Join("/sys/fs/cgroup", slice)
	if err := os.MkdirAll(cg, 0o750); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(cg) })
	if err := os.WriteFile(filepath.Join(cg, "memory.max"), []byte("67108864"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, "oom")
	e.svc = deploy.New(deploy.Config{
		Store: e.st, Runner: e.runner, Docker: e.dk, Caddy: nil, Logger: slog.New(slog.DiscardHandler),
		WorkDir: t.TempDir(), BuildCgroupParent: slice,
	})
	dir := e.app("itest-oom", map[string]string{
		"Dockerfile": "FROM busybox:1.37\nRUN dd if=/dev/zero of=/dev/null bs=256M count=1\n",
	})
	op, err := e.deploy(dir)
	if err != nil {
		t.Fatal(err)
	}
	if op.Error == nil || op.Error.Code != api.CodeBuildOOM {
		t.Fatalf("op = %+v, want build_oom", op)
	}
}

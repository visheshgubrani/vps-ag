// Package deploy owns the deploy flow: accepting an upload, building it,
// starting and health-checking the new containers, switching routes, and
// removing the previous containers (C12–C17, C26).
package deploy

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/caddy"
	"github.com/visheshgubrani/kajo/internal/docker"
	"github.com/visheshgubrani/kajo/internal/ops"
	"github.com/visheshgubrani/kajo/internal/store"
)

// DefaultMaxUpload is the upload limit unless configured (C17).
const DefaultMaxUpload = 500 << 20

// Environment is the only environment P01 deploys to.
const Environment = "production"

// tailLines is how many build or container log lines a failure reports (C13).
const tailLines = 50

// stopGrace lets a previous container finish in-flight requests.
const stopGrace = 10 * time.Second

// Config holds the deployer's dependencies.
type Config struct {
	Store  *store.Store
	Runner *ops.Runner
	Docker *docker.Client
	Caddy  *caddy.Manager
	Logger *slog.Logger
	// WorkDir holds unpacked uploads while they build.
	WorkDir string
	// MaxUpload is the largest accepted upload in bytes; 0 means DefaultMaxUpload.
	MaxUpload int64
	// BuildCgroupParent and CgroupRoot override the build slice, for tests.
	BuildCgroupParent string
	CgroupRoot        string
}

// Service accepts and runs deploys.
type Service struct {
	cfg    Config
	health *healthChecker
}

// New returns a deploy service.
func New(cfg Config) *Service {
	if cfg.MaxUpload == 0 {
		cfg.MaxUpload = DefaultMaxUpload
	}
	return &Service{cfg: cfg, health: newHealthChecker()}
}

// MaxUpload is the configured upload limit in bytes.
func (s *Service) MaxUpload() int64 { return s.cfg.MaxUpload }

// Request is one deploy as the API receives it.
type Request struct {
	App, Env string
	Manifest []byte
	GitSHA   string
	// PublicIP is the address the CLI reached the server at, or its
	// --public-ip; the server's own setting wins.
	PublicIP string
	Source   io.Reader // gzipped tar of the app directory
	Actor    api.Actor
}

var gitSHARe = regexp.MustCompile(`^[0-9a-f]{0,64}$`)

// Accept validates a deploy, unpacks its upload and starts its operation.
// Every rejection happens before any build, and leaves nothing behind.
func (s *Service) Accept(ctx context.Context, req Request) (string, error) {
	if req.Env != Environment {
		return "", api.Errorf(api.CodeEnvUnsupported, "environment %q is not supported yet; only %s is", req.Env, Environment)
	}
	m, err := api.ParseManifest(req.Manifest)
	if err != nil {
		return "", err
	}
	if m.App != req.App {
		return "", api.Errorf(api.CodeManifestInvalid, "kajo.yaml names app %q, but the request is for %q", m.App, req.App)
	}
	if !gitSHARe.MatchString(req.GitSHA) {
		return "", api.Errorf(api.CodeManifestInvalid, "git SHA %q is not a hex commit ID", req.GitSHA)
	}
	publicIP := req.PublicIP
	if srv, err := s.cfg.Store.Server(ctx); err == nil && srv.PublicIP != "" {
		publicIP = srv.PublicIP
	}
	if err := resolveHosts(&m, publicIP); err != nil {
		return "", err
	}
	if err := s.checkHosts(ctx, m); err != nil {
		return "", err
	}
	dir, err := s.unpack(req.Source)
	if err != nil {
		return "", err
	}
	if err := checkBuildFiles(dir, m); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	d := &run{s: s, m: m, req: req, dir: dir}
	op, err := s.cfg.Runner.Start(ctx, store.NewOp{Kind: api.OpDeploy, App: req.App, Env: req.Env, Actor: req.Actor, CreateEnv: true}, d.run)
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return op.ID, nil
}

func (s *Service) checkHosts(ctx context.Context, m api.Manifest) error {
	owner, err := s.cfg.Store.HostTaken(ctx, m.App, Environment, allHosts(m))
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return domainTaken(owner)
}

func domainTaken(o store.HostOwner) *api.Error {
	return api.Errorf(api.CodeDomainTaken, "%s is already routed to %s/%s", o.Host, o.App, o.Env).
		WithHint("remove the domain from the other app first, or pick another domain")
}

func (s *Service) unpack(src io.Reader) (string, error) {
	if err := os.MkdirAll(s.cfg.WorkDir, 0o700); err != nil {
		return "", fmt.Errorf("create work dir: %w", err)
	}
	dir, err := os.MkdirTemp(s.cfg.WorkDir, "upload-")
	if err != nil {
		return "", fmt.Errorf("create upload dir: %w", err)
	}
	if err := extract(src, dir, s.cfg.MaxUpload); err != nil {
		_ = os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// checkBuildFiles makes sure each service's Dockerfile is in the upload.
func checkBuildFiles(dir string, m api.Manifest) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open upload: %w", err)
	}
	defer root.Close()
	for _, name := range m.ServiceNames() {
		b := m.Services[name].Build
		p := filepath.Join(b.Context, b.Dockerfile)
		if st, err := root.Stat(p); err != nil || !st.Mode().IsRegular() {
			return api.Errorf(api.CodeManifestInvalid, "services.%s.build: %s is not in the upload", name, filepath.ToSlash(p)).
				WithHint("dockerfile is relative to context; check .gitignore and .dockerignore")
		}
	}
	return nil
}

// run is one deploy in progress.
type run struct {
	s   *Service
	m   api.Manifest
	req Request
	dir string

	network    string
	release    store.Release
	containers map[string]string // service → container ID
}

func (d *run) run(ctx context.Context, op *ops.Op) error {
	defer func() { _ = os.RemoveAll(d.dir) }()
	cfg := d.s.cfg
	op.Step(ctx, "prepare network")
	env, err := cfg.Store.Env(ctx, op.App, op.Env)
	if err != nil {
		return err
	}
	spec, err := ops.NetworkSpec(env)
	if err != nil {
		return err
	}
	if err := cfg.Docker.EnsureNetwork(ctx, spec); err != nil {
		return err
	}
	d.network = spec.Name
	if err := cfg.Caddy.Ensure(ctx, []string{spec.Name}); err != nil {
		return err
	}

	images, err := d.build(ctx, op)
	if err != nil {
		return err
	}
	config, err := json.Marshal(d.m, json.Deterministic(true))
	if err != nil {
		return fmt.Errorf("encode release config: %w", err)
	}
	d.release, err = cfg.Store.InsertRelease(ctx, store.NewRelease{
		EnvID: op.EnvID, OpID: op.ID, Images: images, Config: string(config), ConfigSchema: api.ManifestSchema,
		GitSHA: d.req.GitSHA, Source: "upload", Actor: op.Actor,
	})
	if err != nil {
		return err
	}
	op.Logf("recorded release %d", d.release.Seq)

	if err := d.startAndCheck(ctx, op, images); err != nil {
		d.failRelease(ctx)
		d.removeNew(ctx, op)
		return err
	}
	op.Step(ctx, "switch routes")
	if err := d.switchRoutes(ctx, op); err != nil {
		return err
	}
	op.Step(ctx, "remove previous containers")
	d.removePrevious(ctx, op)

	var urls []string
	for _, h := range allHosts(d.m) {
		urls = append(urls, "https://"+h)
	}
	for _, u := range urls {
		op.Logf("serving %s", u)
	}
	return op.SetResult(ctx, api.OpResult{URLs: urls})
}

func (d *run) failRelease(ctx context.Context) {
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := d.s.cfg.Store.FailRelease(fctx, d.release.ID); err != nil {
		d.s.cfg.Logger.Error("mark release failed", "release_id", d.release.ID, "err", err)
	}
}

func (d *run) build(ctx context.Context, op *ops.Op) (map[string]string, error) {
	images := map[string]string{}
	for _, name := range d.m.ServiceNames() {
		op.Step(ctx, "build "+name)
		svc := d.m.Services[name]
		t := newTail(tailLines)
		id, err := d.s.cfg.Docker.Build(ctx, docker.BuildSpec{
			Dir:        filepath.Join(d.dir, filepath.FromSlash(svc.Build.Context)),
			Dockerfile: svc.Build.Dockerfile,
			Tag:        "kajo/" + op.App + "-" + op.Env + "-" + name + ":" + generation(op.ID),
			Labels: map[string]string{
				docker.LabelManaged: "true", docker.LabelApp: op.App, docker.LabelEnv: op.Env,
				docker.LabelService: name, docker.LabelOp: op.ID,
			},
			CgroupParent: d.s.cfg.BuildCgroupParent,
			CgroupRoot:   d.s.cfg.CgroupRoot,
		}, func(line string) {
			t.add(line)
			op.Logf("%s", line)
		})
		if be, ok := errors.AsType[*docker.BuildError](err); ok {
			if be.OOM {
				return nil, api.Errorf(api.CodeBuildOOM, "building %s ran out of memory under the build cap; last %d lines:\n%s",
					name, tailLines, t.String()).
					WithHint("make the build use less memory, add swap (kajo server add --swap), or use a larger server")
			}
			return nil, api.Errorf(api.CodeBuildFailed, "building %s failed; last %d lines:\n%s", name, tailLines, t.String()).
				WithHint("fix the Dockerfile or build, then deploy again; the previous version keeps serving")
		}
		if err != nil {
			return nil, err
		}
		images[name] = id
		op.Logf("built %s: %s", name, id)
	}
	return images, nil
}

// generation is the short form of an operation ID used in names.
func generation(opID string) string {
	hex := strings.ReplaceAll(opID, "-", "")
	return hex[len(hex)-12:]
}

func (d *run) startAndCheck(ctx context.Context, op *ops.Op, images map[string]string) error {
	op.Step(ctx, "start containers")
	d.containers = map[string]string{}
	for _, name := range d.m.ServiceNames() {
		svc := d.m.Services[name]
		id, err := d.s.cfg.Docker.RunContainer(ctx, docker.ContainerSpec{
			Name:  "kajo-" + op.App + "-" + op.Env + "-" + name + "-" + generation(op.ID),
			Image: images[name],
			Env:   []string{fmt.Sprintf("PORT=%d", svc.Port)},
			Labels: map[string]string{
				docker.LabelRole: string(docker.RoleApp), docker.LabelApp: op.App, docker.LabelEnv: op.Env,
				docker.LabelService: name, docker.LabelRelease: d.release.ID, docker.LabelOp: op.ID,
			},
			Network:     d.network,
			Aliases:     []string{docker.UpstreamAlias(op.ID, name), name},
			MemoryBytes: svc.MemoryBytes,
			Restart:     true,
		})
		if err != nil {
			return err
		}
		d.containers[name] = id
		op.Logf("started %s (%d MB)", name, svc.MemoryBytes>>20)
	}

	op.Step(ctx, "health check")
	var wg sync.WaitGroup
	errs := make([]error, len(d.containers))
	for i, name := range d.m.ServiceNames() {
		wg.Go(func() { errs[i] = d.checkService(ctx, op, name) })
	}
	wg.Wait()
	// Report the first failing service in name order.
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (d *run) checkService(ctx context.Context, op *ops.Op, name string) error {
	svc := d.m.Services[name]
	id := d.containers[name]
	timeout := time.Duration(svc.Health.TimeoutSeconds) * time.Second
	err := d.s.health.wait(ctx, d.s.cfg.Docker, id, d.network, svc.Port, svc.Health.Path, timeout)
	if err == nil {
		op.Logf("%s is healthy", name)
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	lines, lerr := d.s.cfg.Docker.LogTail(context.WithoutCancel(ctx), id, tailLines)
	if lerr != nil {
		lines = []string{"(container log unavailable: " + lerr.Error() + ")"}
	}
	return api.Errorf(api.CodeHealthCheckFailed, "%s failed its health check (GET %s on port %d): %v; last %d log lines:\n%s",
		name, svc.Health.Path, svc.Port, err, tailLines, strings.Join(lines, "\n")).
		WithHint("check that the service listens on the port in kajo.yaml and answers its health path with 2xx or 3xx; the previous version keeps serving")
}

// switchRoutes switches the release, its runtime generation and its routes
// in one transaction, then loads Caddy, all under the routing lock (D017).
func (d *run) switchRoutes(ctx context.Context, op *ops.Op) error {
	var routes []store.Route
	for _, name := range d.m.ServiceNames() {
		svc := d.m.Services[name]
		for _, h := range svc.Hosts {
			routes = append(routes, store.Route{Host: h.Name, Service: name, Kind: h.Kind, Port: svc.Port})
		}
	}
	st := d.s.cfg.Store
	switched := false
	err := d.s.cfg.Caddy.Sync(ctx, func(ctx context.Context) ([]caddy.Route, error) {
		if err := st.SwitchRelease(ctx, op.EnvID, d.release.ID, op.ID, routes); err != nil {
			return nil, err
		}
		switched = true
		return ops.ServingRoutes(ctx, st)
	})
	if taken, ok := errors.AsType[*store.DomainTakenError](err); ok {
		d.failRelease(ctx)
		return domainTaken(taken.HostOwner)
	}
	if err != nil && !switched {
		d.failRelease(ctx)
	}
	// After a committed switch whose Caddy load failed, the database holds
	// the new routes; the next boot loads them (D023).
	return err
}

// removeNew removes the containers this deploy started, before the failure
// is recorded (C13). The runner's cleanup after a failed operation is the
// backstop for anything left.
func (d *run) removeNew(ctx context.Context, op *ops.Op) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	for _, name := range d.m.ServiceNames() {
		id, ok := d.containers[name]
		if !ok {
			continue
		}
		if err := d.s.cfg.Docker.RemoveContainer(rctx, id); err != nil {
			op.Logf("warning: remove new %s container: %v", name, err)
		}
	}
}

// removePrevious removes the environment's containers from earlier
// generations. A failure is logged, not fatal: the new version already
// serves, and boot recovery removes leftovers.
func (d *run) removePrevious(ctx context.Context, op *ops.Op) {
	cs, err := d.s.cfg.Docker.ListManaged(ctx, docker.RoleApp)
	if err != nil {
		op.Logf("warning: list previous containers: %v", err)
		return
	}
	for _, c := range cs {
		if c.Labels[docker.LabelApp] != op.App || c.Labels[docker.LabelEnv] != op.Env || c.Labels[docker.LabelOp] == op.ID {
			continue
		}
		if err := d.s.cfg.Docker.StopAndRemove(ctx, c.ID, stopGrace); err != nil {
			op.Logf("warning: remove %s: %v", c.Name, err)
			continue
		}
		op.Logf("removed %s", c.Name)
	}
}

// tail keeps the last n lines written to it.
type tail struct {
	n     int
	lines []string
}

func newTail(n int) *tail { return &tail{n: n} }

func (t *tail) add(line string) {
	t.lines = append(t.lines, line)
	if len(t.lines) > t.n {
		t.lines = t.lines[len(t.lines)-t.n:]
	}
}

func (t *tail) String() string { return strings.Join(t.lines, "\n") }

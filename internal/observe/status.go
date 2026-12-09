// Package observe owns what users see of running apps: status rows and
// container logs.
package observe

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/caddy"
	"github.com/visheshgubrani/kajo/internal/deploy"
	"github.com/visheshgubrani/kajo/internal/docker"
	"github.com/visheshgubrani/kajo/internal/store"
)

// probeTimeout bounds each live health probe, so status stays under 1 s.
const probeTimeout = 800 * time.Millisecond

// Config holds the observer's dependencies.
type Config struct {
	Store  *store.Store
	Docker *docker.Client
	Caddy  *caddy.Manager
	Logger *slog.Logger
}

// Service answers status and logs requests.
type Service struct {
	cfg   Config
	probe *http.Client
	// readLogs reads one container's log; tests replace it.
	readLogs func(ctx context.Context, id string, opt docker.LogOptions, fn func(docker.LogLine) error) error
}

// New returns an observer.
func New(cfg Config) *Service {
	s := &Service{cfg: cfg, probe: deploy.NewProbeClient(probeTimeout)}
	if cfg.Docker != nil {
		s.readLogs = cfg.Docker.Logs
	}
	return s
}

// Status returns every app environment with its services, probed live.
func (s *Service) Status(ctx context.Context) (api.AppsStatus, error) {
	envs, err := s.cfg.Store.Environments(ctx)
	if err != nil {
		return api.AppsStatus{}, err
	}
	cs, err := s.cfg.Docker.ListManaged(ctx, docker.RoleApp)
	if err != nil {
		return api.AppsStatus{}, err
	}
	out := api.AppsStatus{Apps: make([]api.AppStatus, len(envs))}
	errs := make([]error, len(envs))
	var wg sync.WaitGroup
	for i, e := range envs {
		wg.Go(func() { out.Apps[i], errs[i] = s.envStatus(ctx, e, cs) })
	}
	wg.Wait()
	return out, errors.Join(errs...)
}

func (s *Service) envStatus(ctx context.Context, e store.Environment, cs []docker.Container) (api.AppStatus, error) {
	st := api.AppStatus{App: e.App, Env: e.Name, Services: []api.ServiceStatus{}}
	last, err := s.cfg.Store.LastOp(ctx, e.ID, api.OpDeploy)
	switch {
	case err == nil:
		st.LastDeploy = &api.DeployInfo{OpID: last.ID, State: last.State, StartedAt: last.StartedAt, FinishedAt: last.FinishedAt}
		if last.ErrorCode != "" {
			st.LastDeploy.Error = &api.Error{Code: last.ErrorCode, Message: last.ErrorMessage}
		}
	case !errors.Is(err, store.ErrNotFound):
		return st, err
	}
	if e.CurrentReleaseID == "" {
		return st, nil
	}
	rel, err := s.cfg.Store.Release(ctx, e.CurrentReleaseID)
	if err != nil {
		return st, err
	}
	st.Release = &api.ReleaseInfo{ID: rel.ID, Seq: rel.Seq, GitSHA: rel.GitSHA, CreatedAt: rel.CreatedAt}
	var m api.Manifest
	if err := json.Unmarshal([]byte(rel.Config), &m); err != nil {
		return st, fmt.Errorf("decode config of release %s: %w", rel.ID, err)
	}
	names := m.ServiceNames()
	st.Services = make([]api.ServiceStatus, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() {
			st.Services[i] = s.serviceStatus(ctx, e, name, m.Services[name], rel.Images[name], cs)
		})
	}
	wg.Wait()
	return st, nil
}

func (s *Service) serviceStatus(ctx context.Context, e store.Environment, name string, svc api.Service, image string, cs []docker.Container) api.ServiceStatus {
	out := api.ServiceStatus{Name: name, Image: image, URLs: make([]api.URLStatus, len(svc.Hosts))}
	var wg sync.WaitGroup
	for i, h := range svc.Hosts {
		wg.Go(func() {
			out.URLs[i] = api.URLStatus{URL: "https://" + h.Name, Cert: s.cfg.Caddy.Certificate(ctx, h.Name)}
		})
	}
	out.State, out.Health, out.HealthDetail = s.health(ctx, e, name, svc, cs)
	wg.Wait()
	return out
}

// health returns the container's state and a live probe of its health path.
func (s *Service) health(ctx context.Context, e store.Environment, name string, svc api.Service, cs []docker.Container) (state, health, detail string) {
	c, ok := serving(cs, e, name)
	if !ok {
		return api.StateMissing, api.HealthUnhealthy, "the service's container is gone"
	}
	if c.State != api.StateRunning {
		return c.State, api.HealthUnhealthy, "the container is " + c.State
	}
	info, found, err := s.cfg.Docker.InspectContainer(ctx, c.ID)
	if err != nil || !found {
		return c.State, api.HealthUnknown, "cannot inspect the container"
	}
	ip, ok := info.IPs[docker.NetworkName(e.App, e.Name)]
	if !ok || !ip.IsValid() {
		return c.State, api.HealthUnknown, "the container has no address on its app network"
	}
	if err := deploy.Probe(ctx, s.probe, net.JoinHostPort(ip.String(), strconv.Itoa(svc.Port)), svc.Health.Path); err != nil {
		return c.State, api.HealthUnhealthy, "GET " + svc.Health.Path + ": " + err.Error()
	}
	return c.State, api.HealthHealthy, ""
}

// serving finds the service's container of the environment's runtime generation.
func serving(cs []docker.Container, e store.Environment, service string) (docker.Container, bool) {
	for _, c := range cs {
		l := c.Labels
		if l[docker.LabelApp] == e.App && l[docker.LabelEnv] == e.Name && l[docker.LabelService] == service && l[docker.LabelOp] == e.ActiveOpID {
			return c, true
		}
	}
	return docker.Container{}, false
}

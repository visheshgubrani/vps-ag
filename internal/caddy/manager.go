package caddy

import (
	"bytes"
	"context"
	"crypto/x509"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/visheshgubrani/kajo/internal/docker"
)

// Image is the Caddy image each kajo release pins (D015).
const Image = "caddy:2.11.9-alpine@sha256:003a97808e781aa9f7e75cc2f43d34d461099031faf5e20faefb9f61126836f0"

// Defaults for the production Caddy container.
const (
	ContainerName = "kajo-caddy"
	SocketName    = "admin.sock"
	socketMount   = "/run/kajo-admin"
	oomScoreAdj   = -500 // protected, so the kernel kills an app first (C19)
)

// Config describes the Caddy container and its admin socket.
type Config struct {
	Docker *docker.Client
	Logger *slog.Logger
	// SocketDir is the host directory bind-mounted into Caddy; the admin
	// socket is created inside it (C25).
	SocketDir string
	// SocketMode is the admin socket's file mode, such as "0600".
	SocketMode string
	// Optional overrides; tests set them so they never touch production names.
	Name, Image, DataVolume, ConfigVolume string
	Publish                               []docker.Publish
	InternalIssuer                        bool
	// HTTPSAddr is where the daemon reaches Caddy's HTTPS port to inspect
	// certificates; it defaults to DefaultHTTPSAddr.
	HTTPSAddr string
	// Roots verifies served certificates; nil means the system roots.
	Roots *x509.CertPool
}

// Manager owns the Caddy container and is the one routing owner: every
// config load goes through Sync, which holds the routing lock (D017).
type Manager struct {
	cfg    Config
	client *http.Client
	mu     sync.Mutex // the routing lock; taken after an environment lock
	// ensureMu serializes Ensure, so concurrent deploys never race to
	// create the container.
	ensureMu sync.Mutex
}

// New returns a Manager with defaults filled in.
func New(cfg Config) *Manager {
	if cfg.Name == "" {
		cfg.Name = ContainerName
	}
	if cfg.Image == "" {
		cfg.Image = Image
	}
	if cfg.DataVolume == "" {
		cfg.DataVolume = cfg.Name + "-data"
	}
	if cfg.ConfigVolume == "" {
		cfg.ConfigVolume = cfg.Name + "-config"
	}
	if cfg.Publish == nil {
		cfg.Publish = []docker.Publish{{HostPort: 80, ContainerPort: 80}, {HostPort: 443, ContainerPort: 443}}
	}
	if cfg.HTTPSAddr == "" {
		cfg.HTTPSAddr = DefaultHTTPSAddr
	}
	if cfg.SocketMode == "" {
		cfg.SocketMode = "0600"
	}
	sock := filepath.Join(cfg.SocketDir, SocketName)
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}
	return &Manager{cfg: cfg, client: &http.Client{Transport: tr, Timeout: 30 * time.Second}}
}

func (m *Manager) adminListen() string {
	return "unix/" + socketMount + "/" + SocketName + "|" + m.cfg.SocketMode
}

// Ensure starts the Caddy container if it isn't running, attaches it to
// each network, and waits for the admin API. It never restarts a running
// Caddy, so traffic keeps flowing across daemon restarts (C23).
func (m *Manager) Ensure(ctx context.Context, networks []string) error {
	m.ensureMu.Lock()
	defer m.ensureMu.Unlock()
	d := m.cfg.Docker
	info, found, err := d.InspectContainer(ctx, m.cfg.Name)
	if err != nil {
		return err
	}
	switch {
	case !found:
		if err := d.EnsureImage(ctx, m.cfg.Image); err != nil {
			return err
		}
		_, err := d.RunContainer(ctx, docker.ContainerSpec{
			Name:        m.cfg.Name,
			Image:       m.cfg.Image,
			Cmd:         []string{"caddy", "run", "--resume"},
			Env:         []string{"CADDY_ADMIN=" + m.adminListen()},
			Labels:      map[string]string{docker.LabelRole: string(docker.RoleCaddy)},
			OOMScoreAdj: oomScoreAdj,
			Restart:     true,
			Publish:     m.cfg.Publish,
			Mounts: []docker.Mount{
				{Volume: m.cfg.DataVolume, Target: "/data"},
				{Volume: m.cfg.ConfigVolume, Target: "/config"},
				{Bind: m.cfg.SocketDir, Target: socketMount},
			},
		})
		if err != nil {
			return fmt.Errorf("start caddy: %w", err)
		}
		m.cfg.Logger.Info("caddy started", "container", m.cfg.Name)
	case !info.Running:
		if err := d.StartContainer(ctx, m.cfg.Name); err != nil {
			return fmt.Errorf("start caddy: %w", err)
		}
		m.cfg.Logger.Info("caddy restarted", "container", m.cfg.Name)
	}
	for _, n := range networks {
		if err := d.ConnectNetwork(ctx, n, m.cfg.Name); err != nil {
			return err
		}
	}
	return m.waitReady(ctx)
}

// Connect attaches Caddy to one more app network.
func (m *Manager) Connect(ctx context.Context, network string) error {
	return m.cfg.Docker.ConnectNetwork(ctx, network, m.cfg.Name)
}

func (m *Manager) waitReady(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/config/", nil)
		if err != nil {
			return err
		}
		resp, err := m.client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("caddy admin API not ready: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Sync takes the routing lock, reads the routes to serve, and loads them
// into Caddy as one atomic config swap. read runs under the lock, so a
// caller that switches routes in its database transaction inside read
// never has its config overwritten by an older one.
func (m *Manager) Sync(ctx context.Context, read func(context.Context) ([]Route, error)) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	routes, err := read(ctx)
	if err != nil {
		return err
	}
	body, err := Render(routes, RenderOptions{AdminListen: m.adminListen(), InternalIssuer: m.cfg.InternalIssuer})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/load", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		return fmt.Errorf("load caddy config: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("load caddy config: %s: %s", resp.Status, bytes.TrimSpace(msg))
	}
	m.cfg.Logger.Info("caddy config loaded", "routes", len(routes))
	return nil
}

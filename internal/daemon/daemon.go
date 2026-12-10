// Package daemon owns the server-side process: its HTTP API, TLS, token auth, rate limiting, SSE and wiring.
package daemon

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/caddy"
	"github.com/visheshgubrani/kajo/internal/deploy"
	"github.com/visheshgubrani/kajo/internal/docker"
	"github.com/visheshgubrani/kajo/internal/install"
	"github.com/visheshgubrani/kajo/internal/observe"
	"github.com/visheshgubrani/kajo/internal/ops"
	"github.com/visheshgubrani/kajo/internal/store"
)

// Main runs the daemon with settings from the environment until ctx ends.
func Main(ctx context.Context) error {
	cfg, err := LoadConfig()
	if err != nil {
		return err
	}
	return Run(ctx, cfg)
}

// Run runs the daemon until ctx ends. App containers and Caddy are left
// running when it stops.
func Run(ctx context.Context, cfg Config) error {
	log := slog.New(slog.NewJSONHandler(cfg.LogOutput, nil))
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}
	st, err := store.Open(ctx, store.Options{Path: cfg.dbPath(), SnapshotDir: cfg.snapshotsDir()})
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	srvRow, err := st.Server(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return errors.New("this server is not installed: run `kajo server install` first")
	}
	if err != nil {
		return err
	}
	port := cmp.Or(cfg.Port, srvRow.APIPort)

	cert, err := tls.LoadX509KeyPair(filepath.Join(cfg.tlsDir(), install.CertFile), filepath.Join(cfg.tlsDir(), install.KeyFile))
	if err != nil {
		return fmt.Errorf("load api cert (run `kajo server install` first): %w", err)
	}
	dk, err := docker.New(cfg.DockerHost)
	if err != nil {
		return err
	}
	defer func() { _ = dk.Close() }()

	runner := ops.New(ops.Config{Store: st, Docker: dk, LogDir: cfg.opsDir(), Logger: log})
	if err := runner.Recover(ctx); err != nil {
		return fmt.Errorf("boot recovery: %w", err)
	}
	// Caddy keeps serving its last config if this fails; the API still
	// starts so the failure can be inspected, and the next boot retries.
	proxy := caddy.New(caddy.Config{Docker: dk, Logger: log, SocketDir: cfg.CaddySocketDir})
	if err := ops.RestoreRouting(ctx, st, dk, proxy); err != nil {
		log.Error("restore routing", "err", err)
	}
	// Uploads left by a deploy the previous daemon was running are stale.
	_ = os.RemoveAll(cfg.buildsDir())
	deploys := deploy.New(deploy.Config{
		Store: st, Runner: runner, Docker: dk, Caddy: proxy, Logger: log,
		WorkDir: cfg.buildsDir(), MaxUpload: cfg.MaxUploadBytes,
	})
	obs := observe.New(observe.Config{Store: st, Docker: dk, Caddy: proxy, Logger: log})
	apiServer := NewServer(ServerConfig{Store: st, Runner: runner, Deploys: deploys, Observe: obs, Logger: log, StateDir: cfg.StateDir})

	listen := ":" + strconv.Itoa(port)
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", listen)
	if err != nil {
		return fmt.Errorf("listen %s: %w", listen, err)
	}
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	srv := &http.Server{
		// Requests end with the daemon, so open event streams don't hold up shutdown.
		BaseContext:       func(net.Listener) context.Context { return runCtx },
		Handler:           apiServer.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13},
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}

	var wg sync.WaitGroup
	wg.Go(func() { runner.Serve(runCtx) })
	serveErr := make(chan error, 1)
	wg.Go(func() { serveErr <- srv.ServeTLS(ln, "", "") })
	log.Info("daemon started", "listen", ln.Addr().String(), "version", api.Version())

	select {
	case <-ctx.Done():
	case err = <-serveErr:
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	stop()
	_ = srv.Shutdown(shutdownCtx)
	wg.Wait()
	log.Info("daemon stopped")
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve api: %w", err)
	}
	return nil
}

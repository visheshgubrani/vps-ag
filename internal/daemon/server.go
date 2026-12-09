package daemon

import (
	"errors"
	"log/slog"
	"net/http"
	"runtime"
	"time"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/deploy"
	"github.com/visheshgubrani/kajo/internal/observe"
	"github.com/visheshgubrani/kajo/internal/ops"
	"github.com/visheshgubrani/kajo/internal/store"
)

// Server is the daemon's HTTP API.
type Server struct {
	store    *store.Store
	runner   *ops.Runner
	deploys  *deploy.Service
	observe  *observe.Service
	log      *slog.Logger
	limiter  *failureLimiter
	now      func() time.Time
	stateDir string
}

// ServerConfig holds the API server's dependencies.
type ServerConfig struct {
	Store    *store.Store
	Runner   *ops.Runner
	Deploys  *deploy.Service
	Observe  *observe.Service
	Logger   *slog.Logger
	Now      func() time.Time
	StateDir string
}

// NewServer returns the API server.
func NewServer(cfg ServerConfig) *Server {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &Server{
		store: cfg.Store, runner: cfg.Runner, deploys: cfg.Deploys, observe: cfg.Observe, log: cfg.Logger, now: cfg.Now, stateDir: cfg.StateDir,
		limiter: newFailureLimiter(maxTrackedPeers),
	}
}

// Handler returns the routed, authenticated API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/server", s.serverInfo)
	mux.HandleFunc("POST /v1/apps/{app}/envs/{env}/deploys", s.deployCreate)
	mux.HandleFunc("GET /v1/apps", s.appsStatus)
	mux.HandleFunc("GET /v1/apps/{app}/envs/{env}/logs", s.appLogs)
	mux.HandleFunc("GET /v1/ops/{id}", s.opGet)
	mux.HandleFunc("GET /v1/ops/{id}/events", s.opEvents)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, s.log, api.Errorf(api.CodeNotFound, "no route %s %s", r.Method, r.URL.Path))
	})
	return s.authenticate(mux)
}

func (s *Server) serverInfo(w http.ResponseWriter, r *http.Request) {
	srv, err := s.store.Server(r.Context())
	if errors.Is(err, store.ErrNotFound) {
		err = api.Errorf(api.CodeNotFound, "server is not installed")
	}
	if err != nil {
		writeError(w, r, s.log, err)
		return
	}
	total, free := diskBytes(s.stateDir)
	writeJSON(w, http.StatusOK, api.ServerInfo{
		ID: srv.ID, Name: srv.Name, Version: api.Version(),
		OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU(),
		MemoryBytes: memoryBytes(), DiskTotalBytes: total, DiskFreeBytes: free,
	})
}

func (s *Server) opGet(w http.ResponseWriter, r *http.Request) {
	op, err := s.runner.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, r, s.log, err)
		return
	}
	writeJSON(w, http.StatusOK, op)
}

// opEvents streams the operation's log as SSE and ends with its final state.
func (s *Server) opEvents(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.runner.Get(r.Context(), id); err != nil {
		writeError(w, r, s.log, err)
		return
	}
	events := newSSE(w)
	final, err := s.runner.Follow(r.Context(), id, func(l api.LogLine) error {
		return events.send(api.EventLog, l)
	})
	if err != nil {
		if r.Context().Err() == nil {
			s.log.Warn("stream operation events", "op_id", id, "err", err)
		}
		return
	}
	_ = events.send(api.EventEnd, final)
}

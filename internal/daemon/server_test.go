package daemon_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json/v2"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/daemon"
	"github.com/visheshgubrani/kajo/internal/deploy"
	"github.com/visheshgubrani/kajo/internal/docker"
	"github.com/visheshgubrani/kajo/internal/install"
	"github.com/visheshgubrani/kajo/internal/ops"
	"github.com/visheshgubrani/kajo/internal/secret"
	"github.com/visheshgubrani/kajo/internal/store"
)

type noDocker struct{}

func (noDocker) ListManaged(context.Context, docker.Role) ([]docker.Container, error) {
	return nil, nil
}

func (noDocker) RemoveContainer(context.Context, string) error { return nil }

// syncBuffer is a log sink safe for concurrent handlers.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type env struct {
	url    string
	client *http.Client
	token  secret.Value
	runner *ops.Runner
	logs   *syncBuffer
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	ctx := t.Context()
	st, err := store.Open(ctx, store.Options{Path: filepath.Join(dir, "state.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.EnsureServer(ctx, "box"); err != nil {
		t.Fatal(err)
	}
	tok, err := install.IssueOwnerToken(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := install.EnsureCert(filepath.Join(dir, "tls"), time.Now()); err != nil {
		t.Fatal(err)
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, "tls", install.CertFile), filepath.Join(dir, "tls", install.KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	runner := ops.New(ops.Config{Store: st, Docker: noDocker{}, LogDir: filepath.Join(dir, "ops"), Logger: log})
	runCtx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() { runner.Serve(runCtx) })
	t.Cleanup(func() { cancel(); wg.Wait() })

	deploys := deploy.New(deploy.Config{Store: st, Runner: runner, Logger: log, WorkDir: filepath.Join(dir, "builds"), MaxUpload: 1 << 20})
	srv := daemon.NewServer(daemon.ServerConfig{Store: st, Runner: runner, Deploys: deploys, Logger: log, StateDir: dir})
	ts := httptest.NewUnstartedServer(srv.Handler())
	ts.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	ts.StartTLS()
	t.Cleanup(ts.Close)
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test client; pinning is tested in internal/cli
	}}
	return &env{url: ts.URL, client: client, token: tok, runner: runner, logs: logs}
}

func (e *env) get(t *testing.T, path, token string) (status int, header http.Header, body []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.url+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err = io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, body
}

func apiError(t *testing.T, body []byte) api.Error {
	t.Helper()
	var e api.Error
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatalf("not an API error: %s", body)
	}
	return e
}

func TestServerInfoWithValidToken(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	status, _, body := e.get(t, "/v1/server", e.token.Reveal())
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, body)
	}
	var info api.ServerInfo
	if err := json.Unmarshal(body, &info, json.RejectUnknownMembers(true)); err != nil {
		t.Fatal(err)
	}
	if info.ID == "" || info.Name != "box" || info.Version == "" || info.CPUs == 0 {
		t.Errorf("info = %+v", info)
	}
}

func TestBadTokenThenLockout(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	const bad = "kajo_0000000000000000000000000000000000000000000000000000000000badbad"
	status, _, body := e.get(t, "/v1/server", "")
	if status != http.StatusUnauthorized || apiError(t, body).Code != api.CodeUnauthorized {
		t.Fatalf("no token: %d %s", status, body)
	}
	for i := 2; i <= 10; i++ {
		status, _, body := e.get(t, "/v1/server", bad)
		if status != http.StatusUnauthorized {
			t.Fatalf("failure %d: status %d %s", i, status, body)
		}
	}
	status, header, body := e.get(t, "/v1/server", e.token.Reveal())
	if status != http.StatusTooManyRequests || apiError(t, body).Code != api.CodeRateLimited {
		t.Fatalf("11th request: %d %s, want 429 even with a valid token", status, body)
	}
	if header.Get("Retry-After") == "" {
		t.Error("429 without Retry-After")
	}
	if logs := e.logs.String(); strings.Contains(logs, bad) || strings.Contains(logs, e.token.Reveal()) {
		t.Errorf("a token reached the log:\n%s", logs)
	}
}

func TestUnknownOpAndRoute(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, path := range []string{"/v1/ops/nope", "/v1/nothing"} {
		status, _, body := e.get(t, path, e.token.Reveal())
		if status != http.StatusNotFound || apiError(t, body).Code != api.CodeNotFound {
			t.Errorf("%s: %d %s", path, status, body)
		}
	}
}

func TestOpEventsStreamUntilEnd(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	proceed := make(chan struct{})
	op, err := e.runner.Start(t.Context(), store.NewOp{Kind: api.OpDeploy, App: "shop", Env: "production", CreateEnv: true},
		func(ctx context.Context, op *ops.Op) error {
			op.Step(ctx, "build")
			<-proceed
			op.Logf("late line")
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.url+"/v1/ops/"+op.ID+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+e.token.Reveal())
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	close(proceed)

	var events []string
	var final api.Operation
	sc := bufio.NewScanner(resp.Body)
	event := ""
	for sc.Scan() {
		line := sc.Text()
		if name, ok := strings.CutPrefix(line, "event: "); ok {
			event = name
			continue
		}
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		switch event {
		case api.EventLog:
			var l api.LogLine
			if err := json.Unmarshal([]byte(data), &l); err != nil {
				t.Fatal(err)
			}
			events = append(events, l.Line)
		case api.EventEnd:
			if err := json.Unmarshal([]byte(data), &final); err != nil {
				t.Fatal(err)
			}
		}
	}
	if strings.Join(events, "|") != "==> build|late line" {
		t.Errorf("log events = %q", events)
	}
	if final.ID != op.ID || final.State != api.OpSucceeded {
		t.Errorf("final = %+v", final)
	}
}

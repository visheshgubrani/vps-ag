package cli_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/cli"
)

func fakeObserveDaemon(t *testing.T, mux *http.ServeMux) cli.Env {
	t.Helper()
	ts := httptest.NewTLSServer(mux)
	t.Cleanup(ts.Close)
	host, p, _ := net.SplitHostPort(ts.Listener.Addr().String())
	port, _ := strconv.Atoi(p)
	env := newEnv(t)
	env.Connect = api.Connection{Token: testToken, Host: host, Port: port, Pin: api.SPKIPin(ts.Certificate())}.String()
	return env
}

var sampleStatus = api.AppsStatus{Apps: []api.AppStatus{
	{
		App: "hello", Env: "production",
		Release: &api.ReleaseInfo{ID: "rel-2", Seq: 2},
		Services: []api.ServiceStatus{{
			Name: "web", State: "running", Health: "healthy", Image: "sha256:0123456789abcdef0123",
			URLs: []api.URLStatus{
				{URL: "https://hello.example.com", Cert: api.CertStatus{State: api.CertValid, ExpiresAt: time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)}},
				{URL: "https://www.hello.example.com", Cert: api.CertStatus{State: api.CertMissing}},
			},
		}},
		LastDeploy: &api.DeployInfo{OpID: "op-2", State: api.OpSucceeded, FinishedAt: time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)},
	},
	{
		App: "broken", Env: "production", Services: []api.ServiceStatus{},
		LastDeploy: &api.DeployInfo{OpID: "op-3", State: api.OpFailed, Error: &api.Error{Code: api.CodeBuildFailed}},
	},
}}

func TestStatusHumanAndJSON(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/apps", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.MarshalWrite(w, sampleStatus)
	})
	env := fakeObserveDaemon(t, mux)
	r := runCLI(t, env, "", "status")
	if r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	for _, want := range []string{
		"#2 sha256:0123456789ab", "valid until 2027-03-01", "www.hello.example.com", "missing",
		"succeeded 2026-12-09T10:00:00Z", "failed", "(build_failed)",
	} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("status output lacks %q:\n%s", want, r.stdout)
		}
	}
	r = runCLI(t, env, "", "status", "hello", "--json")
	var got api.AppsStatus
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil || len(got.Apps) != 1 || got.Apps[0].App != "hello" {
		t.Errorf("json = %s, %v", r.stdout, err)
	}
	r = runCLI(t, env, "", "status", "nope", "--json")
	if r.code != api.ExitNotFound {
		t.Errorf("unknown app: exit %d", r.code)
	}
}

func TestLogsPrintsCursorAndValidatesFlags(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	var gotQuery string
	mux.HandleFunc("GET /v1/apps/hello/envs/production/logs", func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		_ = json.MarshalWrite(w, api.AppLogs{
			Lines:  []api.AppLogLine{{Time: time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC), Service: "web", Line: "started"}},
			Cursor: "2026-12-09T10:00:00Z",
		})
	})
	env := fakeObserveDaemon(t, mux)
	r := runCLI(t, env, "", "logs", "hello", "--grep", "err", "--since", "15m", "--lines", "50")
	if r.code != 0 || !strings.Contains(r.stdout, "2026-12-09T10:00:00.000Z web | started") {
		t.Fatalf("exit %d\n%s\n%s", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stderr, "--cursor 2026-12-09T10:00:00Z") {
		t.Errorf("no paging hint: %s", r.stderr)
	}
	for _, want := range []string{"grep=err", "since=15m", "lines=50"} {
		if !strings.Contains(gotQuery, want) {
			t.Errorf("query %q lacks %s", gotQuery, want)
		}
	}
	for name, args := range map[string][]string{
		"too many lines": {"logs", "hello", "--lines", "500", "--json"},
		"bad grep":       {"logs", "hello", "--grep", "(", "--json"},
		"cursor+follow":  {"logs", "hello", "--follow", "--cursor", "x", "--json"},
		"no app":         {"logs", "--json"},
	} {
		r := runCLI(t, env, "", args...)
		if r.code != api.ExitUsage || decodeError(t, r.stdout).Code != api.CodeMissingFlag {
			t.Errorf("%s: exit %d %s", name, r.code, r.stdout)
		}
	}
}

func TestLogsFollowEndsCleanlyOnInterrupt(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/apps/hello/envs/production/logs", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := 0; ; i++ {
			b, _ := json.Marshal(api.AppLogLine{Service: "web", Line: "tick " + strconv.Itoa(i)})
			if _, err := fmt.Fprintf(w, "event: line\ndata: %s\n\n", b); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	})
	env := fakeObserveDaemon(t, mux)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	var out, errOut strings.Builder
	env.Stdin, env.Stdout, env.Stderr = strings.NewReader(""), &out, &errOut
	code := cli.Run(ctx, []string{"logs", "hello", "--follow", "--json"}, env, nil)
	if code != 0 {
		t.Fatalf("exit %d after interrupt\n%s", code, errOut.String())
	}
	first, _, _ := strings.Cut(out.String(), "\n")
	var l api.AppLogLine
	if err := json.Unmarshal([]byte(first), &l); err != nil || l.Line != "tick 0" {
		t.Errorf("first NDJSON line = %q, %v", first, err)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// Only a stream that really ended is api_unreachable; our own decode and
// write failures come back as themselves.
func TestLogsFollowErrorsKeepTheirCause(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		body     string
		stdout   io.Writer
		wantCode int
		wantErr  string
	}{
		"stream ends":    {body: "event: line\ndata: {\"service\":\"web\",\"line\":\"a\"}\n\n", stdout: io.Discard, wantCode: api.ExitConnection, wantErr: "api_unreachable"},
		"bad line":       {body: "event: line\ndata: {not json\n\n", stdout: io.Discard, wantCode: api.ExitInternal, wantErr: "decode log line"},
		"stdout is gone": {body: "event: line\ndata: {\"service\":\"web\",\"line\":\"a\"}\n\n", stdout: failWriter{}, wantCode: api.ExitInternal, wantErr: "write log line: broken pipe"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mux := http.NewServeMux()
			mux.HandleFunc("GET /v1/apps/hello/envs/production/logs", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, c.body)
			})
			env := fakeObserveDaemon(t, mux)
			var errOut strings.Builder
			env.Stdin, env.Stdout, env.Stderr = strings.NewReader(""), c.stdout, &errOut
			code := cli.Run(t.Context(), []string{"logs", "hello", "--follow"}, env, nil)
			if code != c.wantCode || !strings.Contains(errOut.String(), c.wantErr) {
				t.Errorf("exit %d, stderr %q; want %d containing %q", code, errOut.String(), c.wantCode, c.wantErr)
			}
		})
	}
}

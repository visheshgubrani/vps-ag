package cli_test

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/cli"
)

// deployDaemon accepts one deploy and streams end, the operation it ends with.
type deployDaemon struct {
	mu       sync.Mutex
	manifest string
	publicIP string
	files    []string
	end      api.Operation
}

func (d *deployDaemon) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/apps/hello/envs/production/deploys", func(w http.ResponseWriter, r *http.Request) {
		mr, err := r.MultipartReader()
		if err != nil {
			t.Errorf("multipart: %v", err)
			return
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		for {
			p, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Errorf("part: %v", err)
				return
			}
			switch p.FormName() {
			case "manifest":
				b, _ := io.ReadAll(p)
				d.manifest = string(b)
			case "public_ip":
				b, _ := io.ReadAll(p)
				d.publicIP = string(b)
			case "source":
				gz, err := gzip.NewReader(p)
				if err != nil {
					t.Errorf("gzip: %v", err)
					return
				}
				tr := tar.NewReader(gz)
				for {
					h, err := tr.Next()
					if err != nil {
						break
					}
					d.files = append(d.files, h.Name)
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.MarshalWrite(w, api.DeployAccepted{OpID: "op-1"})
	})
	mux.HandleFunc("GET /v1/ops/op-1/events", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		line, _ := json.Marshal(api.LogLine{Line: "==> build web"})
		end, _ := json.Marshal(d.end)
		_, _ = fmt.Fprintf(w, "event: log\ndata: %s\n\nevent: end\ndata: %s\n\n", line, end)
	})
	return mux
}

func startDeployDaemon(t *testing.T, end api.Operation) (*deployDaemon, cli.Env) {
	t.Helper()
	d := &deployDaemon{end: end}
	ts := httptest.NewTLSServer(d.handler(t))
	t.Cleanup(ts.Close)
	host, p, _ := net.SplitHostPort(ts.Listener.Addr().String())
	port, _ := strconv.Atoi(p)
	env := newEnv(t)
	env.Connect = api.Connection{Token: testToken, Host: host, Port: port, Pin: api.SPKIPin(ts.Certificate())}.String()
	return d, env
}

func helloDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range map[string]string{
		"kajo.yaml":  "version: 1\napp: hello\nservices:\n  web: {port: 8080}\n",
		"Dockerfile": "FROM scratch\n",
		"index.html": "hi\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestDeploySucceeds(t *testing.T) {
	t.Parallel()
	d, env := startDeployDaemon(t, api.Operation{
		ID: "op-1", State: api.OpSucceeded, ReleaseID: "rel-1",
		Result: &api.OpResult{URLs: []string{"https://web.hello.203-0-113-7.sslip.io"}},
	})
	dir := helloDir(t)
	r := runCLI(t, env, "", "deploy", "--dir", dir, "--json")
	if r.code != 0 {
		t.Fatalf("exit %d\nstdout: %s\nstderr: %s", r.code, r.stdout, r.stderr)
	}
	var res struct {
		OpID      string   `json:"op_id"`
		ReleaseID string   `json:"release_id"`
		URLs      []string `json:"urls"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &res); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, r.stdout)
	}
	if res.OpID != "op-1" || res.ReleaseID != "rel-1" || len(res.URLs) != 1 {
		t.Errorf("result = %+v", res)
	}
	if !strings.Contains(r.stderr, "==> build web") {
		t.Errorf("progress not streamed to stderr: %s", r.stderr)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !strings.Contains(d.manifest, "app: hello") || d.publicIP != "127.0.0.1" {
		t.Errorf("manifest %q, public ip %q", d.manifest, d.publicIP)
	}
	if strings.Join(d.files, ",") != "Dockerfile,index.html,kajo.yaml" {
		t.Errorf("uploaded %v", d.files)
	}
	if strings.Contains(r.stdout+r.stderr, testToken) {
		t.Error("token leaked into output")
	}
}

func TestDeployFailureExitsWithItsCode(t *testing.T) {
	t.Parallel()
	_, env := startDeployDaemon(t, api.Operation{
		ID: "op-1", State: api.OpFailed,
		Error: &api.Error{Code: api.CodeHealthCheckFailed, Message: "web failed its health check"},
	})
	r := runCLI(t, env, "", "deploy", "--dir", helloDir(t), "--json")
	if r.code != api.ExitDeploy {
		t.Fatalf("exit %d, want %d\n%s", r.code, api.ExitDeploy, r.stdout)
	}
	if e := decodeError(t, r.stdout); e.Code != api.CodeHealthCheckFailed {
		t.Errorf("error = %+v", e)
	}
}

func TestDeployWithoutManifest(t *testing.T) {
	t.Parallel()
	r := runCLI(t, newEnv(t), "", "deploy", "--dir", t.TempDir(), "--json")
	if r.code != api.ExitUsage {
		t.Fatalf("exit %d\n%s", r.code, r.stdout)
	}
	e := decodeError(t, r.stdout)
	if e.Code != api.CodeManifestMissing || e.Hint == "" {
		t.Errorf("error = %+v", e)
	}
}

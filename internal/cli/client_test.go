package cli_test

import (
	"encoding/json/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/visheshgubrani/kajo/internal/api"
)

// fakeDaemon serves GET /v1/server over TLS and answers 401 to any other token.
func fakeDaemon(t *testing.T) (host string, port int, pin string) {
	t.Helper()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.MarshalWrite(w, api.Errorf(api.CodeUnauthorized, "missing or invalid token"))
			return
		}
		_ = json.MarshalWrite(w, api.ServerInfo{ID: "srv-1", Name: "box", Version: "v1", OS: "linux", Arch: "amd64"})
	}))
	t.Cleanup(ts.Close)
	h, p, err := net.SplitHostPort(ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err = strconv.Atoi(p)
	if err != nil {
		t.Fatal(err)
	}
	return h, port, api.SPKIPin(ts.Certificate())
}

func versionAgainst(t *testing.T, c api.Connection) run {
	t.Helper()
	env := newEnv(t)
	env.Connect = c.String()
	return runCLI(t, env, "", "version", "--json")
}

func TestPinnedServerReachable(t *testing.T) {
	t.Parallel()
	host, port, pin := fakeDaemon(t)
	r := versionAgainst(t, api.Connection{Token: testToken, Host: host, Port: port, Pin: pin})
	if r.code != 0 {
		t.Fatalf("version: %+v", r)
	}
	var v struct {
		Version string         `json:"version"`
		Server  api.ServerInfo `json:"server"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &v); err != nil || v.Server.ID != "srv-1" {
		t.Errorf("version = %s (%v)", r.stdout, err)
	}
}

func TestWrongCertRejected(t *testing.T) {
	t.Parallel()
	host, port, _ := fakeDaemon(t)
	other := strings.Repeat("ab", 32)
	r := versionAgainst(t, api.Connection{Token: testToken, Host: host, Port: port, Pin: other})
	e := decodeError(t, r.stdout)
	if r.code != api.ExitAuth || e.Code != api.CodeCertMismatch {
		t.Errorf("exit %d, error %+v", r.code, e)
	}
}

func TestBadTokenIsUnauthorized(t *testing.T) {
	t.Parallel()
	host, port, pin := fakeDaemon(t)
	r := versionAgainst(t, api.Connection{Token: "kajo_wrong", Host: host, Port: port, Pin: pin})
	e := decodeError(t, r.stdout)
	if r.code != api.ExitAuth || e.Code != api.CodeUnauthorized {
		t.Errorf("exit %d, error %+v", r.code, e)
	}
}

func TestUnreachableServer(t *testing.T) {
	t.Parallel()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	r := versionAgainst(t, api.Connection{Token: testToken, Host: "127.0.0.1", Port: port, Pin: testPin})
	e := decodeError(t, r.stdout)
	if r.code != api.ExitConnection || e.Code != api.CodeAPIUnreachable || e.Hint == "" {
		t.Errorf("exit %d, error %+v", r.code, e)
	}
	if strings.Contains(r.stdout, testToken) {
		t.Error("token leaked")
	}
}

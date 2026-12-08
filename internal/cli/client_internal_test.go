package cli

import (
	"encoding/json/v2"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/secret"
)

// No CLI verb calls the API until deploy and status exist, so the pinned
// client is tested directly.

const clientTestToken = "kajo_client_test_token"

// fakeDaemon serves GET /v1/server over TLS and answers 401 to any other token.
func fakeDaemon(t *testing.T) target {
	t.Helper()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+clientTestToken {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.MarshalWrite(w, api.Errorf(api.CodeUnauthorized, "missing or invalid token"))
			return
		}
		_ = json.MarshalWrite(w, api.ServerInfo{ID: "srv-1", Name: "box"})
	}))
	t.Cleanup(ts.Close)
	h, p, err := net.SplitHostPort(ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(p)
	if err != nil {
		t.Fatal(err)
	}
	return target{host: h, port: port, pin: api.SPKIPin(ts.Certificate()), token: secret.New(clientTestToken)}
}

func serverInfo(t *testing.T, tg target) (api.ServerInfo, error) {
	t.Helper()
	var info api.ServerInfo
	err := newAPIClient(tg).getJSON(t.Context(), "/v1/server", &info)
	return info, err
}

func wantCode(t *testing.T, err error, code api.Code) {
	t.Helper()
	e, ok := errors.AsType[*api.Error](err)
	if !ok || e.Code != code {
		t.Fatalf("err = %v, want %s", err, code)
	}
	if strings.Contains(e.Message+e.Hint, clientTestToken) {
		t.Errorf("token leaked: %+v", e)
	}
}

func TestPinnedServerReachable(t *testing.T) {
	t.Parallel()
	info, err := serverInfo(t, fakeDaemon(t))
	if err != nil || info.ID != "srv-1" {
		t.Fatalf("info = %+v, %v", info, err)
	}
}

func TestWrongCertRejected(t *testing.T) {
	t.Parallel()
	tg := fakeDaemon(t)
	tg.pin = strings.Repeat("ab", 32)
	_, err := serverInfo(t, tg)
	wantCode(t, err, api.CodeCertMismatch)
}

func TestEmptyPinRejected(t *testing.T) {
	t.Parallel()
	tg := fakeDaemon(t)
	tg.pin = ""
	_, err := serverInfo(t, tg)
	wantCode(t, err, api.CodeCertMismatch)
}

func TestBadTokenIsUnauthorized(t *testing.T) {
	t.Parallel()
	tg := fakeDaemon(t)
	tg.token = secret.New("kajo_wrong")
	_, err := serverInfo(t, tg)
	wantCode(t, err, api.CodeUnauthorized)
}

func TestUnreachableServer(t *testing.T) {
	t.Parallel()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	_, err = serverInfo(t, target{host: "127.0.0.1", port: port, pin: strings.Repeat("ab", 32), token: secret.New(clientTestToken)})
	wantCode(t, err, api.CodeAPIUnreachable)
}

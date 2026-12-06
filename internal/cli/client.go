package cli

import (
	"context"
	"crypto/tls"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/secret"
)

const requestTimeout = 30 * time.Second

var errPinMismatch = errors.New("server certificate does not match the pinned key")

// apiClient calls one daemon over HTTPS, trusting only its pinned key.
type apiClient struct {
	addr  string
	token secret.Value
	http  *http.Client
}

func newAPIClient(t target) *apiClient {
	pin := t.pin
	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS13,
		// The daemon's cert is self-signed; VerifyConnection checks its key
		// against the pin instead, and there is no fallback.
		InsecureSkipVerify: true, //nolint:gosec // replaced by the SPKI pin check below
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || api.SPKIPin(cs.PeerCertificates[0]) != pin {
				return errPinMismatch
			}
			return nil
		},
	}
	tr := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSClientConfig:     tlsCfg,
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   true,
	}
	return &apiClient{addr: t.address(), token: t.token, http: &http.Client{Transport: tr}}
}

// do sends a request and returns a 2xx response; the caller closes its body.
// Failures come back as *api.Error.
func (c *apiClient) do(ctx context.Context, method, path string, body io.Reader, contentType string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, "https://"+c.addr+path, body)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token.Reveal())
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, c.transportError(err)
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var apiErr api.Error
	if err := json.Unmarshal(b, &apiErr); err != nil || apiErr.Code == "" {
		return nil, api.Errorf(api.CodeInternal, "unexpected response from %s: %s", c.addr, resp.Status)
	}
	return nil, &apiErr
}

func (c *apiClient) transportError(err error) error {
	if errors.Is(err, errPinMismatch) {
		return api.Errorf(api.CodeCertMismatch, "the server at %s presented a certificate whose key does not match the pinned fingerprint", c.addr).
			WithHint("someone may be intercepting the connection; if the server was reinstalled from scratch, add it again").
			WithNext("kajo context add -")
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	return api.Errorf(api.CodeAPIUnreachable, "cannot reach the kajo API at %s", c.addr).
		WithHint("check that the daemon runs and that TCP port 7443 is open in the provider's firewall")
}

// getJSON GETs path and decodes the JSON body into out.
func (c *apiClient) getJSON(ctx context.Context, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	resp, err := c.do(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := json.UnmarshalRead(resp.Body, out); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	return nil
}

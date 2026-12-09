package caddy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"time"

	"github.com/visheshgubrani/kajo/internal/api"
)

// DefaultHTTPSAddr is where the daemon reaches Caddy's HTTPS listener.
const DefaultHTTPSAddr = "127.0.0.1:443"

// certTimeout bounds one certificate check, so status stays fast (C24).
const certTimeout = 800 * time.Millisecond

// Certificate reports the certificate Caddy serves for host, by doing a TLS
// handshake with it, so status shows what visitors get (C15, C20).
func (m *Manager) Certificate(ctx context.Context, host string) api.CertStatus {
	ctx, cancel := context.WithTimeout(ctx, certTimeout)
	defer cancel()
	d := tls.Dialer{Config: &tls.Config{
		ServerName: host,
		// Verified below, so an untrusted certificate is reported, not refused.
		InsecureSkipVerify: true, //nolint:gosec // inspecting the served certificate, not trusting it
	}}
	conn, err := d.DialContext(ctx, "tcp", m.cfg.HTTPSAddr)
	if err != nil {
		detail := "Caddy has no certificate for this host yet: it is still being obtained, or failing (see the kajo-caddy container's log)"
		if errors.Is(err, context.DeadlineExceeded) {
			detail = "Caddy did not answer in time"
		}
		var opErr *net.OpError
		if errors.As(err, &opErr) && opErr.Op == "dial" {
			detail = "cannot reach Caddy at " + m.cfg.HTTPSAddr
		}
		return api.CertStatus{State: api.CertMissing, Detail: detail}
	}
	defer func() { _ = conn.Close() }()
	certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return api.CertStatus{State: api.CertMissing, Detail: "Caddy served no certificate"}
	}
	leaf := certs[0]
	st := api.CertStatus{Issuer: leaf.Issuer.CommonName, ExpiresAt: leaf.NotAfter.UTC()}
	inter := x509.NewCertPool()
	for _, c := range certs[1:] {
		inter.AddCert(c)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: host, Intermediates: inter, Roots: m.cfg.Roots}); err != nil {
		st.State, st.Detail = api.CertUntrusted, err.Error()
		return st
	}
	st.State = api.CertValid
	return st
}

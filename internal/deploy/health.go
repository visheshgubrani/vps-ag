package deploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/visheshgubrani/kajo/internal/docker"
)

// healthChecker dials containers by their IP on the app network: no
// published ports and no tools needed in the image (plan design table).
type healthChecker struct {
	client   *http.Client
	interval time.Duration
}

func newHealthChecker() *healthChecker {
	return &healthChecker{client: NewProbeClient(2 * time.Second), interval: 500 * time.Millisecond}
}

// NewProbeClient returns the HTTP client health probes use: no proxy, no
// keep-alives, and redirects counted as answers.
func NewProbeClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: &http.Transport{DisableKeepAlives: true, Proxy: nil},
		// A redirect is a healthy answer (2xx–3xx).
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// wait polls GET path until it answers 2xx or 3xx, the container stops, or
// timeout passes.
func (h *healthChecker) wait(ctx context.Context, dk *docker.Client, id, network string, port int, path string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last := errors.New("no answer yet")
	for {
		info, found, err := dk.InspectContainer(ctx, id)
		switch {
		case err != nil && ctx.Err() == nil:
			return err
		case err == nil && !found:
			return errors.New("the container was removed")
		case err == nil && !info.Running:
			if info.OOMKilled {
				return errors.New("the container ran out of memory; raise memory in kajo.yaml")
			}
			return fmt.Errorf("the container exited with code %d", info.ExitCode)
		case err == nil:
			if ip, ok := info.IPs[network]; ok && ip.IsValid() {
				last = Probe(ctx, h.client, net.JoinHostPort(ip.String(), strconv.Itoa(port)), path)
				if last == nil {
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("no healthy answer within %s (last: %w)", timeout, last)
		case <-time.After(h.interval):
		}
	}
}

// Probe sends one health check: GET path on addr must answer 2xx or 3xx.
func Probe(ctx context.Context, c *http.Client, addr, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 399 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

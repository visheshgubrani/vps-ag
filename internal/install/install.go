package install

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/caddy"
	"github.com/visheshgubrani/kajo/internal/docker"
	"github.com/visheshgubrani/kajo/internal/store"
)

// Server layout, relative to Options.Root.
const (
	binaryPath  = "usr/local/bin/kajo"
	unitPath    = "etc/systemd/system/kajo.service"
	slicePath   = "etc/systemd/system/" + docker.BuildSlice
	tmpfilesCfg = "etc/tmpfiles.d/kajo.conf"
	stateDir    = "var/lib/kajo"
	swapPath    = "swapfile"
	unitName    = "kajo.service"
)

// Options configures an install.
type Options struct {
	// Root is the filesystem root; "/" on a server.
	Root string
	Host Host
	// Binary is the kajo binary to install; it may be the running one.
	Binary string
	// Port is the API port; 0 keeps the stored one, or 7443.
	Port int
	// Pool is kajo's address pool for app networks.
	Pool netip.Prefix
	// Swap is the size of a swap file to create; 0 creates none.
	Swap int64
	// OpenPorts adds firewall allow rules instead of failing.
	OpenPorts bool
	// PublicHost goes into the connection string; empty detects it.
	PublicHost string
	// Name is the server name; empty uses the hostname.
	Name string
	// Progress receives one line per step.
	Progress func(string)
	// Ready waits for the restarted daemon; nil dials it on localhost.
	Ready func(ctx context.Context, port int, pin string) error
	Now   func() time.Time
}

func (o Options) withDefaults() Options {
	if o.Root == "" {
		o.Root = "/"
	}
	if o.Host == nil {
		o.Host = SystemHost{}
	}
	if !o.Pool.IsValid() {
		o.Pool = netip.MustParsePrefix(DefaultNetworkPool)
	}
	if o.Progress == nil {
		o.Progress = func(string) {}
	}
	if o.Ready == nil {
		o.Ready = waitDaemon
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

func (o Options) path(parts ...string) string {
	return filepath.Join(append([]string{o.Root}, parts...)...)
}

// resolvePort returns the API port: the requested one, else the one a
// previous install stored, read without writing. Only a server with no
// stored port gets the default; an unreadable DB is an error, so a
// re-install never writes the default over the real port.
func resolvePort(ctx context.Context, o Options) (int, error) {
	if o.Port != 0 {
		return o.Port, nil
	}
	db := o.path(stateDir, "state.db")
	if _, err := os.Stat(db); errors.Is(err, fs.ErrNotExist) {
		return DefaultAPIPort, nil
	}
	p, err := store.ReadAPIPort(ctx, db)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return DefaultAPIPort, nil
	case err != nil:
		return 0, fmt.Errorf("read the stored API port (pass --port to set it): %w", err)
	}
	return p, nil
}

// Result is a finished install. Connection holds the new owner token.
type Result struct {
	ServerID   string
	ServerName string
	Connection api.Connection
	Reinstall  bool
	Warnings   []string
}

// Install turns the machine into a kajo server, or upgrades one in place.
// Preflight runs first; if it finds anything, nothing changes.
func Install(ctx context.Context, opt Options) (Result, error) {
	opt = opt.withDefaults()
	port, err := resolvePort(ctx, opt)
	if err != nil {
		return Result{}, err
	}
	opt.Port = port
	opt.Progress("checking the server")
	rep, err := Preflight(ctx, opt)
	if err != nil {
		return Result{}, err
	}
	if err := rep.Err(); err != nil {
		return Result{}, err
	}
	for _, w := range rep.Warnings {
		opt.Progress("warning: " + w)
	}
	res := Result{Reinstall: rep.Reinstall, Warnings: rep.Warnings}
	h := opt.Host

	if opt.Swap > 0 {
		if rep.SwapBytes > 0 {
			res.Warnings = append(res.Warnings, "the server already has swap; --swap created nothing")
		} else if err := addSwap(ctx, opt); err != nil {
			return res, err
		}
	}
	if opt.OpenPorts && len(rep.BlockedPorts) > 0 {
		w, err := openPorts(ctx, opt, rep)
		if err != nil {
			return res, err
		}
		res.Warnings = append(res.Warnings, w...)
	}
	if rep.DockerVersion == "" {
		if err := installDocker(ctx, opt, rep); err != nil {
			return res, err
		}
	}

	opt.Progress("installing the kajo binary")
	if err := installBinary(opt.Binary, opt.path(binaryPath)); err != nil {
		return res, err
	}
	opt.Progress("writing systemd units")
	if err := writeUnits(opt, rep.MemoryBytes); err != nil {
		return res, err
	}
	if _, err := h.Run(ctx, "systemd-tmpfiles", "--create", opt.path(tmpfilesCfg)); err != nil {
		return res, err
	}
	if _, err := h.Run(ctx, "systemctl", "daemon-reload"); err != nil {
		return res, err
	}

	// The daemon applies migrations at its start, so it must not be running
	// while this process opens the DB. Stopping it leaves app containers and
	// Caddy serving: they belong to Docker.
	if rep.Reinstall {
		opt.Progress("stopping the kajo daemon")
		if _, err := h.Run(ctx, "systemctl", "stop", unitName); err != nil {
			return res, err
		}
	}
	opt.Progress("preparing state, certificate and owner token")
	conn, srv, err := prepareState(ctx, opt)
	if err != nil {
		return res, err
	}
	res.ServerID, res.ServerName = srv.ID, srv.Name

	opt.Progress("starting the kajo daemon")
	if _, err := h.Run(ctx, "systemctl", "enable", unitName); err != nil {
		return res, err
	}
	if _, err := h.Run(ctx, "systemctl", "restart", unitName); err != nil {
		return res, err
	}
	if err := opt.Ready(ctx, conn.Port, conn.Pin); err != nil {
		return res, fmt.Errorf("the daemon did not come up (see journalctl -u kajo): %w", err)
	}
	// The daemon answers only after starting Caddy, but a Caddy that
	// failed is only logged, so check it.
	out, err := h.Run(ctx, "docker", "inspect", "--format", "{{.State.Running}}", caddy.ContainerName)
	if err != nil || strings.TrimSpace(out) != "true" {
		return res, fmt.Errorf("the daemon runs but the %s container does not (see journalctl -u kajo)", caddy.ContainerName)
	}
	conn.Host = opt.PublicHost
	if conn.Host == "" {
		conn.Host = detectAddress(ctx, h)
	}
	res.Connection = conn
	return res, nil
}

func addSwap(ctx context.Context, opt Options) error {
	opt.Progress(fmt.Sprintf("creating a %d MB swap file", opt.Swap>>20))
	p := opt.path(swapPath)
	h := opt.Host
	if _, err := h.Run(ctx, "fallocate", "-l", strconv.FormatInt(opt.Swap, 10), p); err != nil {
		return err
	}
	if err := os.Chmod(p, 0o600); err != nil {
		return fmt.Errorf("swap file: %w", err)
	}
	if _, err := h.Run(ctx, "mkswap", p); err != nil {
		return err
	}
	if _, err := h.Run(ctx, "swapon", p); err != nil {
		return err
	}
	return appendLine(opt.path("etc/fstab"), "/swapfile none swap sw 0 0")
}

func openPorts(ctx context.Context, opt Options, rep Report) ([]string, error) {
	opt.Progress("opening port " + joinInts(rep.BlockedPorts) + " in the host firewall")
	h := opt.Host
	for _, p := range rep.BlockedPorts {
		ps := strconv.Itoa(p)
		var err error
		switch rep.Firewall {
		case fwUFW:
			_, err = h.Run(ctx, "ufw", "allow", ps+"/tcp")
		case fwIPTables:
			_, err = h.Run(ctx, "iptables", "-I", "INPUT", "-p", "tcp", "--dport", ps, "-j", "ACCEPT")
		case fwNFT:
			args := append([]string{"insert", "rule"}, rep.nftChain...)
			_, err = h.Run(ctx, "nft", append(args, "tcp", "dport", ps, "accept")...)
		}
		if err != nil {
			return nil, err
		}
	}
	if rep.Firewall == fwUFW {
		return nil, nil
	}
	return []string{"the " + rep.Firewall + " allow rules were added to the running firewall; save them in your firewall config so they survive a reboot"}, nil
}

// installBinary copies src beside dst and renames it over dst. Linux
// refuses to write a running binary (ETXTBSY), but a rename replaces the
// file while the old process keeps its copy.
func installBinary(src, dst string) error {
	if a, err := os.Stat(src); err == nil {
		if b, err := os.Stat(dst); err == nil && os.SameFile(a, b) {
			return nil
		}
	}
	in, err := os.Open(src) //nolint:gosec // the binary the user chose to install
	if err != nil {
		return fmt.Errorf("open binary: %w", err)
	}
	defer func() { _ = in.Close() }()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil { //nolint:gosec // /usr/local/bin
		return err
	}
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755) //nolint:gosec // an executable
	if err != nil {
		return fmt.Errorf("install binary: %w", err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return fmt.Errorf("install binary: %w", err)
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return fmt.Errorf("install binary: %w", err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("install binary: %w", err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		return fmt.Errorf("install binary: %w", err)
	}
	return nil
}

// prepareState creates or opens the state DB, the server row, the API cert
// and a new owner token. Existing state, tokens and the cert are kept.
func prepareState(ctx context.Context, opt Options) (api.Connection, store.Server, error) {
	dir := opt.path(stateDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return api.Connection{}, store.Server{}, err
	}
	st, err := store.Open(ctx, store.Options{Path: filepath.Join(dir, "state.db"), SnapshotDir: filepath.Join(dir, "snapshots"), Now: opt.Now})
	if err != nil {
		return api.Connection{}, store.Server{}, err
	}
	defer func() { _ = st.Close() }()
	name := opt.Name
	if name == "" {
		name, _ = os.Hostname()
	}
	srv, err := st.EnsureServer(ctx, name)
	if err != nil {
		return api.Connection{}, store.Server{}, err
	}
	if srv.APIPort != opt.Port {
		if err := st.SetAPIPort(ctx, opt.Port); err != nil {
			return api.Connection{}, store.Server{}, err
		}
		srv.APIPort = opt.Port
	}
	tlsDir := filepath.Join(dir, "tls")
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		return api.Connection{}, store.Server{}, err
	}
	pin, err := EnsureCert(tlsDir, opt.Now())
	if err != nil {
		return api.Connection{}, store.Server{}, err
	}
	tok, err := IssueOwnerToken(ctx, st)
	if err != nil {
		return api.Connection{}, store.Server{}, err
	}
	return api.Connection{Token: tok.Reveal(), Port: srv.APIPort, Pin: pin}, srv, nil
}

// readyTimeout covers a first boot: pulling the Caddy image and waiting for
// its admin API before the daemon listens.
const readyTimeout = 3 * time.Minute

// waitDaemon dials the daemon on localhost until it presents the pinned key.
func waitDaemon(ctx context.Context, port int, pin string) error {
	ctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	var last error
	for {
		d := tls.Dialer{Config: &tls.Config{
			MinVersion:         tls.VersionTLS13,
			InsecureSkipVerify: true, //nolint:gosec // the pin is checked below
		}}
		conn, err := d.DialContext(ctx, "tcp", addr)
		if err == nil {
			certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
			_ = conn.Close()
			if len(certs) > 0 && api.SPKIPin(certs[0]) == pin {
				return nil
			}
			err = errors.New("the daemon presented a different certificate")
		}
		last = err
		select {
		case <-ctx.Done():
			return last
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// detectAddress returns the source address of the default route.
func detectAddress(ctx context.Context, h Host) string {
	out, err := h.Run(ctx, "ip", "-4", "route", "get", "1.1.1.1")
	if err == nil {
		f := strings.Fields(out)
		for i, w := range f {
			if w == "src" && i+1 < len(f) {
				return f[i+1]
			}
		}
	}
	name, _ := os.Hostname()
	return name
}

func writeFile(path string, data []byte, mode fs.FileMode) error {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) { //nolint:gosec // a path under the install root
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // system config dirs
		return err
	}
	return writeFileAtomic(path, data, mode)
}

func appendLine(path, line string) error {
	b, err := os.ReadFile(path) //nolint:gosec // a path under the install root
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for l := range strings.Lines(string(b)) {
		if strings.TrimSpace(l) == line {
			return nil
		}
	}
	if len(b) > 0 && !bytes.HasSuffix(b, []byte("\n")) {
		b = append(b, '\n')
	}
	return writeFileAtomic(path, append(b, line+"\n"...), 0o644)
}

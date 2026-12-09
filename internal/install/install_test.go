package install_test

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/install"
	"github.com/visheshgubrani/kajo/internal/secret"
	"github.com/visheshgubrani/kajo/internal/store"

	_ "modernc.org/sqlite"
)

func fakeBinary(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "kajo")
	if err := os.WriteFile(p, []byte(content), 0o700); err != nil { //nolint:gosec // a test executable
		t.Fatal(err)
	}
	return p
}

func opts(root string, h install.Host, bin string) install.Options {
	return install.Options{
		Root: root, Host: h, Binary: bin, Name: "test-server", PublicHost: "203.0.113.9",
		Ready: func(context.Context, int, string) error { return nil },
	}
}

// tree lists every path under root with its size and mode.
func tree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out[rel] = info.Mode().String() + " " + strconv.FormatInt(info.Size(), 10)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestFreshInstallAddsDockerUnitsAndState(t *testing.T) {
	t.Parallel()
	f := loadFixture(t, "testdata/preflight/fresh-ubuntu.txt")
	root := f.writeRoot(t)
	h := &fakeHost{f: f}
	bin := fakeBinary(t, "kajo v1")
	o := opts(root, h, bin)
	o.Swap = 2 << 30
	res, err := install.Install(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if res.Reinstall || res.ServerName != "test-server" || res.Connection.Host != "203.0.113.9" || res.Connection.Port != 7443 || res.Connection.Token == "" {
		t.Fatalf("result = %+v", res)
	}

	m := strings.Join(h.mutations(), "\n")
	for _, want := range []string{
		"fallocate -l 2147483648 " + filepath.Join(root, "swapfile"),
		"curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o " + filepath.Join(root, "etc/apt/keyrings/docker.asc"),
		"env DEBIAN_FRONTEND=noninteractive apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin",
		"systemctl enable --now docker.service",
		"systemctl daemon-reload",
		"systemctl restart kajo.service",
	} {
		if !strings.Contains(m, want) {
			t.Errorf("no %q in:\n%s", want, m)
		}
	}
	// The daemon restarts after its binary, units and state are in place.
	calls := h.calls()
	if slices.Index(calls, "systemctl daemon-reload") > slices.Index(calls, "systemctl restart kajo.service") {
		t.Error("restarted before daemon-reload")
	}

	read := func(p string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(root, p)) //nolint:gosec // a test path
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if read("usr/local/bin/kajo") != "kajo v1" {
		t.Error("binary not installed")
	}
	if got := read("etc/apt/sources.list.d/docker.list"); got != "deb [arch=amd64 signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu noble stable\n" {
		t.Errorf("docker.list = %q", got)
	}
	unit := read("etc/systemd/system/kajo.service")
	for _, want := range []string{"Requires=docker.service", "OOMScoreAdjust=-900", "ExecStart=/usr/local/bin/kajo daemon"} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit lacks %q", want)
		}
	}
	// Half of the fixture's 4005036 kB.
	if got := read("etc/systemd/system/kajo-build.slice"); !strings.Contains(got, "MemoryMax=2050578432\n") {
		t.Errorf("build slice = %q", got)
	}
	if got := read("etc/tmpfiles.d/kajo.conf"); !strings.Contains(got, "d /run/kajo/caddy 0700 root root -") {
		t.Errorf("tmpfiles = %q", got)
	}
	if got := read("etc/fstab"); got != "/swapfile none swap sw 0 0\n" {
		t.Errorf("fstab = %q", got)
	}
	if info, err := os.Stat(filepath.Join(root, "swapfile")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("swapfile: %v %v", info, err)
	}
	if info, err := os.Stat(filepath.Join(root, "var/lib/kajo")); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("state dir: %v %v", info, err)
	}
}

func TestFailedPreflightChangesNothing(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"busy-ports", "old-everything", "firewall-ufw", "overlapping-routes", "docker-down"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := loadFixture(t, "testdata/preflight/"+name+".txt")
			root := f.writeRoot(t)
			before := tree(t, root)
			h := &fakeHost{f: f}
			o := opts(root, h, fakeBinary(t, "kajo"))
			o.Swap = 2 << 30
			_, err := install.Install(t.Context(), o)
			apiErr, ok := errors.AsType[*api.Error](err)
			if !ok || apiErr.Code.ExitCode() != api.ExitPreflight || len(apiErr.Findings) == 0 {
				t.Fatalf("err = %v, want a preflight error", err)
			}
			if m := h.mutations(); len(m) > 0 {
				t.Errorf("changing commands ran: %q", m)
			}
			if after := tree(t, root); !maps.Equal(before, after) {
				t.Errorf("files changed:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}

func TestOpenPortsAddsRules(t *testing.T) {
	t.Parallel()
	for name, want := range map[string][]string{
		"firewall-ufw":      {"ufw allow 7443/tcp"},
		"firewall-iptables": {"iptables -I INPUT -p tcp --dport 7443 -j ACCEPT"},
		"firewall-nft":      {"nft insert rule inet filter input tcp dport 443 accept", "nft insert rule inet filter input tcp dport 7443 accept"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := loadFixture(t, "testdata/preflight/"+name+".txt")
			h := &fakeHost{f: f}
			o := opts(f.writeRoot(t), h, fakeBinary(t, "kajo"))
			o.OpenPorts = true
			res, err := install.Install(t.Context(), o)
			if err != nil {
				t.Fatal(err)
			}
			m := strings.Join(h.mutations(), "\n")
			for _, w := range want {
				if !strings.Contains(m, w) {
					t.Errorf("no %q in:\n%s", w, m)
				}
			}
			if persisted := name == "firewall-ufw"; persisted == containsPart(res.Warnings, "survive a reboot") {
				t.Errorf("warnings = %q", res.Warnings)
			}
		})
	}
}

// TestReinstallWhileRunning replaces the binary of a running process and
// keeps the state, tokens and certificate.
func TestReinstallWhileRunning(t *testing.T) {
	t.Parallel()
	f := loadFixture(t, "testdata/preflight/fresh-ubuntu.txt")
	root := f.writeRoot(t)
	first, err := install.Install(t.Context(), opts(root, &fakeHost{f: f}, fakeBinary(t, "kajo v1")))
	if err != nil {
		t.Fatal(err)
	}

	// Run a real program from the installed path, as the daemon would be.
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep binary")
	}
	installed := filepath.Join(root, "usr/local/bin/kajo")
	data, err := os.ReadFile(sleep) //nolint:gosec // a system binary
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, data, 0o700); err != nil { //nolint:gosec // a test executable
		t.Fatal(err)
	}
	proc := exec.CommandContext(t.Context(), installed, "30") //nolint:gosec // a copy of sleep
	if err := proc.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proc.Process.Kill(); _ = proc.Wait() })
	// Writing in place is what Linux refuses while it runs.
	fh, err := os.OpenFile(installed, os.O_WRONLY, 0) //nolint:gosec // a test path
	if !errors.Is(err, syscall.ETXTBSY) {
		if fh != nil {
			_ = fh.Close()
		}
		t.Fatalf("writing a running binary: %v, want ETXTBSY", err)
	}

	// Now the server looks installed: the daemon and Caddy hold their ports.
	f2 := loadFixture(t, "testdata/preflight/reinstall.txt")
	h := &fakeHost{f: f2}
	o := opts(root, h, fakeBinary(t, "kajo v2"))
	o.PublicHost = ""
	f2.runs["ip -4 route get 1.1.1.1"] = "1.1.1.1 via 172.31.1.1 dev eth0 src 198.51.100.20 uid 0\n"
	second, err := install.Install(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Reinstall || second.ServerID != first.ServerID || second.Connection.Pin != first.Connection.Pin {
		t.Errorf("second = %+v, first = %+v", second, first)
	}
	if second.Connection.Host != "198.51.100.20" {
		t.Errorf("detected host = %q", second.Connection.Host)
	}
	if b, _ := os.ReadFile(installed); string(b) != "kajo v2" { //nolint:gosec // test path
		t.Errorf("binary = %q", b)
	}
	if proc.ProcessState != nil {
		t.Error("the running process exited")
	}
	if slices.ContainsFunc(h.mutations(), func(c string) bool { return strings.Contains(c, "apt-get") }) {
		t.Error("re-install touched the existing Docker")
	}

	st, err := store.Open(t.Context(), store.Options{Path: filepath.Join(root, "var/lib/kajo/state.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	for _, tok := range []string{first.Connection.Token, second.Connection.Token} {
		if _, err := st.TokenByHash(t.Context(), secret.HashToken(tok)); err != nil {
			t.Errorf("token lost after re-install: %v", err)
		}
	}
}

func TestPortFlagIsStoredAndKept(t *testing.T) {
	t.Parallel()
	f := loadFixture(t, "testdata/preflight/fresh-ubuntu.txt")
	root := f.writeRoot(t)
	o := opts(root, &fakeHost{f: f}, fakeBinary(t, "kajo"))
	o.Port = 8443
	res, err := install.Install(t.Context(), o)
	if err != nil || res.Connection.Port != 8443 {
		t.Fatalf("%+v, %v", res, err)
	}
	// Without --port, a re-install keeps the stored port and checks it.
	h := &fakeHost{f: f}
	res, err = install.Install(t.Context(), opts(root, h, fakeBinary(t, "kajo")))
	if err != nil || res.Connection.Port != 8443 {
		t.Fatalf("re-install: %+v, %v", res, err)
	}
	port, err := store.ReadAPIPort(t.Context(), filepath.Join(root, "var/lib/kajo/state.db"))
	if err != nil || port != 8443 {
		t.Errorf("stored port = %d, %v", port, err)
	}
}

func TestFailedStepReportsTheCommand(t *testing.T) {
	t.Parallel()
	f := loadFixture(t, "testdata/preflight/fresh-ubuntu.txt")
	h := &fakeHost{f: f, fail: map[string]string{"env DEBIAN_FRONTEND=noninteractive apt-get install -y docker-ce": "E: Unable to locate package docker-ce"}}
	_, err := install.Install(t.Context(), opts(f.writeRoot(t), h, fakeBinary(t, "kajo")))
	if err == nil || !strings.Contains(err.Error(), "Unable to locate package docker-ce") {
		t.Errorf("err = %v", err)
	}
}

// ownerTokens counts tokens without migrating, as an outside reader would.
func ownerTokens(t *testing.T, db string) int {
	t.Helper()
	conn, err := sql.Open("sqlite", "file:"+db+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	var n int
	if err := conn.QueryRowContext(t.Context(), `SELECT count(*) FROM tokens`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The daemon applies migrations at its start, so a re-install stops it
// before opening the DB, and a fresh install has nothing to stop.
func TestReinstallStopsTheDaemonBeforeTouchingState(t *testing.T) {
	t.Parallel()
	f := loadFixture(t, "testdata/preflight/fresh-ubuntu.txt")
	root := f.writeRoot(t)
	h := &fakeHost{f: f}
	if _, err := install.Install(t.Context(), opts(root, h, fakeBinary(t, "kajo"))); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(h.calls(), "systemctl stop kajo.service") {
		t.Error("a fresh install stopped a daemon that wasn't there")
	}
	db := filepath.Join(root, "var/lib/kajo/state.db")
	tokensAtStop := -1
	h2 := &fakeHost{f: loadFixture(t, "testdata/preflight/reinstall.txt")}
	h2.onRun = func(cmd string) {
		if cmd == "systemctl stop kajo.service" {
			tokensAtStop = ownerTokens(t, db)
		}
	}
	if _, err := install.Install(t.Context(), opts(root, h2, fakeBinary(t, "kajo"))); err != nil {
		t.Fatal(err)
	}
	if tokensAtStop != 1 || ownerTokens(t, db) != 2 {
		t.Errorf("tokens when the daemon stopped = %d (want 1, state untouched), after = %d", tokensAtStop, ownerTokens(t, db))
	}
	calls := h2.calls()
	if slices.Index(calls, "systemctl stop kajo.service") > slices.Index(calls, "systemctl restart kajo.service") {
		t.Error("stopped after restarting")
	}
}

func TestInstallFailsWhenCaddyDoesNotRun(t *testing.T) {
	t.Parallel()
	f := loadFixture(t, "testdata/preflight/fresh-ubuntu.txt")
	h := &fakeHost{f: f, caddyDown: true}
	_, err := install.Install(t.Context(), opts(f.writeRoot(t), h, fakeBinary(t, "kajo")))
	if err == nil || !strings.Contains(err.Error(), "kajo-caddy") {
		t.Errorf("err = %v, want the Caddy container named", err)
	}
}

// An unreadable state DB stops the install instead of storing the default
// port over the real one.
func TestUnreadableStoredPortStopsInstall(t *testing.T) {
	t.Parallel()
	f := loadFixture(t, "testdata/preflight/reinstall.txt")
	root := f.writeRoot(t)
	db := filepath.Join(root, "var/lib/kajo/state.db")
	if err := os.WriteFile(db, []byte("this is not a database, just 32+ bytes of text"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := tree(t, root)
	h := &fakeHost{f: f}
	_, err := install.Install(t.Context(), opts(root, h, fakeBinary(t, "kajo")))
	if err == nil || !strings.Contains(err.Error(), "stored API port") {
		t.Fatalf("err = %v", err)
	}
	if m := h.mutations(); len(m) > 0 {
		t.Errorf("changing commands ran: %q", m)
	}
	if after := tree(t, root); !maps.Equal(before, after) {
		t.Error("files changed")
	}
	if _, err := install.Preflight(t.Context(), install.Options{Root: root, Host: h}); err == nil {
		t.Error("preflight read the unreadable port")
	}
}

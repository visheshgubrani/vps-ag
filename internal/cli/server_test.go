package cli_test

import (
	"encoding/json/v2"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/cli"
)

// fakeSSH writes an ssh stand-in that answers kajo's remote steps from
// files in dir and logs each call's arguments to dir/log.
//   - probe: the reply to the uname/id/sudo probe;
//   - connect-error: when present, every call fails like ssh (exit 255);
//   - install.json and install.rc: stdout and exit code of `server install`.
func fakeSSH(t *testing.T, probe string) (prog, dir string) {
	t.Helper()
	dir = t.TempDir()
	script := fmt.Sprintf(`#!/bin/sh
d=%q
printf '%%s\n' "$*" >> "$d/log"
if [ "$1" = "-G" ]; then printf 'user root\nhostname 127.0.0.1\nport 22\n'; exit 0; fi
if [ -f "$d/connect-error" ]; then cat "$d/connect-error" >&2; exit 255; fi
for last; do :; done
case "$last" in
*uname*) cat "$d/probe" ;;
*mktemp*) cat > "$d/uploaded"; echo /tmp/kajo.AbC123 ;;
*"server install"*) echo "installing the kajo binary" >&2; cat "$d/install.json"; exit "$(cat "$d/install.rc")" ;;
*) echo "unexpected command" >&2; exit 1 ;;
esac
`, dir)
	prog = filepath.Join(dir, "ssh")
	write := func(name, content string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("ssh", script, 0o700)
	write("probe", probe, 0o600)
	write("install.rc", "0", 0o600)
	return prog, dir
}

var localProbe = fmt.Sprintf("Linux %s\n1000\nroot-ok\n", map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH])

// installedDaemon is a fake daemon on TLS and the install output naming it.
func installedDaemon(t *testing.T) (installJSON string, port int) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/server", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.MarshalWrite(w, api.ServerInfo{ID: "srv-1", Name: "box"})
	})
	ts := httptest.NewTLSServer(mux)
	t.Cleanup(ts.Close)
	_, p, _ := net.SplitHostPort(ts.Listener.Addr().String())
	port, _ = strconv.Atoi(p)
	return installResult(port, api.SPKIPin(ts.Certificate())), port
}

func installResult(port int, pin string) string {
	conn := api.Connection{Token: testToken, Host: "127.0.0.1", Port: port, Pin: pin}
	b, _ := json.Marshal(map[string]any{
		"server_id": "srv-1", "server_name": "box", "connection": conn.String(),
		"host": "127.0.0.1", "port": port, "pin_sha256": pin, "reinstall": false, "warnings": []string{"low memory"},
	})
	return string(b)
}

func serverEnv(t *testing.T, ssh string) cli.Env {
	t.Helper()
	env := newEnv(t)
	env.SSH = ssh
	env.Executable = filepath.Join(t.TempDir(), "kajo")
	if err := os.WriteFile(env.Executable, []byte("this kajo binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	return env
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p) //nolint:gosec // a test path
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestServerAddInstallsAndSavesContext(t *testing.T) {
	t.Parallel()
	ssh, dir := fakeSSH(t, localProbe)
	out, _ := installedDaemon(t)
	if err := os.WriteFile(filepath.Join(dir, "install.json"), []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	env := serverEnv(t, ssh)
	r := runCLI(t, env, "", "server", "add", "myvps", "--swap", "2G", "--json")
	if r.code != 0 {
		t.Fatalf("exit %d\n%s\n%s", r.code, r.stdout, r.stderr)
	}
	var got struct {
		Context    string   `json:"context"`
		Address    string   `json:"address"`
		Connection string   `json:"connection"`
		ServerID   string   `json:"server_id"`
		Warnings   []string `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &got); err != nil {
		t.Fatal(err)
	}
	if got.Context != "myvps" || got.ServerID != "srv-1" || !strings.Contains(got.Connection, testToken) || len(got.Warnings) != 1 {
		t.Errorf("output = %+v", got)
	}
	if !strings.Contains(r.stderr, "installing the kajo binary") {
		t.Errorf("remote progress not streamed: %s", r.stderr)
	}
	if readFile(t, filepath.Join(dir, "uploaded")) != "this kajo binary" {
		t.Error("the CLI binary was not uploaded")
	}
	log := readFile(t, filepath.Join(dir, "log"))
	for _, want := range []string{
		"-o BatchMode=yes -o ConnectTimeout=60",
		"sudo -n /tmp/kajo.AbC123 server install --json --host '127.0.0.1' '--swap' '2G'; rc=$?; rm -f /tmp/kajo.AbC123; exit $rc",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("ssh log lacks %q:\n%s", want, log)
		}
	}
	rows := listContexts(t, env)
	if len(rows) != 1 || rows[0].Name != "myvps" || !rows[0].Current || rows[0].ServerID != "srv-1" {
		t.Errorf("contexts = %+v", rows)
	}
}

func TestServerAddAsRootSkipsSudo(t *testing.T) {
	t.Parallel()
	ssh, dir := fakeSSH(t, strings.Replace(localProbe, "\n1000\n", "\n0\n", 1))
	out, _ := installedDaemon(t)
	_ = os.WriteFile(filepath.Join(dir, "install.json"), []byte(out), 0o600)
	if r := runCLI(t, serverEnv(t, ssh), "", "server", "add", "myvps", "--json"); r.code != 0 {
		t.Fatalf("exit %d: %s", r.code, r.stdout)
	}
	if log := readFile(t, filepath.Join(dir, "log")); strings.Contains(log, "sudo -n /tmp") || !strings.Contains(log, "/tmp/kajo.AbC123 server install") {
		t.Errorf("log:\n%s", log)
	}
}

func TestServerAddFailures(t *testing.T) {
	t.Parallel()
	preflight := `{"code":"ports_busy","message":"preflight found 2 problems; nothing was changed","findings":[` +
		`{"code":"ports_busy","message":"port 80 is in use by nginx (pid 812)"},{"code":"firewall_blocks","message":"ufw blocks 7443"}]}`
	cases := map[string]struct {
		probe, connectErr, install, rc string
		wantCode                       api.Code
		wantMsg                        string
		savesContext                   bool
	}{
		"ssh cannot connect": {
			probe: localProbe, connectErr: "ssh: connect to host 192.0.2.4 port 22: Connection timed out\n",
			wantCode: api.CodeSSHFailed, wantMsg: "Connection timed out",
		},
		"no root or sudo": {
			probe: "Linux x86_64\n1000\nroot-no\n", wantCode: api.CodeSSHFailed, wantMsg: "passwordless sudo",
		},
		"other arch": {
			probe: "Linux riscv64\n0\nroot-ok\n", wantCode: api.CodeMissingFlag, wantMsg: "linux/riscv64",
		},
		"remote preflight fails": {
			probe: localProbe, install: preflight, rc: "7", wantCode: api.CodePortsBusy, wantMsg: "2 problems",
		},
		"remote install crashes": {
			probe: localProbe, install: "", rc: "1", wantCode: api.CodeSSHFailed, wantMsg: "installing the kajo binary",
		},
		"api unreachable": {
			probe: localProbe, install: installResult(1, testPin), rc: "0",
			wantCode: api.CodeAPIUnreachable, wantMsg: "context \"myvps\" is saved", savesContext: true,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ssh, dir := fakeSSH(t, c.probe)
			files := map[string]string{"install.json": c.install, "install.rc": c.rc, "connect-error": c.connectErr}
			for f, content := range files {
				if content != "" || f == "install.json" {
					_ = os.WriteFile(filepath.Join(dir, f), []byte(content), 0o600)
				}
			}
			env := serverEnv(t, ssh)
			r := runCLI(t, env, "", "server", "add", "myvps", "--json")
			e := decodeError(t, r.stdout)
			if e.Code != c.wantCode || r.code != c.wantCode.ExitCode() || !strings.Contains(e.Message, c.wantMsg) {
				t.Errorf("exit %d, %+v; want %s containing %q", r.code, e, c.wantCode, c.wantMsg)
			}
			if name == "remote preflight fails" && len(e.Findings) != 2 {
				t.Errorf("findings lost: %+v", e.Findings)
			}
			if saved := len(listContexts(t, env)) > 0; saved != c.savesContext {
				t.Errorf("context saved = %v, want %v", saved, c.savesContext)
			}
		})
	}
}

func TestServerAddRejectsOptionLikeTargets(t *testing.T) {
	t.Parallel()
	ssh, dir := fakeSSH(t, localProbe)
	for _, target := range []string{"-oProxyCommand=touch /tmp/pwned", "-G", ""} {
		r := runCLI(t, serverEnv(t, ssh), "", "server", "add", target, "--json")
		if e := decodeError(t, r.stdout); e.Code != api.CodeMissingFlag {
			t.Errorf("%q: %+v", target, e)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "log")); err == nil {
		t.Error("ssh ran for a rejected target")
	}
}

func TestServerInstallNeedsRootAndValidFlags(t *testing.T) {
	t.Parallel()
	env := newEnv(t)
	r := runCLI(t, env, "", "server", "install", "--json")
	if e := decodeError(t, r.stdout); e.Code != api.CodeUnauthorized || !strings.Contains(e.Message, "root") {
		t.Errorf("not root: %+v", e)
	}
	env.Root = true
	for _, args := range [][]string{{"--port", "70000"}, {"--swap", "lots"}, {"--swap", "1M"}} {
		r := runCLI(t, env, "", append([]string{"server", "install", "--json"}, args...)...)
		if e := decodeError(t, r.stdout); e.Code != api.CodeMissingFlag {
			t.Errorf("%v: %+v", args, e)
		}
	}
}

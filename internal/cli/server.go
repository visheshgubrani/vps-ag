package cli

import (
	"bufio"
	"bytes"
	stdcmp "cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/install"
)

// installFlags are shared by `server install` and `server add`.
type installFlags struct {
	port      int
	swap      string
	openPorts bool
	name      string
}

func (f *installFlags) register(cmd *cobra.Command) {
	fl := cmd.Flags()
	fl.IntVar(&f.port, "port", 0, "API port (default: the stored one, or 7443)")
	fl.StringVar(&f.swap, "swap", "", "create a swap file of this size, such as 2G, when the server has none")
	fl.BoolVar(&f.openPorts, "open-ports", false, "add host firewall rules allowing 80, 443 and the API port")
	fl.StringVar(&f.name, "name", "", "server name (default: its hostname)")
}

func (f *installFlags) validate() (int64, error) {
	if f.port != 0 && (f.port < 1 || f.port > 65535) {
		return 0, api.Errorf(api.CodeMissingFlag, "--port must be from 1 to 65535")
	}
	if f.swap == "" {
		return 0, nil
	}
	n, err := parseSize(f.swap)
	if err != nil || n < 256<<20 || n > 64<<30 {
		return 0, api.Errorf(api.CodeMissingFlag, "invalid --swap %q: use a size from 256M to 64G, such as 2G", f.swap)
	}
	return n, nil
}

// args are the flags passed on to the remote `server install`.
func (f *installFlags) args() []string {
	var a []string
	if f.port != 0 {
		a = append(a, "--port", strconv.Itoa(f.port))
	}
	if f.swap != "" {
		a = append(a, "--swap", f.swap)
	}
	if f.openPorts {
		a = append(a, "--open-ports")
	}
	if f.name != "" {
		a = append(a, "--name", f.name)
	}
	return a
}

func parseSize(s string) (int64, error) {
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "G"):
		mult, s = 1<<30, strings.TrimSuffix(s, "G")
	case strings.HasSuffix(s, "M"):
		mult, s = 1<<20, strings.TrimSuffix(s, "M")
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("bad size %q", s)
	}
	return n * mult, nil
}

// installOutput is `server install --json`. Connection holds the owner
// token: this is its one-time display (C10).
type installOutput struct {
	ServerID   string   `json:"server_id"`
	ServerName string   `json:"server_name"`
	Connection string   `json:"connection"`
	Host       string   `json:"host"`
	Port       int      `json:"port"`
	Pin        string   `json:"pin_sha256"`
	Reinstall  bool     `json:"reinstall"`
	Warnings   []string `json:"warnings"`
}

func (a *app) serverCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "server", Short: "Install kajo on servers"}
	cmd.AddCommand(a.serverAddCommand(), a.serverInstallCommand())
	return cmd
}

func (a *app) serverInstallCommand() *cobra.Command {
	var f installFlags
	var host string
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install kajo on this server and print a connection string",
		Long: "Run as root on the server. Preflight checks run first; if any fails, nothing changes.\n" +
			"Running it again upgrades kajo in place: state, tokens and the certificate are kept, and apps keep serving.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			swap, err := f.validate()
			if err != nil {
				return err
			}
			if !a.env.Root {
				return api.Errorf(api.CodeUnauthorized, "kajo server install must run as root").WithNext("sudo kajo server install")
			}
			res, err := install.Install(cmd.Context(), install.Options{
				Host: install.SystemHost{}, Binary: a.env.Executable,
				Port: f.port, Swap: swap, OpenPorts: f.openPorts, Name: f.name, PublicHost: host,
				Progress: func(s string) { a.progress("%s", s) },
			})
			if err != nil {
				return err
			}
			out := installOutput{
				ServerID: res.ServerID, ServerName: res.ServerName, Connection: res.Connection.String(),
				Host: res.Connection.Host, Port: res.Connection.Port, Pin: res.Connection.Pin,
				Reinstall: res.Reinstall, Warnings: orEmpty(res.Warnings),
			}
			return a.out.result(out, func(w io.Writer) {
				verb := "Installed"
				if out.Reinstall {
					verb = "Upgraded"
				}
				_, _ = fmt.Fprintf(w, "%s kajo on %s. Connection string with a new owner token, shown once:\n\n  %s\n\n", verb, out.ServerName, out.Connection)
				_, _ = fmt.Fprintf(w, "On your machine, run `kajo context add -` and paste it. Open TCP port %d in your provider's firewall.\n", out.Port)
			})
		},
	}
	f.register(cmd)
	cmd.Flags().StringVar(&host, "host", "", "address in the connection string (default: this server's main IPv4)")
	return cmd
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// sshConnectTimeout bounds connecting to the server (C8).
const sshConnectTimeout = 60

// addOutput is `server add --json`.
type addOutput struct {
	Context    string   `json:"context"`
	ServerID   string   `json:"server_id"`
	ServerName string   `json:"server_name"`
	Address    string   `json:"address"`
	Connection string   `json:"connection"`
	Reinstall  bool     `json:"reinstall"`
	Warnings   []string `json:"warnings"`
}

func (a *app) serverAddCommand() *cobra.Command {
	var f installFlags
	var binary, contextName string
	cmd := &cobra.Command{
		Use:   "add <ssh-target>",
		Short: "Install kajo on a server over ssh and save it as the current context",
		Long: "Runs your system ssh, so ssh-config hosts, ssh-agent and ProxyJump work. The user must be root\n" +
			"or have passwordless sudo; kajo never asks for or stores a password.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := f.validate(); err != nil {
				return err
			}
			return a.serverAdd(cmd.Context(), args[0], binary, stdcmp.Or(contextName, args[0]), f)
		},
	}
	f.register(cmd)
	cmd.Flags().StringVar(&binary, "binary", "", "kajo binary to upload (default: this CLI, when the server's OS and arch match)")
	cmd.Flags().StringVar(&contextName, "context", "", "context name (default: the ssh target)")
	return cmd
}

func (a *app) serverAdd(ctx context.Context, sshTarget, binary, ctxName string, f installFlags) error {
	s := sshSession{prog: a.env.SSH, target: sshTarget, stderr: a.env.Stderr}
	host, err := s.hostname(ctx)
	if err != nil {
		return err
	}
	a.progress("connecting to %s", sshTarget)
	probe, err := s.run(ctx, nil, false, `uname -sm; id -u; if [ "$(id -u)" = 0 ] || sudo -n true 2>/dev/null; then echo root-ok; else echo root-no; fi`)
	if err != nil {
		return err
	}
	lines := strings.Fields(probe)
	if len(lines) < 4 {
		return api.Errorf(api.CodeSSHFailed, "unexpected answer from %s: %q", sshTarget, strings.TrimSpace(probe))
	}
	osName, arch, uid, rootOK := strings.ToLower(lines[0]), goArch(lines[1]), lines[2], lines[3] == "root-ok"
	if !rootOK {
		return api.Errorf(api.CodeSSHFailed, "the ssh user on %s is neither root nor allowed passwordless sudo", sshTarget).
			WithHint("connect as root, or give the user passwordless sudo; kajo never asks for a password")
	}
	if binary == "" {
		if osName != runtime.GOOS || arch != runtime.GOARCH {
			return api.Errorf(api.CodeMissingFlag, "the server runs %s/%s but this CLI is %s/%s", osName, arch, runtime.GOOS, runtime.GOARCH).
				WithHint("pass --binary with a " + osName + "/" + arch + " kajo build")
		}
		binary = a.env.Executable
	}
	bin, err := os.Open(binary) //nolint:gosec // the binary the user chose to upload
	if err != nil {
		return api.Errorf(api.CodeMissingFlag, "cannot open --binary: %v", err)
	}
	defer func() { _ = bin.Close() }()

	a.progress("uploading kajo")
	tmp, err := s.run(ctx, bin, false, `umask 077; f=$(mktemp /tmp/kajo.XXXXXX) && cat > "$f" && chmod 700 "$f" && echo "$f"`)
	if err != nil {
		return err
	}
	tmp = strings.TrimSpace(tmp)
	if !uploadPath.MatchString(tmp) {
		return api.Errorf(api.CodeSSHFailed, "unexpected upload path from %s: %q", sshTarget, tmp)
	}
	sudo := ""
	if uid != "0" {
		sudo = "sudo -n "
	}
	remote := []string{sudo + tmp, "server", "install", "--json", "--host", shellQuote(host)}
	for _, arg := range f.args() {
		remote = append(remote, shellQuote(arg))
	}
	script := strings.Join(remote, " ") + `; rc=$?; rm -f ` + tmp + `; exit $rc`
	out, runErr := s.run(ctx, nil, true, script)

	var res struct {
		installOutput
		api.Error
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &res); err != nil {
		if runErr != nil {
			return runErr
		}
		return api.Errorf(api.CodeSSHFailed, "unexpected output from kajo server install on %s", sshTarget)
	}
	if res.Code != "" {
		e := res.Error
		return &e
	}
	if runErr != nil {
		return runErr
	}
	conn, err := api.ParseConnection(res.Connection)
	if err != nil {
		return err
	}
	if err := a.contexts.upsert(contextEntry{Name: ctxName, Host: conn.Host, Port: conn.Port, Pin: conn.Pin, Token: conn.Token, ServerID: res.ServerID, ServerName: res.ServerName}); err != nil {
		return err
	}
	result := addOutput{
		Context: ctxName, ServerID: res.ServerID, ServerName: res.ServerName, Address: conn.Address(),
		Connection: res.Connection, Reinstall: res.Reinstall, Warnings: orEmpty(res.Warnings),
	}
	// Check the saved address the way every later command will reach it (C7).
	var info api.ServerInfo
	if err := newAPIClient(targetFromConnection(ctxName, conn)).getJSON(ctx, "/v1/server", &info); err != nil {
		if isCode(err, api.CodeAPIUnreachable) {
			return api.Errorf(api.CodeAPIUnreachable, "kajo is installed and context %q is saved, but the API at %s is unreachable from here", ctxName, conn.Address()).
				WithHint(fmt.Sprintf("open TCP port %d in your provider's firewall, then run kajo status", conn.Port)).
				WithNext("kajo status")
		}
		return err
	}
	return a.out.result(result, func(w io.Writer) {
		for _, warn := range result.Warnings {
			_, _ = fmt.Fprintf(w, "warning: %s\n", warn)
		}
		verb := "Installed"
		if result.Reinstall {
			verb = "Upgraded"
		}
		_, _ = fmt.Fprintf(w, "%s kajo on %s (%s) and made context %q current.\n", verb, result.ServerName, result.Address, result.Context)
		_, _ = fmt.Fprintf(w, "Owner connection string, shown once (keep it to add this server elsewhere):\n\n  %s\n", result.Connection)
	})
}

func goArch(m string) string {
	switch m {
	case "x86_64":
		return "amd64"
	case "aarch64":
		return "arm64"
	}
	return m
}

// uploadPath is what mktemp prints; anything else is not used in a command.
var uploadPath = regexp.MustCompile(`^/tmp/kajo\.[A-Za-z0-9]{6}$`)

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// sshSession runs commands on one target through the system ssh (C1).
type sshSession struct {
	prog, target string
	stderr       io.Writer
}

func (s sshSession) opts() []string {
	return []string{
		"-o", "BatchMode=yes", // never prompt for a password
		"-o", "ConnectTimeout=" + strconv.Itoa(sshConnectTimeout),
		"-o", "ServerAliveInterval=15",
	}
}

// hostname resolves the target through ssh's own config, so aliases give
// the real address for the connection string.
func (s sshSession) hostname(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, s.prog, "-G", s.target).Output() //nolint:gosec // the user's ssh and target
	if err != nil {
		return "", api.Errorf(api.CodeSSHFailed, "cannot read ssh's config for %s: %v", s.target, err)
	}
	for line := range strings.Lines(string(out)) {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), " "); ok && k == "hostname" {
			return v, nil
		}
	}
	return s.target, nil
}

const stderrTail = 20

// run runs a remote shell command. With stream set, its stderr is copied
// live to the user; either way the last lines go into ssh_failed.
func (s sshSession) run(ctx context.Context, stdin io.Reader, stream bool, script string) (string, error) {
	args := append(s.opts(), s.target, script)
	cmd := exec.CommandContext(ctx, s.prog, args...) //nolint:gosec // the user's ssh and target
	cmd.Stdin = stdin
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	tail := &lineTail{max: stderrTail}
	if stream {
		cmd.Stderr = io.MultiWriter(tail, s.stderr)
	} else {
		cmd.Stderr = tail
	}
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if err == nil {
		return stdout.String(), nil
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	e := api.Errorf(api.CodeSSHFailed, "ssh %s failed: %v", s.target, err)
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && exitErr.ExitCode() != 255 {
		e.Message = fmt.Sprintf("a command on %s failed (exit %d)", s.target, exitErr.ExitCode())
	}
	if t := tail.String(); t != "" {
		e.Message += ":\n" + t
	}
	e.Hint = "check that `ssh " + s.target + "` works without a password prompt"
	return stdout.String(), e
}

// lineTail keeps the last lines written to it.
type lineTail struct {
	mu      sync.Mutex
	max     int
	lines   []string
	partial string
}

func (t *lineTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	sc := bufio.NewScanner(strings.NewReader(t.partial + string(p)))
	t.partial = ""
	complete := bytes.HasSuffix(p, []byte("\n"))
	var got []string
	for sc.Scan() {
		got = append(got, sc.Text())
	}
	if !complete && len(got) > 0 {
		t.partial, got = got[len(got)-1], got[:len(got)-1]
	}
	t.lines = append(t.lines, got...)
	if len(t.lines) > t.max {
		t.lines = t.lines[len(t.lines)-t.max:]
	}
	return len(p), nil
}

func (t *lineTail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	l := t.lines
	if t.partial != "" {
		l = append(l[:len(l):len(l)], t.partial)
	}
	return strings.Join(l, "\n")
}

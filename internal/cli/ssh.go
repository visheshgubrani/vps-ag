package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/visheshgubrani/kajo/internal/api"
)

// sshConnectTimeout bounds connecting to the server.
const sshConnectTimeout = 60

// uploadPath is what mktemp prints; anything else is not used in a command.
var uploadPath = regexp.MustCompile(`^/tmp/kajo\.[A-Za-z0-9]{6}$`)

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// sshSession runs commands on one target through the system ssh.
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

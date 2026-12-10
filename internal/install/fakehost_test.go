package install_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/visheshgubrani/kajo/internal/install"
)

// fixture is a recorded machine: files under a root and command outputs.
// Sections are "-- file:<path> --", "-- run:<command> --" (stdout),
// "-- fail:<command> --" (stderr of a failing command) and "-- want --".
type fixture struct {
	files map[string]string
	runs  map[string]string
	fails map[string]string
	want  []string
}

func loadFixture(t *testing.T, path string) fixture {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // a testdata fixture
	if err != nil {
		t.Fatal(err)
	}
	f := fixture{files: map[string]string{}, runs: map[string]string{}, fails: map[string]string{}}
	var kind, name string
	var body []string
	flush := func() {
		text := strings.Join(body, "\n")
		if text != "" {
			text += "\n"
		}
		switch kind {
		case "file":
			f.files[name] = text
		case "run":
			f.runs[name] = text
		case "fail":
			f.fails[name] = text
		case "want":
			f.want = body
		}
	}
	for line := range strings.Lines(string(b)) {
		line = strings.TrimSuffix(line, "\n")
		if h, ok := strings.CutPrefix(line, "-- "); ok && strings.HasSuffix(h, " --") {
			flush()
			h = strings.TrimSuffix(h, " --")
			kind, name, _ = strings.Cut(h, ":")
			body = nil
			continue
		}
		if kind == "" {
			continue // the header comment
		}
		body = append(body, line)
	}
	flush()
	return f
}

// writeRoot writes the fixture's files into a new root directory.
func (f fixture) writeRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for p, content := range f.files {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// fakeHost replays a fixture's read commands and records every call.
// Commands that change the machine succeed; a few create the files the
// real ones would.
type fakeHost struct {
	f    fixture
	mu   sync.Mutex
	runs []string
	// fail makes a changing command fail, keyed by its prefix.
	fail map[string]string
	// caddyDown makes the installed Caddy container not run.
	caddyDown bool
	// onRun sees each command before it runs.
	onRun func(cmd string)
}

const caddyCheck = "docker inspect --format {{.State.Running}} kajo-caddy"

// mutating are the programs (and prefixes) that change a machine.
var mutating = []string{
	"env DEBIAN_FRONTEND", "apt-get", "curl", "fallocate", "mkswap", "swapon",
	"systemctl", "systemd-tmpfiles", "ufw allow", "iptables -I", "nft insert",
}

func isMutating(cmd string) bool {
	for _, m := range mutating {
		if strings.HasPrefix(cmd, m) {
			return true
		}
	}
	return false
}

func (h *fakeHost) Run(_ context.Context, name string, args ...string) (string, error) {
	cmd := strings.Join(append([]string{name}, args...), " ")
	h.mu.Lock()
	h.runs = append(h.runs, cmd)
	h.mu.Unlock()
	if h.onRun != nil {
		h.onRun(cmd)
	}
	if cmd == caddyCheck {
		if h.caddyDown {
			return "false\n", nil
		}
		return "true\n", nil
	}
	if out, ok := h.f.runs[cmd]; ok {
		return out, nil
	}
	if stderr, ok := h.f.fails[cmd]; ok {
		return "", &install.CommandError{Cmd: cmd, Stderr: stderr, Err: fmt.Errorf("exit status 1")}
	}
	if isMutating(cmd) {
		for prefix, msg := range h.fail {
			if strings.HasPrefix(cmd, prefix) {
				return "", &install.CommandError{Cmd: cmd, Stderr: msg, Err: fmt.Errorf("exit status 100")}
			}
		}
		switch name {
		case "fallocate", "curl":
			if err := os.WriteFile(args[len(args)-1], nil, 0o600); err != nil {
				return "", err
			}
		}
		return "", nil
	}
	return "", fmt.Errorf("%s: %w", name, install.ErrNoCommand)
}

func (h *fakeHost) calls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.runs...)
}

func (h *fakeHost) mutations() []string {
	var out []string
	for _, c := range h.calls() {
		if isMutating(c) {
			out = append(out, c)
		}
	}
	return out
}

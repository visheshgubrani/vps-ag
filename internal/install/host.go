package install

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// Host runs commands on the machine being installed. Files are reached
// through Options.Root, so tests install into a temp dir with a fake Host.
type Host interface {
	// Run runs a program and returns its stdout. A program that isn't
	// installed returns ErrNoCommand; a failed one returns *CommandError.
	Run(ctx context.Context, name string, args ...string) (string, error)
}

// ErrNoCommand means the program is not installed.
var ErrNoCommand = errors.New("command not found")

// CommandError is a program that exited with an error.
type CommandError struct {
	Cmd    string
	Stderr string
	Err    error
}

func (e *CommandError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if i := strings.LastIndexByte(msg, '\n'); i >= 0 {
		msg = msg[i+1:]
	}
	if msg == "" {
		return fmt.Sprintf("%s: %v", e.Cmd, e.Err)
	}
	return fmt.Sprintf("%s: %v: %s", e.Cmd, e.Err, msg)
}

func (e *CommandError) Unwrap() error { return e.Err }

// SystemHost runs programs on this machine.
type SystemHost struct{}

// Run implements Host.
func (SystemHost) Run(ctx context.Context, name string, args ...string) (string, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, ErrNoCommand)
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, path, args...) //nolint:gosec // install runs fixed system programs
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), &CommandError{Cmd: strings.Join(append([]string{name}, args...), " "), Stderr: stderr.String(), Err: err}
	}
	return stdout.String(), nil
}

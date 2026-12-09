package docker

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"
)

// BuildSlice is the systemd slice builds run under; its MemoryMax is the
// build memory cap (C19). Install creates it.
const BuildSlice = "kajo-build.slice"

// BuildSpec describes one image build from a directory on this host.
type BuildSpec struct {
	Dir        string // build context
	Dockerfile string // path relative to Dir
	Tag        string
	Labels     map[string]string
	// CgroupParent defaults to BuildSlice.
	CgroupParent string
	// CgroupRoot is where cgroup v2 is mounted; it defaults to /sys/fs/cgroup.
	CgroupRoot string
}

// BuildError is a failed build. OOM is set when the build slice recorded an
// OOM kill while the build ran.
type BuildError struct {
	Err error
	OOM bool
}

func (e *BuildError) Error() string { return "build: " + e.Err.Error() }
func (e *BuildError) Unwrap() error { return e.Err }

// Build runs `docker buildx build` on spec.Dir and returns the image ID. Each
// output line goes to logLine. The subprocess is the build path chosen in
// P01-T01: the Engine API ignores the cgroup parent, so it can't be capped.
func (c *Client) Build(ctx context.Context, spec BuildSpec, logLine func(string)) (string, error) {
	if spec.CgroupParent == "" {
		spec.CgroupParent = BuildSlice
	}
	if spec.CgroupRoot == "" {
		spec.CgroupRoot = "/sys/fs/cgroup"
	}
	iid, err := os.CreateTemp("", "kajo-iid-*")
	if err != nil {
		return "", fmt.Errorf("build: %w", err)
	}
	_ = iid.Close()
	defer func() { _ = os.Remove(iid.Name()) }()

	args := []string{
		"-H", c.host, "buildx", "build",
		"--progress=plain", "--provenance=false",
		"--cgroup-parent", spec.CgroupParent,
		"-f", filepath.Join(spec.Dir, filepath.FromSlash(spec.Dockerfile)),
		"-t", spec.Tag, "--iidfile", iid.Name(),
	}
	for k, v := range spec.Labels {
		args = append(args, "--label", k+"="+v)
	}
	args = append(args, spec.Dir)
	cmd := exec.CommandContext(ctx, "docker", args...) //nolint:gosec // fixed binary; arguments are not shell-parsed
	cmd.WaitDelay = 10 * time.Second
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	oomBefore := oomKills(spec.CgroupRoot, spec.CgroupParent)
	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		return "", fmt.Errorf("start docker buildx: %w", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			logLine(sc.Text())
		}
		_, _ = io.Copy(io.Discard, pr)
	}()
	err = cmd.Wait()
	_ = pw.Close()
	<-done
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", &BuildError{Err: err, OOM: oomKills(spec.CgroupRoot, spec.CgroupParent) > oomBefore}
	}
	id, err := os.ReadFile(iid.Name())
	if err != nil {
		return "", fmt.Errorf("build: read image id: %w", err)
	}
	return strings.TrimSpace(string(id)), nil
}

// oomKills reads the slice's oom_kill count; 0 if it can't be read.
func oomKills(root, slice string) int {
	b, err := os.ReadFile(filepath.Join(root, slice, "memory.events")) //nolint:gosec // the build slice's cgroup file
	if err != nil {
		return 0
	}
	for line := range strings.Lines(string(b)) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "oom_kill "); ok {
			n, _ := strconv.Atoi(v)
			return n
		}
	}
	return 0
}

// LogTail returns up to n of a container's last log lines, stdout and
// stderr interleaved as Docker stored them.
func (c *Client) LogTail(ctx context.Context, id string, n int) ([]string, error) {
	rc, err := c.api.ContainerLogs(ctx, id, client.ContainerLogsOptions{
		ShowStdout: true, ShowStderr: true, Tail: strconv.Itoa(n),
	})
	if err != nil {
		return nil, fmt.Errorf("container logs %s: %w", id, err)
	}
	defer rc.Close()
	var buf bytes.Buffer
	if _, err := stdcopy.StdCopy(&buf, &buf, rc); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("container logs %s: %w", id, err)
	}
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return nil, nil
	}
	return lines, nil
}

// StopAndRemove stops a container with a grace period, so in-flight requests
// can finish, then removes it. A container already gone is not an error.
func (c *Client) StopAndRemove(ctx context.Context, id string, grace time.Duration) error {
	secs := int(grace / time.Second)
	if _, err := c.api.ContainerStop(ctx, id, client.ContainerStopOptions{Timeout: &secs}); err != nil && !isNotFound(err) {
		return fmt.Errorf("stop container %s: %w", id, err)
	}
	return c.RemoveContainer(ctx, id)
}

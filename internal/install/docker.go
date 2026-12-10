package install

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// installDocker adds Docker from Docker's official apt repository; it runs
// only when Docker is missing.
func installDocker(ctx context.Context, opt Options, rep Report) error {
	opt.Progress("installing Docker from download.docker.com")
	h := opt.Host
	apt := func(args ...string) error {
		_, err := h.Run(ctx, "env", append([]string{"DEBIAN_FRONTEND=noninteractive", "apt-get"}, args...)...)
		return err
	}
	if err := apt("update"); err != nil {
		return err
	}
	if err := apt("install", "-y", "ca-certificates", "curl"); err != nil {
		return err
	}
	keyrings := opt.path("etc/apt/keyrings")
	if err := os.MkdirAll(keyrings, 0o755); err != nil { //nolint:gosec // apt reads keyrings as _apt
		return err
	}
	key := filepath.Join(keyrings, "docker.asc")
	repo := "https://download.docker.com/linux/" + rep.OSID
	if _, err := h.Run(ctx, "curl", "-fsSL", repo+"/gpg", "-o", key); err != nil {
		return err
	}
	if err := os.Chmod(key, 0o644); err != nil { //nolint:gosec // apt reads it as _apt
		return err
	}
	line := fmt.Sprintf("deb [arch=%s signed-by=/etc/apt/keyrings/docker.asc] %s %s stable\n", rep.Arch, repo, rep.Codename)
	if err := writeFile(opt.path("etc/apt/sources.list.d/docker.list"), []byte(line), 0o644); err != nil {
		return err
	}
	if err := apt("update"); err != nil {
		return err
	}
	if err := apt("install", "-y", "docker-ce", "docker-ce-cli", "containerd.io", "docker-buildx-plugin"); err != nil {
		return err
	}
	_, err := h.Run(ctx, "systemctl", "enable", "--now", "docker.service")
	return err
}

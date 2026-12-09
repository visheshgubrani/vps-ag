package daemon

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
)

// Config holds the daemon's settings. Defaults suit a production server;
// environment variables override them for tests and unusual layouts.
type Config struct {
	StateDir string
	// Port overrides the API port stored in the server row; 0 keeps it.
	Port       int
	DockerHost string
	// CaddySocketDir holds Caddy's admin socket; systemd-tmpfiles creates
	// it at boot as root 0700 (C25).
	CaddySocketDir string
	// MaxUploadBytes caps a deploy's upload (C17).
	MaxUploadBytes int64
	// LogOutput receives the daemon's JSON log.
	LogOutput io.Writer
}

// LoadConfig reads the daemon settings. It is the only place the daemon
// reads environment variables. An invalid override is an error, so the
// daemon never starts on a port nobody asked for.
func LoadConfig() (Config, error) {
	return loadConfig(os.Getenv)
}

func loadConfig(getenv func(string) string) (Config, error) {
	c := Config{
		StateDir:       "/var/lib/kajo",
		DockerHost:     "unix:///var/run/docker.sock",
		CaddySocketDir: "/run/kajo/caddy",
		MaxUploadBytes: 500 << 20,
		LogOutput:      os.Stdout,
	}
	if v := getenv("KAJO_STATE_DIR"); v != "" {
		c.StateDir = v
	}
	if v := getenv("KAJO_API_PORT"); v != "" {
		p, err := ParsePort(v)
		if err != nil {
			return c, fmt.Errorf("KAJO_API_PORT: %w", err)
		}
		c.Port = p
	}
	if v := getenv("KAJO_MAX_UPLOAD_MB"); v != "" {
		mb, err := strconv.ParseInt(v, 10, 64)
		if err != nil || mb <= 0 || mb > 1<<20 {
			return c, fmt.Errorf("KAJO_MAX_UPLOAD_MB: %q is not a size from 1 to %d", v, 1<<20)
		}
		c.MaxUploadBytes = mb << 20
	}
	if v := getenv("DOCKER_HOST"); v != "" {
		c.DockerHost = v
	}
	return c, nil
}

// ParsePort reads a TCP port from 1 to 65535.
func ParsePort(v string) (int, error) {
	p, err := strconv.Atoi(v)
	if err != nil || p < 1 || p > 65535 {
		return 0, fmt.Errorf("%q is not a port from 1 to 65535", v)
	}
	return p, nil
}

func (c Config) dbPath() string       { return filepath.Join(c.StateDir, "state.db") }
func (c Config) tlsDir() string       { return filepath.Join(c.StateDir, "tls") }
func (c Config) opsDir() string       { return filepath.Join(c.StateDir, "ops") }
func (c Config) buildsDir() string    { return filepath.Join(c.StateDir, "builds") }
func (c Config) snapshotsDir() string { return filepath.Join(c.StateDir, "snapshots") }

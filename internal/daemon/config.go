package daemon

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
)

// Config holds the daemon's settings. Defaults suit a production server;
// environment variables override them for tests and unusual layouts.
type Config struct {
	StateDir   string
	Listen     string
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
// reads environment variables.
func LoadConfig() Config {
	c := Config{
		StateDir:       "/var/lib/kajo",
		Listen:         ":7443",
		DockerHost:     "unix:///var/run/docker.sock",
		CaddySocketDir: "/run/kajo/caddy",
		MaxUploadBytes: 500 << 20,
		LogOutput:      os.Stdout,
	}
	if v := os.Getenv("KAJO_STATE_DIR"); v != "" {
		c.StateDir = v
	}
	if v := os.Getenv("KAJO_API_PORT"); v != "" {
		if _, err := strconv.Atoi(v); err == nil {
			c.Listen = ":" + v
		}
	}
	if v := os.Getenv("KAJO_MAX_UPLOAD_MB"); v != "" {
		if mb, err := strconv.ParseInt(v, 10, 64); err == nil && mb > 0 && mb <= 1<<20 {
			c.MaxUploadBytes = mb << 20
		}
	}
	if v := os.Getenv("DOCKER_HOST"); v != "" {
		c.DockerHost = v
	}
	return c
}

func (c Config) dbPath() string       { return filepath.Join(c.StateDir, "state.db") }
func (c Config) tlsDir() string       { return filepath.Join(c.StateDir, "tls") }
func (c Config) opsDir() string       { return filepath.Join(c.StateDir, "ops") }
func (c Config) buildsDir() string    { return filepath.Join(c.StateDir, "builds") }
func (c Config) snapshotsDir() string { return filepath.Join(c.StateDir, "snapshots") }

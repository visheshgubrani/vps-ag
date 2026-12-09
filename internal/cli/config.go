package cli

import (
	"io"
	"os"
	"path/filepath"
)

// Env is the process environment the CLI runs in. Tests build their own.
type Env struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
	// StdinTTY reports whether stdin is a terminal.
	StdinTTY bool
	// Connect is the KAJO_CONNECT value, if set.
	Connect string
	// ConfigDir is the kajo config directory (~/.config/kajo).
	ConfigDir string
	// SSH is the ssh program `server add` runs (C1).
	SSH string
	// Executable is this binary, which `server add` uploads and
	// `server install` installs.
	Executable string
	// Root reports whether the CLI runs as root.
	Root bool
}

// SystemEnv reads the real process environment. It is the only place the CLI
// reads environment variables.
func SystemEnv() Env {
	e := Env{
		Stdin:     os.Stdin,
		Stdout:    os.Stdout,
		Stderr:    os.Stderr,
		StdinTTY:  isTerminal(os.Stdin),
		Connect:   os.Getenv("KAJO_CONNECT"),
		ConfigDir: configDir(),
		SSH:       "ssh",
		Root:      os.Geteuid() == 0,
	}
	if exe, err := os.Executable(); err == nil {
		e.Executable = exe
	}
	return e
}

func configDir() string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "kajo")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".config", "kajo")
	}
	return filepath.Join(home, ".config", "kajo")
}

func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

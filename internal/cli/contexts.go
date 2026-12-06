package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"go.yaml.in/yaml/v3"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/secret"
)

const contextsFile = "contexts.yaml"

// contextEntry is one saved server. The token is stored in the clear in a
// 0600 file: headless agents and CI have no keychain.
type contextEntry struct {
	Name       string `yaml:"name"`
	Host       string `yaml:"host"`
	Port       int    `yaml:"port"`
	Pin        string `yaml:"pin_sha256"`
	Token      string `yaml:"token"`
	ServerID   string `yaml:"server_id,omitempty"`
	ServerName string `yaml:"server_name,omitempty"`
}

type contextsDoc struct {
	Current  string         `yaml:"current"`
	Contexts []contextEntry `yaml:"contexts"`
}

// target is the server a command talks to.
type target struct {
	name  string
	host  string
	port  int
	pin   string
	token secret.Value
}

func (e contextEntry) target() target {
	return target{name: e.Name, host: e.Host, port: e.Port, pin: e.Pin, token: secret.New(e.Token)}
}

func targetFromConnection(name string, c api.Connection) target {
	return target{name: name, host: c.Host, port: c.Port, pin: c.Pin, token: secret.New(c.Token)}
}

type contextStore struct {
	dir string
}

func (s contextStore) path() string { return filepath.Join(s.dir, contextsFile) }

func (s contextStore) load() (contextsDoc, error) {
	var doc contextsDoc
	b, err := os.ReadFile(s.path())
	if errors.Is(err, fs.ErrNotExist) {
		return doc, nil
	}
	if err != nil {
		return doc, fmt.Errorf("read contexts: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil && len(bytes.TrimSpace(b)) > 0 {
		return doc, fmt.Errorf("parse %s: %w", s.path(), err)
	}
	return doc, nil
}

// save writes doc atomically with mode 0600.
func (s contextStore) save(doc contextsDoc) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	b, err := yaml.Marshal(doc)
	if err != nil {
		return fmt.Errorf("encode contexts: %w", err)
	}
	tmp, err := os.CreateTemp(s.dir, ".contexts-*.yaml")
	if err != nil {
		return fmt.Errorf("write contexts: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write contexts: %w", err)
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write contexts: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write contexts: %w", err)
	}
	if err := os.Rename(tmp.Name(), s.path()); err != nil {
		return fmt.Errorf("write contexts: %w", err)
	}
	return nil
}

// upsert adds or replaces e and makes it current.
func (s contextStore) upsert(e contextEntry) error {
	doc, err := s.load()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(doc.Contexts, func(c contextEntry) bool { return c.Name == e.Name })
	if i >= 0 {
		doc.Contexts[i] = e
	} else {
		doc.Contexts = append(doc.Contexts, e)
	}
	doc.Current = e.Name
	return s.save(doc)
}

func noContextError() *api.Error {
	return api.Errorf(api.CodeNotFound, "no server selected").
		WithHint("add one with `kajo server add <ssh-target>` or `kajo context add -`, or set KAJO_CONNECT").
		WithNext("kajo server add <ssh-target>", "kajo context add -")
}

// resolveTarget picks the server: KAJO_CONNECT wins over the current context.
func resolveTarget(env Env, store contextStore) (target, error) {
	if env.Connect != "" {
		c, err := api.ParseConnection(env.Connect)
		if err != nil {
			return target{}, err
		}
		return targetFromConnection("KAJO_CONNECT", c), nil
	}
	doc, err := store.load()
	if err != nil {
		return target{}, err
	}
	for _, c := range doc.Contexts {
		if c.Name == doc.Current {
			return c.target(), nil
		}
	}
	return target{}, noContextError()
}

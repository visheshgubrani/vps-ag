package api

import (
	"bytes"
	"errors"
	"io"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// ManifestFile is the manifest's file name in an app's directory.
const ManifestFile = "kajo.yaml"

// ManifestSchema is the resolved manifest's schema version, stored with
// every release; every newer daemon reads every older one (D011, D029).
const ManifestSchema = 1

// Manifest defaults (C14).
const (
	DefaultHealthPath    = "/"
	DefaultHealthTimeout = 60 * time.Second
	DefaultMemoryBytes   = 512 << 20
	minMemoryBytes       = 16 << 20
	maxHealthTimeout     = 10 * time.Minute
)

// Manifest is kajo.yaml resolved and validated, with defaults filled in. It
// is frozen into each release as its config.
type Manifest struct {
	Version  int                `json:"version"`
	App      string             `json:"app"`
	Services map[string]Service `json:"services"`
}

// Service is one web service of a resolved manifest.
type Service struct {
	Build       Build    `json:"build"`
	Port        int      `json:"port"`
	Health      Health   `json:"health"`
	MemoryBytes int64    `json:"memory_bytes"`
	Domains     []string `json:"domains,omitempty"`
	// Hosts are the routes the daemon resolved at deploy time: the domains,
	// or the default sslip.io host when there are none (C15).
	Hosts []Host `json:"hosts,omitempty"`
}

// Build says how to build a service's image from the uploaded tree.
type Build struct {
	Context    string `json:"context"`
	Dockerfile string `json:"dockerfile"`
}

// Health is a service's HTTP health check.
type Health struct {
	Path           string `json:"path"`
	TimeoutSeconds int    `json:"timeout_seconds"`
}

// Host is one routed hostname.
type Host struct {
	Name string    `json:"name"`
	Kind RouteKind `json:"kind"`
}

// RouteKind says where a route's host came from.
type RouteKind string

// Route kinds.
const (
	RouteDefaultSslip RouteKind = "default_sslip"
	RouteCustom       RouteKind = "custom"
)

// ServiceNames returns the services in name order.
func (m Manifest) ServiceNames() []string {
	names := make([]string, 0, len(m.Services))
	for n := range m.Services {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// The YAML shape of kajo.yaml version 1. Fields are pointers or strings so
// defaults can be told apart from explicit values.
type manifestYAML struct {
	Version  int                    `yaml:"version"`
	App      string                 `yaml:"app"`
	Services map[string]serviceYAML `yaml:"services"`
}

type serviceYAML struct {
	Build   *buildYAML  `yaml:"build"`
	Port    int         `yaml:"port"`
	Health  *healthYAML `yaml:"health"`
	Memory  string      `yaml:"memory"`
	Domains []string    `yaml:"domains"`
}

type buildYAML struct {
	Context    string `yaml:"context"`
	Dockerfile string `yaml:"dockerfile"`
}

type healthYAML struct {
	Path    string `yaml:"path"`
	Timeout string `yaml:"timeout"`
}

var (
	nameRe         = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)
	unknownFieldRe = regexp.MustCompile(`line (\d+): field (\S+) not found`)
	memoryRe       = regexp.MustCompile(`^(\d+)\s*([kmg]?)(i?b?)$`)
	labelRe        = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// ParseManifest reads kajo.yaml version 1 and resolves it. Any problem is a
// manifest_invalid *Error naming the field.
func ParseManifest(data []byte) (Manifest, error) {
	var y manifestYAML
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&y); err != nil {
		if errors.Is(err, io.EOF) {
			return Manifest{}, invalid("the manifest is empty")
		}
		if m := unknownFieldRe.FindStringSubmatch(err.Error()); m != nil {
			return Manifest{}, invalid("unknown field %q on line %s", m[2], m[1])
		}
		return Manifest{}, invalid("%s", strings.TrimPrefix(err.Error(), "yaml: "))
	}
	if y.Version != 1 {
		return Manifest{}, invalid("version: must be 1, got %d", y.Version)
	}
	if !nameRe.MatchString(y.App) {
		return Manifest{}, invalid("app: %q must match [a-z0-9-]{1,40}", y.App)
	}
	if len(y.Services) == 0 {
		return Manifest{}, invalid("services: at least one service is required")
	}
	m := Manifest{Version: 1, App: y.App, Services: map[string]Service{}}
	seen := map[string]string{}
	for name, s := range y.Services {
		if !nameRe.MatchString(name) {
			return Manifest{}, invalid("services: name %q must match [a-z0-9-]{1,40}", name)
		}
		svc, err := resolveService(name, s)
		if err != nil {
			return Manifest{}, err
		}
		for _, d := range svc.Domains {
			if other, ok := seen[d]; ok {
				return Manifest{}, invalid("services.%s.domains: %s is also a domain of %s", name, d, other)
			}
			seen[d] = name
		}
		m.Services[name] = svc
	}
	return m, nil
}

func resolveService(name string, s serviceYAML) (Service, error) {
	field := "services." + name
	svc := Service{
		Build:       Build{Context: ".", Dockerfile: "Dockerfile"},
		Port:        s.Port,
		Health:      Health{Path: DefaultHealthPath, TimeoutSeconds: int(DefaultHealthTimeout / time.Second)},
		MemoryBytes: DefaultMemoryBytes,
	}
	if s.Build != nil {
		if s.Build.Context != "" {
			svc.Build.Context = s.Build.Context
		}
		if s.Build.Dockerfile != "" {
			svc.Build.Dockerfile = s.Build.Dockerfile
		}
	}
	for _, p := range []struct{ field, value string }{
		{field + ".build.context", svc.Build.Context},
		{field + ".build.dockerfile", svc.Build.Dockerfile},
	} {
		if p.value != "." && !localPath(p.value) {
			return Service{}, invalid("%s: %q must be a relative path inside the app directory", p.field, p.value)
		}
	}
	svc.Build.Context = path.Clean(svc.Build.Context)
	svc.Build.Dockerfile = path.Clean(svc.Build.Dockerfile)
	if s.Port < 1 || s.Port > 65535 {
		return Service{}, invalid("%s.port: required, between 1 and 65535", field)
	}
	if s.Health != nil {
		if s.Health.Path != "" {
			if !strings.HasPrefix(s.Health.Path, "/") {
				return Service{}, invalid("%s.health.path: %q must start with /", field, s.Health.Path)
			}
			svc.Health.Path = s.Health.Path
		}
		if s.Health.Timeout != "" {
			d, err := time.ParseDuration(s.Health.Timeout)
			if err != nil || d < time.Second || d > maxHealthTimeout {
				return Service{}, invalid("%s.health.timeout: %q must be a duration from 1s to 10m, such as 60s", field, s.Health.Timeout)
			}
			svc.Health.TimeoutSeconds = int(d / time.Second)
		}
	}
	if s.Memory != "" {
		b, ok := parseMemory(s.Memory)
		if !ok || b < minMemoryBytes {
			return Service{}, invalid("%s.memory: %q must be a size of at least 16M, such as 512M or 1G", field, s.Memory)
		}
		svc.MemoryBytes = b
	}
	for _, d := range s.Domains {
		host := strings.ToLower(strings.TrimSuffix(d, "."))
		if !ValidHostname(host) {
			return Service{}, invalid("%s.domains: %q is not a valid hostname", field, d)
		}
		if slices.Contains(svc.Domains, host) {
			return Service{}, invalid("%s.domains: %q is listed twice", field, d)
		}
		svc.Domains = append(svc.Domains, host)
	}
	return svc, nil
}

func localPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, `\`) {
		return false
	}
	c := path.Clean(p)
	return c != ".." && !strings.HasPrefix(c, "../")
}

// parseMemory reads sizes like 512M, 1G, 256MiB or a plain byte count.
// Units are binary.
func parseMemory(s string) (int64, bool) {
	m := memoryRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(s)))
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, false
	}
	shift := map[string]uint{"": 0, "k": 10, "m": 20, "g": 30}[m[2]]
	if m[2] == "" && m[3] != "" && m[3] != "b" {
		return 0, false
	}
	if n > (1<<62)>>shift {
		return 0, false
	}
	return n << shift, true
}

// ValidHostname reports whether h is a lowercase DNS name of at least two
// labels that is not an IP address.
func ValidHostname(h string) bool {
	if len(h) == 0 || len(h) > 253 {
		return false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return false
	}
	labels := strings.Split(h, ".")
	if len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if !labelRe.MatchString(l) {
			return false
		}
	}
	return true
}

func invalid(format string, args ...any) *Error {
	return Errorf(CodeManifestInvalid, "kajo.yaml: "+format, args...).
		WithHint("fix kajo.yaml; see examples/hello/kajo.yaml for the format")
}

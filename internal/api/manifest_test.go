package api_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/visheshgubrani/kajo/internal/api"
)

func TestParseManifestDefaults(t *testing.T) {
	t.Parallel()
	m, err := api.ParseManifest([]byte("version: 1\napp: hello\nservices:\n  web:\n    port: 8080\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := api.Manifest{Version: 1, App: "hello", Services: map[string]api.Service{
		"web": {
			Build:       api.Build{Context: ".", Dockerfile: "Dockerfile"},
			Port:        8080,
			Health:      api.Health{Path: "/", TimeoutSeconds: 60},
			MemoryBytes: 512 << 20,
		},
	}}
	if diff := cmp.Diff(want, m); diff != "" {
		t.Errorf("manifest (-want +got):\n%s", diff)
	}
}

func TestParseManifestFull(t *testing.T) {
	t.Parallel()
	m, err := api.ParseManifest([]byte(`version: 1
app: shop
services:
  web:
    build: {context: ./site, dockerfile: deploy/Dockerfile}
    port: 3000
    health: {path: /healthz, timeout: 2m}
    memory: 1G
    domains: [Shop.Example.com, www.example.com.]
`))
	if err != nil {
		t.Fatal(err)
	}
	want := api.Service{
		Build:       api.Build{Context: "site", Dockerfile: "deploy/Dockerfile"},
		Port:        3000,
		Health:      api.Health{Path: "/healthz", TimeoutSeconds: 120},
		MemoryBytes: 1 << 30,
		Domains:     []string{"shop.example.com", "www.example.com"},
	}
	if diff := cmp.Diff(want, m.Services["web"]); diff != "" {
		t.Errorf("service (-want +got):\n%s", diff)
	}
}

func TestParseManifestRejects(t *testing.T) {
	t.Parallel()
	base := "version: 1\napp: hello\nservices:\n  web:\n    port: 8080\n"
	for name, tc := range map[string]struct{ yaml, mention string }{
		"unknown field":       {base + "    replicas: 3\n", `"replicas"`},
		"unknown top field":   {"versoin: 1\n" + base, `"versoin"`},
		"empty":               {"", "empty"},
		"wrong version":       {strings.Replace(base, "version: 1", "version: 2", 1), "version"},
		"bad app name":        {strings.Replace(base, "app: hello", "app: Hello_World", 1), "app"},
		"long app name":       {strings.Replace(base, "app: hello", "app: "+strings.Repeat("a", 41), 1), "app"},
		"bad service name":    {strings.Replace(base, "  web:", "  Web:", 1), "Web"},
		"no services":         {"version: 1\napp: hello\n", "services"},
		"no port":             {strings.Replace(base, "    port: 8080\n", "    memory: 1G\n", 1), "port"},
		"escaping context":    {base + "    build: {context: ../other}\n", "context"},
		"absolute dockerfile": {base + "    build: {dockerfile: /etc/Dockerfile}\n", "dockerfile"},
		"bad health path":     {base + "    health: {path: healthz}\n", "health.path"},
		"bad timeout":         {base + "    health: {timeout: forever}\n", "timeout"},
		"tiny memory":         {base + "    memory: 1M\n", "memory"},
		"bad memory":          {base + "    memory: lots\n", "memory"},
		"ip domain":           {base + "    domains: [203.0.113.7]\n", "domains"},
		"single label":        {base + "    domains: [localhost]\n", "domains"},
		"wildcard":            {base + "    domains: ['*.example.com']\n", "domains"},
		"duplicate domain":    {base + "    domains: [a.example.com, a.example.com]\n", "twice"},
	} {
		_, err := api.ParseManifest([]byte(tc.yaml))
		var apiErr *api.Error
		if !errors.As(err, &apiErr) || apiErr.Code != api.CodeManifestInvalid {
			t.Errorf("%s: err = %v, want manifest_invalid", name, err)
			continue
		}
		if !strings.Contains(apiErr.Message, tc.mention) {
			t.Errorf("%s: message %q does not mention %s", name, apiErr.Message, tc.mention)
		}
	}
}

func TestDomainSharedAcrossServicesRejected(t *testing.T) {
	t.Parallel()
	_, err := api.ParseManifest([]byte(`version: 1
app: shop
services:
  web: {port: 80, domains: [a.example.com]}
  api: {port: 81, domains: [a.example.com]}
`))
	if err == nil || !strings.Contains(err.Error(), "a.example.com") {
		t.Errorf("err = %v, want a duplicate-domain error", err)
	}
}

func TestExampleManifestParses(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "hello", "kajo.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := api.ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if m.App != "hello" || m.Services["web"].Port != 8080 || m.Services["web"].MemoryBytes != 64<<20 {
		t.Errorf("manifest = %+v", m)
	}
}

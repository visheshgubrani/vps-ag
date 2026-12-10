package caddy_test

import (
	"bytes"
	"encoding/json/jsontext"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/visheshgubrani/kajo/internal/caddy"
	"github.com/visheshgubrani/kajo/internal/docker"
)

var update = flag.Bool("update", false, "rewrite golden files")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	pretty := jsontext.Value(bytes.Clone(got))
	if err := pretty.Indent(); err != nil {
		t.Fatal(err)
	}
	pretty = append(pretty, '\n')
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, pretty, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path) //nolint:gosec // path is a fixed testdata name
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(string(want), string(pretty)); diff != "" {
		t.Errorf("%s mismatch (-want +got):\n%s", name, diff)
	}
}

func TestRenderGolden(t *testing.T) {
	routes := []caddy.Route{
		{Host: "web.shop.203-0-113-7.sslip.io", Dial: docker.UpstreamAlias("019af0c2-6a51-7c3e-9f00-1a2b3c4d5e6f", "web") + ":8080"},
		{Host: "blog.example.com", Dial: docker.UpstreamAlias("019af0c3-0000-7000-8000-00000000abcd", "web") + ":3000"},
	}
	got, err := caddy.Render(routes, caddy.RenderOptions{AdminListen: "unix//run/kajo-admin/admin.sock|0600"})
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "routes.json", got)

	empty, err := caddy.Render(nil, caddy.RenderOptions{AdminListen: "unix//run/kajo-admin/admin.sock|0600", InternalIssuer: true})
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "empty_internal.json", empty)
}

func TestRenderRejects(t *testing.T) {
	opt := caddy.RenderOptions{AdminListen: "unix//a.sock|0600"}
	for name, routes := range map[string][]caddy.Route{
		"duplicate host": {{Host: "a.test", Dial: "x:1"}, {Host: "a.test", Dial: "y:1"}},
		"empty dial":     {{Host: "a.test"}},
	} {
		if _, err := caddy.Render(routes, opt); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	if _, err := caddy.Render(nil, caddy.RenderOptions{}); err == nil {
		t.Error("no admin listen: want error")
	}
}

func TestUpstreamAlias(t *testing.T) {
	got := docker.UpstreamAlias("019af0c2-6a51-7c3e-9f00-1a2b3c4d5e6f", "web")
	if want := "k7c3e9f001a2b3c4d5e6f-web"; got != want {
		t.Errorf("alias = %q, want %q", got, want)
	}
	long := docker.UpstreamAlias("019af0c2-6a51-7c3e-9f00-1a2b3c4d5e6f", string(bytes.Repeat([]byte("s"), 40)))
	if len(long) > 63 {
		t.Errorf("alias for a 40-char service is %d chars, want <= 63", len(long))
	}
}

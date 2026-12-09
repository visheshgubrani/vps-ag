package deploy_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/deploy"
	"github.com/visheshgubrani/kajo/internal/ops"
	"github.com/visheshgubrani/kajo/internal/store"
)

const manifest = "version: 1\napp: hello\nservices:\n  web:\n    port: 8080\n"

type entry struct {
	name, body, link string
	kind             byte
}

func tarball(t *testing.T, entries ...entry) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		kind := e.kind
		if kind == 0 {
			kind = tar.TypeReg
		}
		hdr := &tar.Header{Name: e.name, Typeflag: kind, Mode: 0o644, Size: int64(len(e.body)), Linkname: e.link}
		if kind != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if kind == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}

func dockerfile() entry { return entry{name: "Dockerfile", body: "FROM scratch\n"} }

type harness struct {
	st      *store.Store
	svc     *deploy.Service
	workDir string
}

func newHarness(t *testing.T, maxUpload int64) *harness {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(t.Context(), store.Options{Path: filepath.Join(dir, "state.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if _, err := st.EnsureServer(t.Context(), "test"); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	runner := ops.New(ops.Config{Store: st, LogDir: filepath.Join(dir, "ops"), Logger: log})
	h := &harness{st: st, workDir: filepath.Join(dir, "builds")}
	h.svc = deploy.New(deploy.Config{Store: st, Runner: runner, Logger: log, WorkDir: h.workDir, MaxUpload: maxUpload})
	return h
}

func (h *harness) accept(t *testing.T, req deploy.Request) error {
	t.Helper()
	if req.App == "" {
		req.App = "hello"
	}
	if req.Env == "" {
		req.Env = "production"
	}
	if req.Manifest == nil {
		req.Manifest = []byte(manifest)
	}
	if req.PublicIP == "" {
		req.PublicIP = "203.0.113.7"
	}
	_, err := h.svc.Accept(t.Context(), req)
	return err
}

func wantCode(t *testing.T, name string, err error, code api.Code, mention string) {
	t.Helper()
	apiErr, ok := errors.AsType[*api.Error](err)
	if !ok || apiErr.Code != code {
		t.Errorf("%s: err = %v, want %s", name, err, code)
		return
	}
	if !strings.Contains(apiErr.Message, mention) {
		t.Errorf("%s: message %q does not mention %q", name, apiErr.Message, mention)
	}
}

func TestAcceptRejectsBeforeAnyBuild(t *testing.T) {
	t.Parallel()
	h := newHarness(t, 1<<20)
	big := make([]byte, 2<<20)
	_, _ = rand.Read(big)
	for name, tc := range map[string]struct {
		req     deploy.Request
		code    api.Code
		mention string
	}{
		"staging env":     {deploy.Request{Env: "staging", Source: tarball(t, dockerfile())}, api.CodeEnvUnsupported, "staging"},
		"unknown field":   {deploy.Request{Manifest: []byte(manifest + "    replicas: 2\n"), Source: tarball(t, dockerfile())}, api.CodeManifestInvalid, "replicas"},
		"app mismatch":    {deploy.Request{App: "other", Source: tarball(t, dockerfile())}, api.CodeManifestInvalid, "other"},
		"private ip":      {deploy.Request{PublicIP: "10.0.0.5", Source: tarball(t, dockerfile())}, api.CodePublicIPUnknown, "10.0.0.5"},
		"tailscale ip":    {deploy.Request{PublicIP: "100.101.102.103", Source: tarball(t, dockerfile())}, api.CodePublicIPUnknown, "100.101.102.103"},
		"oversized":       {deploy.Request{Source: tarball(t, dockerfile(), entry{name: "big.bin", body: string(big)})}, api.CodeUploadTooLarge, "1 MB"},
		"not gzip":        {deploy.Request{Source: strings.NewReader("plain text")}, api.CodeUploadInvalid, "gzipped"},
		"dotdot":          {deploy.Request{Source: tarball(t, dockerfile(), entry{name: "../evil", body: "x"})}, api.CodeUploadInvalid, "../evil"},
		"absolute":        {deploy.Request{Source: tarball(t, dockerfile(), entry{name: "/etc/evil", body: "x"})}, api.CodeUploadInvalid, "/etc/evil"},
		"symlink out":     {deploy.Request{Source: tarball(t, dockerfile(), entry{name: "lib", link: "../../etc", kind: tar.TypeSymlink})}, api.CodeUploadInvalid, "lib"},
		"absolute link":   {deploy.Request{Source: tarball(t, dockerfile(), entry{name: "lib", link: "/etc", kind: tar.TypeSymlink})}, api.CodeUploadInvalid, "lib"},
		"hardlink out":    {deploy.Request{Source: tarball(t, dockerfile(), entry{name: "pw", link: "../../etc/passwd", kind: tar.TypeLink})}, api.CodeUploadInvalid, "pw"},
		"device":          {deploy.Request{Source: tarball(t, dockerfile(), entry{name: "null", kind: tar.TypeChar})}, api.CodeUploadInvalid, "null"},
		"no dockerfile":   {deploy.Request{Source: tarball(t, entry{name: "index.html", body: "hi"})}, api.CodeManifestInvalid, "Dockerfile"},
		"duplicate entry": {deploy.Request{Source: tarball(t, dockerfile(), dockerfile())}, api.CodeUploadInvalid, "twice"},
	} {
		wantCode(t, name, h.accept(t, tc.req), tc.code, tc.mention)
	}
	// Nothing was left behind, and no operation or environment exists.
	if left, _ := os.ReadDir(h.workDir); len(left) != 0 {
		t.Errorf("rejected uploads left %d dirs", len(left))
	}
	if envs, _ := h.st.Environments(t.Context()); len(envs) != 0 {
		t.Errorf("a rejected deploy created %d environments", len(envs))
	}
}

func TestAcceptRejectsTakenDomain(t *testing.T) {
	t.Parallel()
	h := newHarness(t, 1<<20)
	op, err := h.st.StartOp(t.Context(), store.NewOp{Kind: api.OpDeploy, App: "shop", Env: "production", CreateEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	r, err := h.st.InsertRelease(t.Context(), store.NewRelease{EnvID: op.EnvID, OpID: op.ID, Images: map[string]string{}, Config: "{}", ConfigSchema: 1, Source: "upload"})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.SwitchRelease(t.Context(), op.EnvID, r.ID, op.ID,
		[]store.Route{{Host: "shop.example.com", Service: "web", Kind: api.RouteCustom, Port: 80}}); err != nil {
		t.Fatal(err)
	}
	err = h.accept(t, deploy.Request{
		Manifest: []byte(manifest + "    domains: [shop.example.com]\n"),
		Source:   tarball(t, dockerfile()),
	})
	wantCode(t, "domain taken", err, api.CodeDomainTaken, "shop/production")
}

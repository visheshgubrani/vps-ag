package daemon_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/json/v2"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/visheshgubrani/kajo/internal/api"
)

const helloManifest = "version: 1\napp: hello\nservices:\n  web:\n    port: 8080\n"

func source(t *testing.T, name string, size int) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(size), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, size)
	_, _ = rand.Read(data) // incompressible, so the upload is really this large
	_, _ = tw.Write(data)
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

type part struct{ name, value string }

func (e *env) postDeploy(t *testing.T, path string, parts []part) (int, api.Error) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for _, p := range parts {
		w, err := mw.CreateFormField(p.name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(p.value))
	}
	_ = mw.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.url+path, &body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+e.token.Reveal())
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var apiErr api.Error
	_ = json.UnmarshalRead(resp.Body, &apiErr)
	return resp.StatusCode, apiErr
}

func TestDeployRequestErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	good := string(source(t, "Dockerfile", 10))
	path := "/v1/apps/hello/envs/production/deploys"
	for name, tc := range map[string]struct {
		path   string
		parts  []part
		status int
		code   api.Code
	}{
		"other env": {
			"/v1/apps/hello/envs/staging/deploys",
			[]part{{"manifest", helloManifest}, {"source", good}},
			400, api.CodeEnvUnsupported,
		},
		"no manifest": {path, []part{{"source", good}}, 400, api.CodeManifestMissing},
		"unknown field": {
			path,
			[]part{{"manifest", helloManifest + "    replicas: 2\n"}, {"source", good}},
			400, api.CodeManifestInvalid,
		},
		"no source":   {path, []part{{"manifest", helloManifest}}, 400, api.CodeUploadInvalid},
		"bad part":    {path, []part{{"manifest", helloManifest}, {"secrets", "x"}}, 400, api.CodeUploadInvalid},
		"escape":      {path, []part{{"manifest", helloManifest}, {"public_ip", "203.0.113.7"}, {"source", string(source(t, "../evil", 1))}}, 400, api.CodeUploadInvalid},
		"oversized":   {path, []part{{"manifest", helloManifest}, {"public_ip", "203.0.113.7"}, {"source", string(source(t, "big", 3<<20))}}, 413, api.CodeUploadTooLarge},
		"private ip":  {path, []part{{"manifest", helloManifest}, {"public_ip", "192.168.1.10"}, {"source", good}}, 400, api.CodePublicIPUnknown},
		"bad git sha": {path, []part{{"manifest", helloManifest}, {"git_sha", "main; rm -rf"}, {"source", good}}, 400, api.CodeManifestInvalid},
	} {
		status, apiErr := e.postDeploy(t, tc.path, tc.parts)
		if status != tc.status || apiErr.Code != tc.code {
			t.Errorf("%s: %d %s (%s), want %d %s", name, status, apiErr.Code, apiErr.Message, tc.status, tc.code)
		}
	}
}

func TestDeployRequiresToken(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.url+"/v1/apps/hello/envs/production/deploys", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", resp.StatusCode)
	}
}

func TestLogsQueryErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for name, q := range map[string]string{
		"bad since":      "since=yesterday",
		"bad lines":      "lines=0",
		"bad grep":       "grep=%28unclosed",
		"bad follow":     "follow=maybe",
		"cursor+follow":  "follow=true&cursor=2026-12-09T00:00:00Z",
		"huge grep":      "grep=" + strings.Repeat("a", 2000),
		"non-number cap": "lines=ten",
	} {
		status, _, body := e.get(t, "/v1/apps/hello/envs/production/logs?"+q, e.token.Reveal())
		var apiErr api.Error
		_ = json.Unmarshal(body, &apiErr)
		if status != http.StatusBadRequest || apiErr.Code != api.CodeMissingFlag {
			t.Errorf("%s: %d %s", name, status, body)
		}
	}
}

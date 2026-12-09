package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/visheshgubrani/kajo/internal/api"
)

func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func mustManifest(t *testing.T, yaml string) api.Manifest {
	t.Helper()
	m, err := api.ParseManifest([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

const twoContexts = `version: 1
app: shop
services:
  web: {port: 80}
  api: {port: 81, build: {context: api}}
`

func TestSourceFilesOutsideGit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{
		"kajo.yaml":         twoContexts,
		"Dockerfile":        "FROM scratch",
		".dockerignore":     "node_modules\n*.log\nDockerfile\nkajo.yaml\n",
		"index.html":        "hi",
		"debug.log":         "noise",
		"node_modules/a.js": "x",
		"api/Dockerfile":    "FROM scratch",
		"api/.dockerignore": "secret.txt\n",
		"api/main.go":       "package main",
		"api/secret.txt":    "nope",
		"api/debug.log":     "kept",
		".git-like/file":    "kept",
	})
	got, err := sourceFiles(t.Context(), dir, mustManifest(t, twoContexts))
	if err != nil {
		t.Fatal(err)
	}
	// api/ is also inside the root context, whose .dockerignore matches
	// neither api/secret.txt nor api/debug.log (*.log matches only at the
	// top), so both are sent for the web build.
	want := []string{
		".dockerignore", ".git-like/file", "Dockerfile", "api/.dockerignore", "api/Dockerfile",
		"api/debug.log", "api/main.go", "api/secret.txt", "index.html", "kajo.yaml",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("files (-want +got):\n%s", diff)
	}
}

func TestSourceFilesFollowGit(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	m := "version: 1\napp: hello\nservices:\n  web: {port: 80}\n"
	writeTree(t, dir, map[string]string{
		"kajo.yaml":     m,
		"Dockerfile":    "FROM scratch",
		".gitignore":    "dist/\n.env\n",
		".dockerignore": "README.md\n",
		"README.md":     "docs",
		"dist/app.js":   "built",
		".env":          "SECRET=1",
		"src/main.go":   "package main",
		"untracked.txt": "new",
	})
	git := func(args ...string) {
		t.Helper()
		//nolint:gosec // test-controlled arguments
		cmd := exec.CommandContext(t.Context(), "git", append([]string{
			"-C", dir,
			"-c", "user.email=test@example.invalid", "-c", "user.name=test", "-c", "commit.gpgsign=false",
		}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	git("add", "kajo.yaml", "Dockerfile", ".gitignore", ".dockerignore", "README.md", "src/main.go")
	git("commit", "-q", "-m", "init")
	got, err := sourceFiles(t.Context(), dir, mustManifest(t, m))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{".dockerignore", ".gitignore", "Dockerfile", "kajo.yaml", "src/main.go", "untracked.txt"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("files (-want +got):\n%s", diff)
	}
	if sha := gitHEAD(t.Context(), dir); len(sha) != 40 {
		t.Errorf("HEAD = %q", sha)
	}
}

func TestWriteSourceRoundTrip(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"a/b.txt": "bee", "c.txt": "see"})
	if err := os.Symlink("b.txt", filepath.Join(dir, "a", "link")); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := writeSource(&buf, dir, []string{"a/b.txt", "a/link", "c.txt"}); err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	got := map[string]string{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if hdr.Typeflag == tar.TypeSymlink {
			got[hdr.Name] = "-> " + hdr.Linkname
			continue
		}
		b, _ := io.ReadAll(tr)
		got[hdr.Name] = string(b)
	}
	want := map[string]string{"a/b.txt": "bee", "a/link": "-> b.txt", "c.txt": "see"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("tar (-want +got):\n%s", diff)
	}
}

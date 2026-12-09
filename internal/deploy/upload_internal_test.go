package deploy

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func tarOf(t *testing.T, hdrs ...*tar.Header) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, h := range hdrs {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write(bytes.Repeat([]byte("a"), int(h.Size))); err != nil {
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

func TestExtractKeepsLinksInsideTree(t *testing.T) {
	t.Parallel()
	buf := tarOf(t,
		&tar.Header{Name: "docker/real", Typeflag: tar.TypeReg, Mode: 0o644, Size: 3},
		&tar.Header{Name: "docker/Dockerfile", Typeflag: tar.TypeSymlink, Linkname: "real"},
		&tar.Header{Name: "web/assets", Typeflag: tar.TypeSymlink, Linkname: "../docker"},
		&tar.Header{Name: "web/copy", Typeflag: tar.TypeLink, Linkname: "docker/real"},
	)
	dir := t.TempDir()
	if err := extract(buf, dir, 1<<20); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"docker/Dockerfile", "web/assets/real", "web/copy"} {
		b, err := os.ReadFile(filepath.Join(dir, p)) //nolint:gosec // test temp dir
		if err != nil || string(b) != "aaa" {
			t.Errorf("%s = %q, %v", p, b, err)
		}
	}
}

func TestExtractRefusesWriteThroughEscapingLink(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	tree := filepath.Join(outside, "tree")
	if err := os.Mkdir(tree, 0o700); err != nil {
		t.Fatal(err)
	}
	// Each link passes the per-entry check ("d/l1" → ".." stays in the tree;
	// "x" → "d/l1/.." looks like "d"), but together "x" resolves to the
	// tree's parent. Only os.Root can catch the write through it.
	buf := tarOf(t,
		&tar.Header{Name: "d/", Typeflag: tar.TypeDir, Mode: 0o755},
		&tar.Header{Name: "d/l1", Typeflag: tar.TypeSymlink, Linkname: ".."},
		&tar.Header{Name: "x", Typeflag: tar.TypeSymlink, Linkname: "d/l1/.."},
		&tar.Header{Name: "x/evil", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1},
	)
	err := extract(buf, tree, 1<<20)
	if err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("err = %v, want an escape rejection", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "evil")); err == nil {
		t.Error("a file was written outside the tree")
	}
}

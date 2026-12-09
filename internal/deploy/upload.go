package deploy

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/visheshgubrani/kajo/internal/api"
)

// errTooLarge marks a read past the upload limit.
var errTooLarge = errors.New("upload too large")

// limitReader fails with errTooLarge once more than n bytes are read.
type limitReader struct {
	r io.Reader
	n int64
}

func (l *limitReader) Read(p []byte) (int, error) {
	if l.n < 0 {
		return 0, errTooLarge
	}
	if int64(len(p)) > l.n+1 {
		p = p[:l.n+1]
	}
	n, err := l.r.Read(p)
	l.n -= int64(n)
	if l.n < 0 {
		return n, errTooLarge
	}
	return n, err
}

// expandFactor bounds the unpacked size relative to the upload limit, so a
// small gzip bomb can't fill the disk.
const expandFactor = 4

// extract unpacks a gzipped tar into dir. Every write goes through an
// os.Root, and entries that escape the build context are rejected (C17).
func extract(src io.Reader, dir string, limit int64) error {
	gz, err := gzip.NewReader(&limitReader{r: src, n: limit})
	if err != nil {
		return uploadError(err, limit, "the upload is not a gzipped tar")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open upload dir: %w", err)
	}
	defer root.Close()
	unpacked := &limitReader{r: gz, n: limit * expandFactor}
	tr := tar.NewReader(unpacked)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return uploadError(err, limit, "the upload is not a valid tar")
		}
		if err := extractEntry(root, tr, hdr); err != nil {
			return uploadError(err, limit, "")
		}
	}
}

func extractEntry(root *os.Root, tr *tar.Reader, hdr *tar.Header) error {
	name := path.Clean(hdr.Name)
	if name == "." {
		return nil
	}
	if !filepath.IsLocal(name) {
		return invalidUpload("entry %q escapes the build context", hdr.Name)
	}
	if dir := path.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return mapRootErr(err, hdr.Name)
		}
	}
	switch hdr.Typeflag {
	case tar.TypeDir:
		return mapRootErr(root.MkdirAll(name, 0o755), hdr.Name)
	case tar.TypeReg:
		mode := fs.FileMode(hdr.Mode&0o777) | 0o600
		f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return mapRootErr(err, hdr.Name)
		}
		_, err = io.Copy(f, tr)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return err
	case tar.TypeSymlink:
		target := hdr.Linkname
		//nolint:gosec // G305: this is the traversal check
		if path.IsAbs(target) || !filepath.IsLocal(path.Join(path.Dir(name), target)) {
			return invalidUpload("symlink %q points outside the build context", hdr.Name)
		}
		return mapRootErr(root.Symlink(target, name), hdr.Name)
	case tar.TypeLink:
		target := path.Clean(hdr.Linkname)
		if !filepath.IsLocal(target) {
			return invalidUpload("hard link %q points outside the build context", hdr.Name)
		}
		return mapRootErr(root.Link(target, name), hdr.Name)
	default:
		return invalidUpload("entry %q has an unsupported type", hdr.Name)
	}
}

// mapRootErr reports an os.Root escape (such as a write through a symlink
// that leads outside) as upload_invalid.
func mapRootErr(err error, name string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, fs.ErrExist) {
		return invalidUpload("entry %q appears twice", name)
	}
	// os.Root's escape error is unexported; its text is stable.
	if strings.Contains(err.Error(), "path escapes from parent") {
		return invalidUpload("entry %q escapes the build context", name)
	}
	return err
}

func uploadError(err error, limit int64, what string) error {
	if errors.Is(err, errTooLarge) {
		return api.Errorf(api.CodeUploadTooLarge, "the upload is over %d MB", limit>>20).
			WithHint("add large files and build output to .dockerignore")
	}
	if _, ok := errors.AsType[*api.Error](err); ok {
		return err
	}
	if what == "" {
		return err
	}
	return invalidUpload("%s", what)
}

func invalidUpload(format string, args ...any) *api.Error {
	return api.Errorf(api.CodeUploadInvalid, format, args...)
}

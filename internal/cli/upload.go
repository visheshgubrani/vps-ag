package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/moby/patternmatcher"
	"github.com/moby/patternmatcher/ignorefile"

	"github.com/visheshgubrani/kajo/internal/api"
)

// sourceFiles lists the files `kajo deploy` uploads from dir, slash-separated
// and sorted (C12): what git would track (every file, outside a git
// checkout), minus each service context's .dockerignore matches. kajo.yaml
// and each service's Dockerfile are always sent.
func sourceFiles(ctx context.Context, dir string, m api.Manifest) ([]string, error) {
	files, err := gitFiles(ctx, dir)
	if errors.Is(err, errNotGit) {
		files, err = walkFiles(dir)
	}
	if err != nil {
		return nil, err
	}
	type svcCtx struct {
		dir string
		pm  *patternmatcher.PatternMatcher
	}
	keep := map[string]bool{api.ManifestFile: true}
	var ctxs []svcCtx
	for _, name := range m.ServiceNames() {
		b := m.Services[name].Build
		keep[path.Join(b.Context, b.Dockerfile)] = true
		pm, err := dockerignore(filepath.Join(dir, filepath.FromSlash(b.Context)))
		if err != nil {
			return nil, err
		}
		ctxs = append(ctxs, svcCtx{dir: b.Context, pm: pm})
	}
	var out []string
	for _, f := range files {
		if keep[f] {
			out = append(out, f)
			continue
		}
		for _, c := range ctxs {
			rel, ok := underDir(f, c.dir)
			if !ok {
				continue
			}
			if c.pm == nil || rel == ".dockerignore" {
				out = append(out, f)
				break
			}
			ignored, err := c.pm.MatchesOrParentMatches(filepath.FromSlash(rel))
			if err != nil {
				return nil, fmt.Errorf("match .dockerignore: %w", err)
			}
			if !ignored {
				out = append(out, f)
				break
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

func underDir(f, dir string) (string, bool) {
	if dir == "." {
		return f, true
	}
	return strings.CutPrefix(f, dir+"/")
}

func dockerignore(dir string) (*patternmatcher.PatternMatcher, error) {
	f, err := os.Open(filepath.Join(dir, ".dockerignore")) //nolint:gosec // the user's app directory
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read .dockerignore: %w", err)
	}
	defer f.Close()
	patterns, err := ignorefile.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("read .dockerignore: %w", err)
	}
	return patternmatcher.New(patterns)
}

var errNotGit = errors.New("not a git checkout")

// gitFiles lists tracked and untracked-but-not-ignored files under dir,
// exactly as git sees them, including nested and global ignores.
func gitFiles(ctx context.Context, dir string) ([]string, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return nil, errNotGit
	}
	//nolint:gosec // fixed binary; dir is an argument, never shell-parsed
	if err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--is-inside-work-tree").Run(); err != nil {
		return nil, errNotGit
	}
	var stdout, stderr bytes.Buffer
	//nolint:gosec // fixed binary; dir is an argument, never shell-parsed
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git ls-files: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var files []string
	for f := range strings.SplitSeq(stdout.String(), "\x00") {
		if f == "" {
			continue
		}
		// Deleted but not yet committed files are still listed as cached.
		if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(f))); err != nil {
			continue
		}
		files = append(files, f)
	}
	return files, nil
}

func walkFiles(dir string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list files: %w", err)
	}
	return files, nil
}

// gitHEAD returns the commit checked out in dir, or "" outside git.
func gitHEAD(ctx context.Context, dir string) string {
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "HEAD").Output() //nolint:gosec // fixed binary; dir is an argument
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// writeSource writes files from dir to w as a gzipped tar. Symlinks are sent
// as links; the daemon rejects any that point outside the tree.
func writeSource(w io.Writer, dir string, files []string) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		if err := addFile(tw, dir, f); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("write upload: %w", err)
	}
	if err := gz.Close(); err != nil {
		return fmt.Errorf("write upload: %w", err)
	}
	return nil
}

func addFile(tw *tar.Writer, dir, f string) error {
	p := filepath.Join(dir, filepath.FromSlash(f))
	st, err := os.Lstat(p)
	if err != nil {
		return fmt.Errorf("read %s: %w", f, err)
	}
	link := ""
	if st.Mode()&fs.ModeSymlink != 0 {
		if link, err = os.Readlink(p); err != nil {
			return fmt.Errorf("read %s: %w", f, err)
		}
	} else if !st.Mode().IsRegular() {
		return nil // sockets, devices and the like are not source
	}
	hdr, err := tar.FileInfoHeader(st, link)
	if err != nil {
		return fmt.Errorf("read %s: %w", f, err)
	}
	hdr.Name = f
	hdr.Uid, hdr.Gid, hdr.Uname, hdr.Gname = 0, 0, "", ""
	if err := tw.WriteHeader(hdr); err != nil {
		return fmt.Errorf("write upload: %w", err)
	}
	if link != "" {
		return nil
	}
	src, err := os.Open(p) //nolint:gosec // a listed file of the user's app directory
	if err != nil {
		return fmt.Errorf("read %s: %w", f, err)
	}
	defer src.Close()
	if _, err := io.Copy(tw, src); err != nil {
		return fmt.Errorf("upload %s: %w", f, err)
	}
	return nil
}

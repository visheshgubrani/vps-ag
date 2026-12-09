package install_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/install"
)

// TestPreflightFixtures replays recorded machines. Each "want" line is
// "<code>: <message part>", "warn: <part>", "reinstall" or "docker: <version>".
func TestPreflightFixtures(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("testdata/preflight/*.txt")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	for _, p := range paths {
		t.Run(strings.TrimSuffix(filepath.Base(p), ".txt"), func(t *testing.T) {
			t.Parallel()
			f := loadFixture(t, p)
			h := &fakeHost{f: f}
			rep, err := install.Preflight(t.Context(), install.Options{Root: f.writeRoot(t), Host: h})
			if err != nil {
				t.Fatal(err)
			}
			var wantFindings []string
			for _, w := range f.want {
				k, v, _ := strings.Cut(w, ":")
				v = strings.TrimSpace(v)
				switch k {
				case "warn":
					if !containsPart(rep.Warnings, v) {
						t.Errorf("no warning containing %q in %q", v, rep.Warnings)
					}
				case "reinstall":
					if !rep.Reinstall {
						t.Error("not seen as a re-install")
					}
				case "docker":
					if rep.DockerVersion != v {
						t.Errorf("docker = %q, want %q", rep.DockerVersion, v)
					}
				default:
					wantFindings = append(wantFindings, w)
				}
			}
			if len(rep.Findings) != len(wantFindings) {
				t.Errorf("findings = %+v, want %d: %q", rep.Findings, len(wantFindings), wantFindings)
			}
			for i, w := range wantFindings {
				if i >= len(rep.Findings) {
					break
				}
				code, part, _ := strings.Cut(w, ":")
				got := rep.Findings[i]
				if string(got.Code) != code || !strings.Contains(got.Message, strings.TrimSpace(part)) {
					t.Errorf("finding %d = %s: %s; want %s", i, got.Code, got.Message, w)
				}
			}
			// Preflight only reads.
			if m := h.mutations(); len(m) > 0 {
				t.Errorf("preflight ran changing commands: %q", m)
			}
			if err := rep.Err(); (err != nil) != (len(wantFindings) > 0) {
				t.Errorf("Err() = %v", err)
			} else if err != nil {
				apiErr, _ := errors.AsType[*api.Error](err)
				if apiErr == nil || apiErr.Code != rep.Findings[0].Code || len(apiErr.Findings) != len(rep.Findings) {
					t.Errorf("Err() = %+v", apiErr)
				}
			}
		})
	}
}

func containsPart(list []string, part string) bool {
	for _, s := range list {
		if strings.Contains(s, part) {
			return true
		}
	}
	return false
}

func TestPreflightOpenPortsAllowsAFirewall(t *testing.T) {
	t.Parallel()
	f := loadFixture(t, "testdata/preflight/firewall-nft.txt")
	rep, err := install.Preflight(t.Context(), install.Options{Root: f.writeRoot(t), Host: &fakeHost{f: f}, OpenPorts: true})
	if err != nil || rep.Err() != nil {
		t.Fatalf("with --open-ports: %v, %v", err, rep.Err())
	}
	if rep.Firewall != "nftables" || len(rep.BlockedPorts) != 2 {
		t.Errorf("report = %+v", rep)
	}
}

func TestPreflightNeedsMeminfo(t *testing.T) {
	t.Parallel()
	f := loadFixture(t, "testdata/preflight/fresh-ubuntu.txt")
	root := f.writeRoot(t)
	if err := os.Remove(filepath.Join(root, "proc/meminfo")); err != nil {
		t.Fatal(err)
	}
	if _, err := install.Preflight(t.Context(), install.Options{Root: root, Host: &fakeHost{f: f}}); err == nil {
		t.Error("no error without /proc/meminfo")
	}
}

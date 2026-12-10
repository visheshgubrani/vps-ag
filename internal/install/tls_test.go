package install_test

import (
	"crypto/tls"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/visheshgubrani/kajo/internal/api"
	"github.com/visheshgubrani/kajo/internal/install"
)

func TestEnsureCertIsStableAndLongLived(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "tls")
	now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	pin, err := install.EnsureCert(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	again, err := install.EnsureCert(dir, now.Add(time.Hour))
	if err != nil || again != pin {
		t.Fatalf("second EnsureCert = %q, %v; want the same pin %q", again, err, pin)
	}
	pair, err := tls.LoadX509KeyPair(filepath.Join(dir, install.CertFile), filepath.Join(dir, install.KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	if got := api.SPKIPin(pair.Leaf); got != pin {
		t.Errorf("pin %q does not match the cert's SPKI %q", pin, got)
	}
	if pair.Leaf.NotAfter.Before(now.AddDate(9, 11, 0)) {
		t.Errorf("cert expires %v, want about 10 years", pair.Leaf.NotAfter)
	}
	for _, f := range []string{install.CertFile, install.KeyFile} {
		st, err := os.Stat(filepath.Join(dir, f))
		if err != nil || st.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %v, %v", f, st.Mode().Perm(), err)
		}
	}
}

package daemon

import (
	"strings"
	"testing"
)

func TestLoadConfigRejectsBadOverrides(t *testing.T) {
	t.Parallel()
	env := func(kv map[string]string) func(string) string {
		return func(k string) string { return kv[k] }
	}
	c, err := loadConfig(env(nil))
	if err != nil || c.Port != 0 {
		t.Fatalf("defaults: %+v, %v (port 0 means the server row's)", c, err)
	}
	c, err = loadConfig(env(map[string]string{"KAJO_API_PORT": "8443"}))
	if err != nil || c.Port != 8443 {
		t.Errorf("port override: %+v, %v", c, err)
	}
	for _, bad := range []map[string]string{
		{"KAJO_API_PORT": "0"},
		{"KAJO_API_PORT": "65536"},
		{"KAJO_API_PORT": "https"},
		{"KAJO_API_PORT": "-1"},
		{"KAJO_MAX_UPLOAD_MB": "lots"},
		{"KAJO_MAX_UPLOAD_MB": "0"},
	} {
		if _, err := loadConfig(env(bad)); err == nil || !strings.Contains(err.Error(), "KAJO_") {
			t.Errorf("%v: err = %v, want a named error", bad, err)
		}
	}
}

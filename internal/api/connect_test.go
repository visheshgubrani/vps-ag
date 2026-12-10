package api_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/visheshgubrani/kajo/internal/api"
)

const pin = "6b86b273ff34fce19d6b804eff5a3f5747ada4eaa22f1d49c01e52ddb7875b4b"

func TestParseConnectionRoundTrip(t *testing.T) {
	t.Parallel()
	want := api.Connection{Token: "tok123", Host: "203.0.113.7", Port: 7443, Pin: pin}
	got, err := api.ParseConnection(want.String())
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("round trip (-want +got):\n%s", diff)
	}
	v6 := api.Connection{Token: "t", Host: "2001:db8::1", Port: 9000, Pin: pin}
	if got, err := api.ParseConnection(v6.String()); err != nil || got != v6 {
		t.Errorf("ipv6 round trip = %+v, %v", got, err)
	}
}

func TestParseConnectionInvalidMasksToken(t *testing.T) {
	t.Parallel()
	const tok = "s3cr3t-token-value"
	cases := map[string]string{
		"wrong scheme":   "https://" + tok + "@host:7443#sha256:" + pin,
		"no pin":         "kajo://" + tok + "@host:7443",
		"short pin":      "kajo://" + tok + "@host:7443#sha256:abcd",
		"bad port":       "kajo://" + tok + "@host:99999#sha256:" + pin,
		"no token":       "kajo://host:7443#sha256:" + pin,
		"password":       "kajo://" + tok + ":x@host:7443#sha256:" + pin,
		"garbage":        tok,
		"no host":        "kajo://" + tok + "@:7443#sha256:" + pin,
		"control chars":  "kajo://" + tok + "@ho\x7fst#sha256:" + pin,
		"path and query": "kajo://" + tok + "@host/x?y#sha256:" + pin,
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := api.ParseConnection(in)
			apiErr, ok := errors.AsType[*api.Error](err)
			if !ok {
				t.Fatalf("err = %v, want *api.Error", err)
			}
			if apiErr.Code != api.CodeConnectInvalid {
				t.Errorf("code = %s", apiErr.Code)
			}
			if strings.Contains(apiErr.Message+apiErr.Hint, tok) {
				t.Errorf("token leaked: %s", apiErr.Message)
			}
		})
	}
}

func TestCodesHaveExitAndStatus(t *testing.T) {
	t.Parallel()
	if api.CodeDeployLocked.HTTPStatus() != 409 || api.CodeDeployLocked.ExitCode() != api.ExitConflict {
		t.Error("deploy_locked mapping")
	}
	if api.Code("nope").ExitCode() != api.ExitInternal {
		t.Error("unknown code should map to internal")
	}
}

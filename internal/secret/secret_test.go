package secret_test

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/visheshgubrani/kajo/internal/secret"
)

func TestValueNeverPrints(t *testing.T) {
	t.Parallel()
	const raw = "tok_supersecret"
	v := secret.New(raw)

	var logBuf bytes.Buffer
	slog.New(slog.NewJSONHandler(&logBuf, nil)).Info("x", "token", v)
	js, err := json.Marshal(struct{ T secret.Value }{v})
	if err != nil {
		t.Fatal(err)
	}
	outputs := map[string]string{
		"%v":   fmt.Sprintf("%v", v),
		"%#v":  fmt.Sprintf("%#v", v),
		"%+v":  fmt.Sprintf("%+v", struct{ T secret.Value }{v}),
		"slog": logBuf.String(),
		"json": string(js),
	}
	for name, out := range outputs {
		if strings.Contains(out, raw) {
			t.Errorf("%s leaked the value: %s", name, out)
		}
	}
	if v.Reveal() != raw {
		t.Errorf("Reveal() = %q", v.Reveal())
	}
}
